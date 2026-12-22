package mailbridge

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/backend"
	imapclient "github.com/emersion/go-imap/client"

	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/share"
)

// testCert is a certificate for mail.local and the pool that trusts it.
func testCert(t *testing.T) (*tls.Config, *x509.CertPool) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mail.local"},
		DNSNames: []string{"mail.local"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}, pool
}

func personBox(t *testing.T, dir, addr string) *mail.Box {
	id, err := share.LoadOrCreate(filepath.Join(dir, "sharing.key"))
	if err != nil {
		t.Fatal(err)
	}
	box := &mail.Box{Dir: filepath.Join(dir, "mail"), ID: id}
	box.SetAddress(addr)
	msg := strings.Replace(incoming, "me@example.org", addr, 1)
	sealed, _ := mail.Seal(id.Code(), []byte(msg))
	os.WriteFile(filepath.Join(box.Dir, "m1.sealed"), sealed, 0o600)
	os.WriteFile(filepath.Join(box.Dir, "m1.json"), []byte(`{"received":1791000000000}`), 0o600)
	return box
}

// Several people, each with their own password, over TLS only.
func TestAccounts(t *testing.T) {
	cfg, pool := testCert(t)
	boxes := map[string]*mail.Box{
		"kath": personBox(t, t.TempDir(), "kath@example.org"),
		"alex": personBox(t, t.TempDir(), "alex@example.org"),
	}
	var mu sync.Mutex
	var sent []string
	opened := 0
	a := &Accounts{TLS: cfg, Log: t.Logf,
		Open: func(_ context.Context, username, password, ip string) (*Bridge, error) {
			name, _, _ := strings.Cut(username, "@")
			box, ok := boxes[name]
			if !ok || password != name+"-password" {
				return nil, backend.ErrInvalidCredentials
			}
			mu.Lock()
			opened++
			mu.Unlock()
			return &Bridge{Box: box,
				Keep:   func(context.Context, []byte, string, []string, time.Time) error { return nil },
				Delete: func(context.Context, string) error { return nil },
				Send: func(_ context.Context, raw []byte, rcpts []string) error {
					if !strings.Contains(string(raw), "From: "+name+"@") {
						return errors.New("You can send from " + name + "@example.org")
					}
					mu.Lock()
					sent = append(sent, name+" to "+strings.Join(rcpts, ","))
					mu.Unlock()
					return nil
				}}, nil
		}}
	imapAddr, submit, smtps := freeAddr(t), freeAddr(t), freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.ServeIMAP(ctx, imapAddr)
	go a.ServeSMTP(ctx, submit, false)
	go a.ServeSMTP(ctx, smtps, true)
	time.Sleep(200 * time.Millisecond)
	trust := &tls.Config{ServerName: "mail.local", RootCAs: pool}

	// IMAP: each sees their own mailbox.
	for _, who := range []string{"kath", "alex"} {
		c, err := imapclient.DialTLS(imapAddr, trust)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Login(who+"@example.org", who+"-password"); err != nil {
			t.Fatalf("%s: %v", who, err)
		}
		st, err := c.Select("INBOX", true)
		if err != nil || st.Messages != 1 {
			t.Fatalf("%s: inbox %v, %v", who, st, err)
		}
		c.Logout()
	}
	c, _ := imapclient.DialTLS(imapAddr, trust)
	if err := c.Login("kath", "alex-password"); err == nil {
		t.Fatal("kath signed in with alex's password")
	}
	c.Logout()
	// The same person again: the same mailbox, not a second one.
	c, _ = imapclient.DialTLS(imapAddr, trust)
	c.Login("kath", "kath-password")
	c.Logout()
	if len(a.open) != 2 {
		t.Fatalf("open mailboxes %d, want 2", len(a.open))
	}

	// SMTP after STARTTLS, with LOGIN as Outlook does.
	sc, err := smtp.Dial(submit)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Auth(smtp.PlainAuth("", "kath", "kath-password", "mail.local")); err == nil {
		t.Fatal("signed in before STARTTLS")
	}
	sc.Close()
	sc, _ = smtp.Dial(submit)
	if err := sc.StartTLS(trust); err != nil {
		t.Fatal(err)
	}
	if err := sc.Auth(loginAuth{"kath@example.org", "kath-password"}); err != nil {
		t.Fatalf("LOGIN: %v", err)
	}
	send := func(c *smtp.Client, from string) error {
		if err := c.Mail(from); err != nil {
			return err
		}
		c.Rcpt("someone@example.net")
		w, err := c.Data()
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "From: %s\r\nTo: someone@example.net\r\nSubject: hi\r\n\r\nhello\r\n", from)
		return w.Close()
	}
	if err := send(sc, "kath@example.org"); err != nil {
		t.Fatal(err)
	}
	if err := send(sc, "alex@example.org"); err == nil {
		t.Fatal("kath sent as alex")
	}
	sc.Quit()

	// SMTP over TLS from the start.
	conn, err := tls.Dial("tcp", smtps, trust)
	if err != nil {
		t.Fatal(err)
	}
	sc, _ = smtp.NewClient(conn, "mail.local")
	if err := sc.Auth(smtp.PlainAuth("", "alex", "alex-password", "mail.local")); err != nil {
		t.Fatal(err)
	}
	if err := send(sc, "alex@example.org"); err != nil {
		t.Fatal(err)
	}
	sc.Quit()
	if strings.Join(sent, ";") != "kath to someone@example.net;alex to someone@example.net" {
		t.Fatalf("sent %q", sent)
	}

	// No plain IMAP: a plain connection gets no greeting.
	pc, err := net.Dial("tcp", imapAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	pc.Write([]byte("a1 LOGIN kath kath-password\r\n"))
	pc.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 100)
	if n, _ := pc.Read(buf); strings.Contains(string(buf[:n]), "OK") {
		t.Fatalf("plain IMAP answered %q", buf[:n])
	}
}

func TestAccountsAllow(t *testing.T) {
	cfg, _ := testCert(t)
	a := &Accounts{TLS: cfg, Allow: func(net.IP) bool { return false },
		Open: func(context.Context, string, string, string) (*Bridge, error) {
			return nil, backend.ErrInvalidCredentials
		}}
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.ServeSMTP(ctx, addr, false)
	time.Sleep(100 * time.Millisecond)
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _ := c.Read(make([]byte, 10)); n != 0 {
		t.Fatal("a machine not allowed got a greeting")
	}
}

// loginAuth is SASL LOGIN, as Outlook signs in.
type loginAuth struct{ user, pass string }

func (l loginAuth) Start(*smtp.ServerInfo) (string, []byte, error) { return "LOGIN", nil, nil }
func (l loginAuth) Next(from []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch string(from) {
	case "Username:":
		return []byte(l.user), nil
	case "Password:":
		return []byte(l.pass), nil
	}
	return nil, fmt.Errorf("unexpected %q (%s)", from, base64.StdEncoding.EncodeToString(from))
}

// Through the relay: its PROXY line says who is connecting; anyone else
// from outside is turned away, and the relay without a PROXY line too.
func TestAccountsRelay(t *testing.T) {
	cfg, pool := testCert(t)
	box := personBox(t, t.TempDir(), "kath@example.org")
	var mu sync.Mutex
	var from []string
	a := &Accounts{TLS: cfg, Allow: func(net.IP) bool { return false }, Relays: []net.IP{net.ParseIP("127.0.0.1")},
		Open: func(_ context.Context, username, password, ip string) (*Bridge, error) {
			mu.Lock()
			from = append(from, ip)
			mu.Unlock()
			if password != "right" {
				return nil, backend.ErrInvalidCredentials
			}
			return &Bridge{Box: box}, nil
		}}
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.ServeIMAP(ctx, addr)
	time.Sleep(100 * time.Millisecond)
	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(raw, "PROXY TCP4 203.0.113.5 102.211.207.203 51000 993\r\n")
	c, err := imapclient.New(tls.Client(raw, &tls.Config{ServerName: "mail.local", RootCAs: pool}))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Login("kath", "right"); err != nil {
		t.Fatal(err)
	}
	c.Logout()
	if len(from) != 1 || from[0] != "203.0.113.5" {
		t.Fatalf("seen from %q", from)
	}
	// No PROXY line: dropped.
	raw, _ = net.Dial("tcp", addr)
	raw.Write([]byte("not a proxy line\r\n"))
	raw.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _ := raw.Read(make([]byte, 10)); n != 0 {
		t.Fatal("the relay got in without a PROXY line")
	}
}

func TestRedacted(t *testing.T) {
	var got []string
	r := &redacted{log: func(f string, a ...any) { got = append(got, fmt.Sprintf(f, a...)) }}
	r.Write([]byte("a1 LOGIN kath@ngo.example \"secret words 12\"\r\na2 AUTHENTICATE PLAIN AGthdGgAc2VjcmV0\r\n"))
	r.Write([]byte("AGthdGgAc2VjcmV0\r\na3 SELECT INBOX\r\n"))
	all := strings.Join(got, "\n")
	if strings.Contains(all, "secret") || strings.Contains(all, "AGthdGgAc2VjcmV0") || !strings.Contains(all, "a3 SELECT INBOX") || !strings.Contains(all, "kath@ngo.example") {
		t.Fatalf("logged:\n%s", all)
	}
}

// The wire log keeps the conversation (commands, statuses, FETCH lines)
// and leaves out messages and passwords.
func TestWireLogLeavesOutMail(t *testing.T) {
	var got []string
	r := &redacted{log: func(f string, a ...any) { got = append(got, fmt.Sprintf(f, a...)) }, commandsOnly: true}
	r.Write([]byte("a1 LOGIN kath@example.org secret-password\r\n"))
	r.Write([]byte("a2 UID FETCH 53 (INTERNALDATE UID BODY.PEEK[])\r\n"))
	r.Write([]byte("* 33 FETCH (INTERNALDATE \"22-Dec-2026 17:48:00 +0200\" UID 53 BODY[] {60}\r\n"))
	r.Write([]byte("Subject: Private matter\r\nDear Kath, the OK from the bank came\r\n)\r\n"))
	r.Write([]byte("a2 OK UID FETCH completed\r\n"))
	all := strings.Join(got, "\n")
	for _, want := range []string{"a1 LOGIN kath@example.org ********", "a2 UID FETCH 53", "* 33 FETCH (INTERNALDATE", "a2 OK UID FETCH completed"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	r.Write([]byte("* 34 FETCH (UID 34 ENVELOPE (\"Tue, 22 Dec 2026\" \"A private subject\" ((\"Bank\" NIL \"x\" \"bank.example\"))))\r\n"))
	all = strings.Join(got, "\n")
	for _, bad := range []string{"secret-password", "Private matter", "Dear Kath", "A private subject"} {
		if strings.Contains(all, bad) {
			t.Errorf("%q logged:\n%s", bad, all)
		}
	}
}
