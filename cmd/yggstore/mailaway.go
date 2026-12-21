package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/backend"

	"github.com/peterretief/yggstore/internal/hub"
	"github.com/peterretief/yggstore/internal/mailbridge"
)

// mailAway serves the dashboard's mailbox to the owner's phone or laptop
// away from this machine, through the relay (docs/mail.md, "Your own
// mailbox from your phone"): IMAP and SMTP over TLS on this machine's
// Yggdrasil address, with a Let's Encrypt certificate for the public name
// the admin gave this machine (yggstore ca public give mail.example.org
// THIS-MACHINE). Only the relay (which says who is really connecting) and
// this machine itself are let in; the password is its own, apart from the
// mail bridge's.
type mailAway struct {
	pwPath string // read at each sign-in, so a new password needs no restart
	mu     sync.Mutex
	tries  map[string][]time.Time // failed sign-ins in the last quarter hour, by address
}

// failed counts ip's failed sign-ins in the last quarter of an hour,
// adding one if add.
func (m *mailAway) failed(ip string, now time.Time, add bool) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	keep := m.tries[ip][:0]
	for _, t := range m.tries[ip] {
		if now.Sub(t) < 15*time.Minute {
			keep = append(keep, t)
		}
	}
	if add {
		keep = append(keep, now)
	}
	if len(keep) == 0 {
		delete(m.tries, ip)
	} else {
		m.tries[ip] = keep
	}
	return len(keep)
}

// check lets in the right password (any user name: there is one mailbox),
// and nobody from an address with 10 wrong ones in a quarter of an hour.
func (m *mailAway) check(password, ip string) error {
	now := time.Now()
	if m.failed(ip, now, false) >= 10 {
		return errors.New("too many wrong passwords from here: wait a quarter of an hour")
	}
	want, err := readAwayPassword(m.pwPath)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(password), []byte(want)) != 1 {
		m.failed(ip, now, true)
		return backend.ErrInvalidCredentials
	}
	return nil
}

// startMailAway starts it; imapAddr and smtpsAddr are on this machine's
// Yggdrasil address, such as [200:…]:1993.
func startMailAway(ctx context.Context, newBridge func() *mailbridge.Bridge, peersPath, pwPath, imapAddr, smtpsAddr, relay string) error {
	host, _, err := net.SplitHostPort(firstNonEmpty(imapAddr, smtpsAddr))
	if err != nil || net.ParseIP(host) == nil {
		return errors.New("-mail-away-imap/-mail-away-smtps: give this machine's Yggdrasil address and a port, such as [200:…]:1993")
	}
	var relays []net.IP
	for _, r := range strings.Split(relay, ",") {
		if ip := net.ParseIP(strings.Trim(strings.TrimSpace(r), "[]")); ip != nil {
			relays = append(relays, ip)
		} else if strings.TrimSpace(r) != "" {
			return errors.New("-mail-relay: " + r + " isn't an address")
		}
	}
	if len(relays) == 0 {
		return errors.New("-mail-away needs -mail-relay, the relay's Yggdrasil address")
	}
	if _, err := readAwayPassword(pwPath); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(pwPath, []byte(newAwayPassword()+"\n"), 0o600); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	certs := &hub.TLS{Dir: filepath.Join(yggstoreHome(), "mail-away-tls"), PeersPath: peersPath, Self: host,
		Client: &http.Client{Timeout: 7 * time.Minute}, Logf: log.Printf}
	go certs.Keep(ctx)
	m := &mailAway{pwPath: pwPath, tries: map[string][]time.Time{}}
	acc := &mailbridge.Accounts{
		Open: func(ctx context.Context, username, password, ip string) (*mailbridge.Bridge, error) {
			if err := m.check(password, ip); err != nil {
				return nil, err
			}
			return newBridge(), nil
		},
		TLS:    &tls.Config{GetCertificate: certs.GetCertificate, MinVersion: tls.VersionTLS12},
		Allow:  func(ip net.IP) bool { return ip.IsLoopback() },
		Relays: relays,
		Log:    log.Printf,
	}
	for _, s := range []struct {
		addr, what string
		serve      func(context.Context, string) error
	}{
		{imapAddr, "IMAP (TLS)", acc.ServeIMAP},
		{smtpsAddr, "SMTP (TLS)", func(ctx context.Context, a string) error { return acc.ServeSMTP(ctx, a, true) }},
	} {
		if s.addr == "" {
			continue
		}
		go func() {
			log.Printf("mail away: %s for your phone through the relay, on %s", s.what, s.addr)
			if err := s.serve(ctx, s.addr); err != nil {
				log.Printf("mail away: %s: %v", s.what, err)
			}
		}()
	}
	return nil
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// readAwayPassword reads the phone's password: at least 12 characters, so
// it can be typed on a phone yet can't be guessed through the lock on
// wrong passwords.
func readAwayPassword(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	pw := strings.TrimSpace(string(b))
	if len(pw) < 12 {
		return "", fmt.Errorf("%s: the password must have at least 12 characters", path)
	}
	return pw, nil
}

// newAwayPassword is 12 letters and digits in threes, such as kp7-mx2-qa9-tfe,
// leaving out the ones easily mixed up (0/o, 1/l/i): about 60 bits.
func newAwayPassword() string {
	const set = "abcdefghjkmnpqrstuvwxyz23456789"
	b := make([]byte, 12)
	rand.Read(b)
	var out []byte
	for i, c := range b {
		if i > 0 && i%3 == 0 {
			out = append(out, '-')
		}
		out = append(out, set[int(c)%len(set)])
	}
	return string(out)
}
