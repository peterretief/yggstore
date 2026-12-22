// Package mailstandby keeps copies of people's mailboxes on a second
// machine, in another place, and serves them to their mail programs when
// the machine each mailbox lives on is down (docs/mail-standby.md).
//
// Each mailbox is kept in step with its log on the web nodes, as its own
// machine does, so the copy has the same messages, folders and marks; what
// its owner does here goes to the log, and their own machine takes it when
// it is back. The relay passes mail programs here only while the owner's
// machine doesn't answer, so they need no change.
package mailstandby

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	netmail "net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/backend"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/mailbridge"
	"github.com/peterretief/yggstore/internal/password"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/share"
)

// Config is the standby's file (JSON).
type Config struct {
	// IMAP and SMTPS are where mail programs reach it, through the relay:
	// this machine's Yggdrasil address and a port, such as [200:…]:1993.
	IMAP  string `json:"imap"`
	SMTPS string `json:"smtps"`
	// SMTP takes mail to send with STARTTLS (as on port 587), for mail
	// programs set up that way, such as Outlook.
	SMTP string `json:"smtp,omitempty"`
	// Relays are the relay's Yggdrasil addresses, which pass on mail
	// programs' connections with a PROXY line saying who is connecting.
	Relays []string `json:"relays"`
	// Light is the web node's sign-in store (light.json), which has the
	// password checks of boxes' people, kept current by their boxes.
	Light     string    `json:"light,omitempty"`
	Mailboxes []Mailbox `json:"mailboxes"`
	// Every is how often each mailbox looks for changes in its log, such
	// as "2m" (the default): a standby needn't be quick, and the group's
	// machines are spared.
	Every string `json:"every,omitempty"`
}

// every is Every as a duration.
func (c *Config) every() time.Duration {
	if d, err := time.ParseDuration(c.Every); err == nil && d >= 10*time.Second {
		return d
	}
	return 2 * time.Minute
}

// Mailbox is one mailbox the standby keeps.
type Mailbox struct {
	Name string `json:"name"` // for the log
	Dir  string `json:"dir"`  // the copy, a Maildir like the owner's
	Key  string `json:"key"`  // the mailbox's sharing key: a copy of the owner's
	// Logins are the user names its owner's mail programs sign in with,
	// such as their address (and their name on their box).
	Logins []string `json:"logins"`
	// From are the addresses it may send from.
	From []string `json:"from"`
	// The password is either in a file (the admin's own mailbox: the same
	// as their phone's, mail-away.password) or the one the box keeps for
	// one of its people, as the web nodes have it (Box and Person).
	PasswordFile string `json:"password_file,omitempty"`
	Box          string `json:"box,omitempty"`
	Person       string `json:"person,omitempty"`
}

// Load reads and checks a standby's file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.Every != "" {
		if _, err := time.ParseDuration(c.Every); err != nil {
			return nil, fmt.Errorf("%s: every: %w", path, err)
		}
	}
	if len(c.Relays) == 0 {
		return nil, fmt.Errorf("%s: no relays", path)
	}
	for _, m := range c.Mailboxes {
		switch {
		case m.Dir == "" || m.Key == "" || len(m.Logins) == 0 || len(m.From) == 0:
			return nil, fmt.Errorf("%s: mailbox %q needs dir, key, logins and from", path, m.Name)
		case (m.PasswordFile == "") == (m.Box == "" || m.Person == ""):
			return nil, fmt.Errorf("%s: mailbox %q needs password_file, or box and person (not both)", path, m.Name)
		case m.Box != "" && c.Light == "":
			return nil, fmt.Errorf("%s: mailbox %q checks its box's password: give light", path, m.Name)
		}
	}
	return &c, nil
}

// Standby runs one.
type Standby struct {
	Cfg      *Config
	Client   client.Client       // fetches and keeps messages in the group
	Peers    func() []peers.Peer // the group's machines
	WebNodes func(ctx context.Context) []string
	TLS      *tls.Config // with the certificate for the mail names
	Logf     func(string, ...any)

	boxes []*held
	mu    sync.Mutex
	tries map[string][]time.Time // wrong passwords in the last quarter hour, by address
}

type held struct {
	cfg Mailbox
	box *mail.Box
}

func (s *Standby) logf(f string, a ...any) {
	if s.Logf != nil {
		s.Logf(f, a...)
	}
}

// open loads the mailboxes' keys.
func (s *Standby) open() error {
	s.boxes = nil
	for _, m := range s.Cfg.Mailboxes {
		id, err := share.Load(m.Key)
		if err != nil {
			return fmt.Errorf("mailbox %s: its key: %w", m.Name, err)
		}
		if err := os.MkdirAll(m.Dir, 0o700); err != nil {
			return err
		}
		box := &mail.Box{Dir: m.Dir, ID: id, Journal: true}
		if err := ownNumbers(box); err != nil {
			return fmt.Errorf("mailbox %s: %w", m.Name, err)
		}
		s.boxes = append(s.boxes, &held{cfg: m, box: box})
	}
	return nil
}

// ownNumbers gives a copy its own UIDVALIDITY, once. The copy numbers
// messages in the order they reach it, which isn't the owner's order, so
// sharing the owner's UIDVALIDITY (as a copy made from the owner's files
// does) would let a mail program that moves over ask for the wrong
// messages. Its own makes the program read the mailbox afresh instead.
func ownNumbers(box *mail.Box) error {
	mark := filepath.Join(box.Dir, ".yggstore", "standby-numbers")
	if _, err := os.Stat(mark); err == nil {
		return nil
	}
	v, err := box.Renumber()
	if err != nil {
		return fmt.Errorf("its own numbering: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(mark), 0o700); err != nil {
		return err
	}
	return os.WriteFile(mark, []byte(fmt.Sprintf("%d\n", v)), 0o600)
}

// Run keeps the mailboxes in step and serves them until ctx ends.
func (s *Standby) Run(ctx context.Context) error {
	if err := s.open(); err != nil {
		return err
	}
	s.tries = map[string][]time.Time{}
	hc := &http.Client{Timeout: time.Minute}
	for _, h := range s.boxes {
		sy := &mail.Sync{Box: h.box, HTTP: hc, Client: s.Client, WebNodes: s.WebNodes,
			Logf: func(f string, a ...any) { s.logf(h.cfg.Name+": "+f, a...) }}
		go sy.Run(ctx, s.Cfg.every())
	}
	acc, err := s.accounts()
	if err != nil {
		return err
	}
	errs := make(chan error, 3)
	n := 0
	for _, l := range []struct {
		addr, what string
		serve      func(context.Context, string) error
	}{
		{s.Cfg.IMAP, "IMAP (TLS)", acc.ServeIMAP},
		{s.Cfg.SMTPS, "SMTP (TLS)", func(ctx context.Context, a string) error { return acc.ServeSMTP(ctx, a, true) }},
		{s.Cfg.SMTP, "SMTP (STARTTLS)", func(ctx context.Context, a string) error { return acc.ServeSMTP(ctx, a, false) }},
	} {
		if l.addr == "" {
			continue
		}
		n++
		s.logf("mail standby: %s for mail programs through the relay, on %s", l.what, l.addr)
		go func() { errs <- l.serve(ctx, l.addr) }()
	}
	var first error
	for range n {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Standby) accounts() (*mailbridge.Accounts, error) {
	var relays []net.IP
	for _, r := range s.Cfg.Relays {
		ip := net.ParseIP(strings.Trim(strings.TrimSpace(r), "[]"))
		if ip == nil {
			return nil, fmt.Errorf("relay %q isn't an address", r)
		}
		relays = append(relays, ip)
	}
	return &mailbridge.Accounts{
		Open:   s.signIn,
		TLS:    s.TLS,
		Allow:  func(ip net.IP) bool { return ip.IsLoopback() },
		Relays: relays,
		Log:    s.Logf,
	}, nil
}

// failed counts ip's wrong passwords in the last quarter of an hour,
// adding one if add.
func (s *Standby) failed(ip string, now time.Time, add bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := s.tries[ip][:0]
	for _, t := range s.tries[ip] {
		if now.Sub(t) < 15*time.Minute {
			keep = append(keep, t)
		}
	}
	if add {
		keep = append(keep, now)
	}
	if len(keep) == 0 {
		delete(s.tries, ip)
	} else {
		s.tries[ip] = keep
	}
	return len(keep)
}

// signIn finds the mailbox a user name is for and checks its password.
func (s *Standby) signIn(ctx context.Context, username, pw, ip string) (*mailbridge.Bridge, error) {
	now := time.Now()
	if s.failed(ip, now, false) >= 10 {
		return nil, errors.New("too many wrong passwords from here: wait a quarter of an hour")
	}
	username = strings.ToLower(strings.TrimSpace(username))
	var h *held
	for _, b := range s.boxes {
		if slices.ContainsFunc(b.cfg.Logins, func(l string) bool { return strings.EqualFold(l, username) }) {
			h = b
			break
		}
	}
	if h == nil || !s.passwordMatches(h.cfg, pw, now) {
		s.failed(ip, now, true)
		return nil, backend.ErrInvalidCredentials
	}
	s.logf("mail standby: %s signed in from %s", h.cfg.Name, ip)
	return s.bridge(h), nil
}

func (s *Standby) passwordMatches(m Mailbox, pw string, now time.Time) bool {
	if m.PasswordFile != "" {
		b, err := os.ReadFile(m.PasswordFile)
		want := strings.TrimSpace(string(b))
		return err == nil && len(want) >= 12 && subtle.ConstantTimeCompare([]byte(pw), []byte(want)) == 1
	}
	p, err := lightPassword(s.Cfg.Light, m.Box, m.Person)
	return err == nil && p.Live(now) && !p.Temp && p.Matches(pw)
}

// lightPassword is a box's person's password check, as the web node has it.
func lightPassword(path, box, person string) (*password.Password, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st struct {
		Boxes map[string][]struct {
			Name     string             `json:"name"`
			Password *password.Password `json:"password"`
		} `json:"boxes"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	for _, p := range st.Boxes[box] {
		if strings.EqualFold(p.Name, person) && p.Password != nil {
			return p.Password, nil
		}
	}
	return nil, fmt.Errorf("%s on %s has no password here", person, box)
}

// bridge serves one mailbox to a mail program.
func (s *Standby) bridge(h *held) *mailbridge.Bridge {
	box := h.box
	return &mailbridge.Bridge{Box: box, Log: s.Logf,
		Keep: func(ctx context.Context, raw []byte, folder string, flags []string, date time.Time) error {
			id, err := box.Keep(ctx, s.Client, s.Peers(), raw, folder, flags, date)
			if err != nil && id != "" {
				s.logf("mail standby: %s: %s: %v (kept here only for now)", h.cfg.Name, id, err)
				return nil
			}
			return err
		},
		Delete: func(ctx context.Context, id string) error { return box.Delete(ctx, s.Client, id) },
		Send: func(ctx context.Context, raw []byte, rcpts []string) error {
			if err := fromAllowed(raw, h.cfg.From); err != nil {
				return err
			}
			if err := mail.Send(ctx, s.Client, s.Peers(), raw, rcpts); err != nil {
				return fmt.Errorf("it couldn't be sent just now: %w", err)
			}
			s.logf("mail standby: %s sent mail to %d recipient(s)", h.cfg.Name, len(rcpts))
			return nil
		},
	}
}

// fromAllowed checks a message is from one of the mailbox's addresses.
func fromAllowed(raw []byte, from []string) error {
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return errors.New("that message can't be read")
	}
	a, err := netmail.ParseAddress(msg.Header.Get("From"))
	if err != nil {
		return errors.New("the message has no From address")
	}
	if !slices.ContainsFunc(from, func(f string) bool { return strings.EqualFold(f, a.Address) }) {
		return fmt.Errorf("%s isn't one of this mailbox's addresses", a.Address)
	}
	return nil
}
