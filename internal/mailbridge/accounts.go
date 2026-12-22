package mailbridge

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend"
	imapserver "github.com/emersion/go-imap/server"
	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"

	"github.com/peterretief/yggstore/internal/mail"
)

// Accounts serves several people's mailboxes to their mail programs on
// other machines (a box's people, with Outlook on their laptops): each
// signs in with their own name and password. Unlike a Bridge on its own,
// it talks only over TLS, since the connection crosses the network.
type Accounts struct {
	// Open checks a person's name (or address) and password and returns a
	// Bridge for their mailbox (Box, Keep, Delete and Send set; Password
	// unused). ip is where they ask from. ErrInvalidCredentials, or an
	// error to show them.
	Open func(ctx context.Context, username, password, ip string) (*Bridge, error)
	// TLS has the certificate (GetCertificate).
	TLS *tls.Config
	// Allow says whether a machine may connect at all (nil: any).
	Allow func(ip net.IP) bool
	// Relays pass on connections from anywhere (HAProxy with send-proxy):
	// each starts with a PROXY line saying who is really connecting, which
	// is believed from these addresses only. Such connections are let in.
	Relays []net.IP
	Log    func(string, ...any)
	// Debug, if set, logs what IMAP clients and the server say, with
	// passwords blanked, to find why a mail program won't work.
	Debug bool
	// Wire lists addresses (or their beginnings, such as "40.99.") whose
	// IMAP connections are logged by command and status only: what was
	// asked and whether it worked, never a message or a password.
	Wire []string

	mu      sync.Mutex
	ctx     context.Context
	updates chan backend.Update
	open    map[string]*Bridge // by mailbox folder: one each, so what mail programs were told is kept
}

func (a *Accounts) logf(format string, args ...any) {
	if a.Log != nil {
		a.Log(format, args...)
	}
}

func (a *Accounts) start(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.updates == nil {
		a.updates = make(chan backend.Update, 64)
		a.open = map[string]*Bridge{}
		a.ctx = ctx
	}
}

// login opens a person's mailbox, the same Bridge each time.
func (a *Accounts) login(username, password, ip string) (*Bridge, error) {
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	b, err := a.Open(ctx, username, password, ip)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if have, ok := a.open[b.Box.Dir]; ok {
		return have, nil
	}
	b.user = "mailbox:" + b.Box.Dir
	b.updates = a.updates
	b.syncAll()
	go b.watch(a.ctx)
	a.open[b.Box.Dir] = b
	return b, nil
}

// listen listens on addr over TLS (implicit, or plain for STARTTLS),
// dropping machines Allow refuses.
func (a *Accounts) listen(addr string, implicit bool) (net.Listener, error) {
	if a.TLS == nil {
		return nil, errors.New("no certificate for mail programs")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	ln = &allowListener{Listener: ln, allow: a.Allow, relays: a.Relays}
	if implicit {
		ln = tls.NewListener(ln, a.TLS)
	}
	if len(a.Wire) > 0 {
		ln = &wireListener{Listener: ln, from: a.Wire, logf: a.logf}
	}
	return ln, nil
}

// wireListener logs the IMAP commands and status replies of connections
// from the addresses in from (see Accounts.Wire).
type wireListener struct {
	net.Listener
	from []string
	logf func(string, ...any)
}

func (l *wireListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return c, err
	}
	ip := remoteIP(c.RemoteAddr())
	for _, f := range l.from {
		if f = strings.TrimSpace(f); f != "" && strings.HasPrefix(ip, f) {
			n := wireN.Add(1)
			in := &redacted{log: func(format string, a ...any) { l.logf("imap wire %s#%d client: %s", ip, n, fmt.Sprintf(format, a...)) }, commandsOnly: true}
			out := &redacted{log: func(format string, a ...any) { l.logf("imap wire %s#%d server: %s", ip, n, fmt.Sprintf(format, a...)) }, commandsOnly: true}
			return &wireConn{Conn: c, in: in, out: out}, nil
		}
	}
	return c, nil
}

var wireN atomic.Int64

type wireConn struct {
	net.Conn
	in, out *redacted
}

func (c *wireConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.in.Write(b[:n])
	}
	return n, err
}

func (c *wireConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.out.Write(b[:n])
	}
	return n, err
}

var fetchLine = regexp.MustCompile(`^\* [0-9]+ FETCH `)

// imapLine is a line of the IMAP conversation itself, not of a message in
// it: a command (tag, then a command name) or a status, count or FETCH
// line. Everything else (the text of messages) is left out of the wire log.
var imapLine = regexp.MustCompile(`^(\* (OK|NO|BAD|BYE|PREAUTH|CAPABILITY|FLAGS|LIST|LSUB|STATUS|SEARCH|NAMESPACE|ID|ENABLED|[0-9]+ (EXISTS|RECENT|EXPUNGE|FETCH))\b|\+ |[A-Za-z0-9.]{1,20} ((UID )?(FETCH|SEARCH|STORE|COPY|MOVE|EXPUNGE)|OK|NO|BAD|SELECT|EXAMINE|LIST|LSUB|XLIST|STATUS|CAPABILITY|NOOP|IDLE|LOGIN|LOGOUT|AUTHENTICATE|NAMESPACE|ID|ENABLE|CLOSE|UNSELECT|CHECK|APPEND|CREATE|DELETE|RENAME|SUBSCRIBE|UNSUBSCRIBE|COMPRESS|GETQUOTAROOT|GETQUOTA|STARTTLS|DONE)\b|DONE$)`)

type allowListener struct {
	net.Listener
	allow  func(net.IP) bool
	relays []net.IP
}

func (l *allowListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return c, err
		}
		ta, ok := c.RemoteAddr().(*net.TCPAddr)
		if ok && slices.ContainsFunc(l.relays, ta.IP.Equal) {
			if pc, err := proxied(c); err == nil {
				return pc, nil
			}
			c.Close()
			continue
		}
		if l.allow == nil || ok && l.allow(ta.IP) {
			return c, nil
		}
		c.Close()
	}
}

// proxied reads a relay's PROXY line (version 1: "PROXY TCP4 src dst sport
// dport") and gives the connection the address it names.
func proxied(c net.Conn) (net.Conn, error) {
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer c.SetReadDeadline(time.Time{})
	var line []byte
	b := make([]byte, 1)
	for len(line) < 108 { // the longest a v1 line may be
		if _, err := c.Read(b); err != nil {
			return nil, err
		}
		line = append(line, b[0])
		if b[0] == '\n' {
			break
		}
	}
	f := strings.Fields(string(line))
	if len(f) != 6 || f[0] != "PROXY" || (f[1] != "TCP4" && f[1] != "TCP6") {
		return nil, errors.New("no PROXY line from the relay")
	}
	ip := net.ParseIP(f[2])
	port, err := strconv.Atoi(f[4])
	if ip == nil || err != nil {
		return nil, errors.New("bad PROXY line")
	}
	return &relayedConn{Conn: c, from: &net.TCPAddr{IP: ip, Port: port}}, nil
}

type relayedConn struct {
	net.Conn
	from net.Addr
}

func (c *relayedConn) RemoteAddr() net.Addr { return c.from }

func remoteIP(addr net.Addr) string {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}

// ServeIMAP answers IMAP over TLS (as on port 993) on addr until ctx ends.
func (a *Accounts) ServeIMAP(ctx context.Context, addr string) error {
	a.start(ctx)
	ln, err := a.listen(addr, true)
	if err != nil {
		return err
	}
	s := imapserver.New((*accountsBackend)(a))
	s.ErrorLog = log.New(io.Discard, "", 0)
	// Every connection here is TLS (the listener is): a wire log's wrapper
	// hides that from go-imap, which would then refuse passwords.
	s.AllowInsecureAuth = len(a.Wire) > 0
	if a.Debug {
		s.Debug = &redacted{log: a.logf}
		s.ErrorLog = log.New(&redacted{log: a.logf}, "imap error: ", 0)
	}
	go func() {
		<-ctx.Done()
		s.Close()
	}()
	err = s.Serve(ln)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

type accountsBackend Accounts

func (ab *accountsBackend) Updates() <-chan backend.Update { return ab.updates }

func (ab *accountsBackend) Login(ci *imap.ConnInfo, username, password string) (backend.User, error) {
	a := (*Accounts)(ab)
	ip := ""
	if ci != nil && ci.RemoteAddr != nil {
		ip = remoteIP(ci.RemoteAddr)
	}
	b, err := a.login(username, password, ip)
	if err != nil {
		a.logf("mail programs: IMAP sign-in refused for %q from %s: %v", username, ip, err)
		return nil, err
	}
	a.logf("mail programs: %s signed in (IMAP) from %s", username, ip)
	return &user{b: b, name: b.user}, nil
}

// ServeSMTP takes messages to send on addr until ctx ends: over TLS from
// the start (as on port 465) if implicit, else after STARTTLS (port 587).
// Either way no one signs in over plain text.
func (a *Accounts) ServeSMTP(ctx context.Context, addr string, implicit bool) error {
	a.start(ctx)
	ln, err := a.listen(addr, implicit)
	if err != nil {
		return err
	}
	s := smtp.NewServer(smtp.BackendFunc(func(c *smtp.Conn) (smtp.Session, error) {
		return &accountSession{a: a, ip: remoteIP(c.Conn().RemoteAddr())}, nil
	}))
	s.Domain = "localhost"
	if !implicit {
		s.TLSConfig = a.TLS
	}
	s.MaxMessageBytes = mail.MaxSize
	s.MaxRecipients = mail.MaxRecipients
	s.ReadTimeout = 5 * time.Minute
	s.WriteTimeout = 5 * time.Minute
	go func() {
		<-ctx.Done()
		s.Close()
	}()
	err = s.Serve(ln)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// accountSession is the bridge's SMTP session once someone signs in.
type accountSession struct {
	a  *Accounts
	ip string
	session
}

func (s *accountSession) AuthMechanisms() []string { return []string{sasl.Plain, sasl.Login} }

func (s *accountSession) Auth(mech string) (sasl.Server, error) {
	check := func(username, password string) error {
		b, err := s.a.login(username, password, s.ip)
		if err != nil {
			s.a.logf("mail programs: SMTP sign-in refused for %q from %s: %v", username, s.ip, err)
			return smtp.ErrAuthFailed
		}
		s.b, s.authed = b, true
		s.a.logf("mail programs: %s signed in (SMTP) from %s", username, s.ip)
		return nil
	}
	switch mech {
	case sasl.Plain:
		return sasl.NewPlainServer(func(_, username, password string) error { return check(username, password) }), nil
	case sasl.Login: // Outlook's
		return &loginServer{check: check}, nil
	}
	return nil, smtp.ErrAuthUnknownMechanism
}

var _ smtp.AuthSession = (*accountSession)(nil)

// loginServer is SASL LOGIN, which Outlook uses to sign in to SMTP: it
// asks for the user name, then the password (each base64'd by go-smtp).
type loginServer struct {
	check    func(username, password string) error
	username string
	step     int
}

func (l *loginServer) Next(response []byte) ([]byte, bool, error) {
	switch l.step {
	case 0:
		l.step = 1
		if response == nil { // no initial response: ask for the name
			return []byte("Username:"), false, nil
		}
		fallthrough
	case 1:
		l.username, l.step = string(response), 2
		return []byte("Password:"), false, nil
	case 2:
		l.step = 3
		return nil, true, l.check(l.username, string(response))
	}
	return nil, true, errors.New("unexpected response")
}

// redacted logs an IMAP conversation line by line, blanking passwords:
// LOGIN's, AUTHENTICATE's and any line that is only base64 (a SASL
// answer).
type redacted struct {
	log          func(string, ...any)
	commandsOnly bool // only lines of the conversation itself (imapLine)
	mu           sync.Mutex
	part         []byte
}

var saslLine = regexp.MustCompile(`^[A-Za-z0-9+/]{8,}={0,2}$`)

func (r *redacted) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.part = append(r.part, b...)
	for {
		i := bytes.IndexByte(r.part, '\n')
		if i < 0 {
			if len(r.part) > 4096 {
				r.part = r.part[:0]
			}
			return len(b), nil
		}
		line := strings.TrimRight(string(r.part[:i]), "\r")
		r.part = r.part[i+1:]
		up := strings.ToUpper(line)
		switch {
		case strings.Contains(up, " LOGIN "):
			f := strings.Fields(line)
			if len(f) >= 3 {
				line = strings.Join(f[:3], " ") + " ********"
			}
		case strings.Contains(up, "AUTHENTICATE "):
			f := strings.Fields(line)
			if len(f) > 3 {
				line = strings.Join(f[:3], " ") + " ********"
			}
		case saslLine.MatchString(strings.TrimSpace(line)):
			line = "********"
		}
		if r.commandsOnly && !imapLine.MatchString(line) {
			continue
		}
		if r.commandsOnly && fetchLine.MatchString(line) && len(line) > 40 {
			line = line[:40] + "..." // a FETCH answer's envelope holds subjects and addresses
		}
		if len(line) > 300 {
			line = line[:300] + "..."
		}
		r.log("imap: %s", line)
	}
}
