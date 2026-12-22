package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	netmail "net/mail"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/backend"

	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/mailbridge"
	"github.com/peterretief/yggstore/internal/peers"
)

// MailPrograms serves the box's people's mailboxes to mail programs on
// the box's own network (Outlook, Thunderbird, a phone's mail app): IMAP
// and SMTP over TLS, with the certificate the group's root signs for the
// box (docs/mail.md). Each person signs in with their name or address and
// their own password, the same as for webmail.
//
// relays are the relay's overlay addresses: it passes on connections from
// anywhere, for laptops away from the box's network (docs/mail.md).
func (u *Users) MailPrograms(certs *TLS, relays []net.IP, debug bool) *mailbridge.Accounts {
	mp := &mailPrograms{u: u, tries: map[string][]time.Time{}}
	return &mailbridge.Accounts{
		Open:   mp.open,
		TLS:    &tls.Config{GetCertificate: certs.GetCertificate, MinVersion: tls.VersionTLS12},
		Allow:  onBoxNetworkIP,
		Relays: relays,
		Debug:  debug,
		Wire:   strings.FieldsFunc(os.Getenv("YGGSTORE_MAIL_WIRE"), func(r rune) bool { return r == ',' || r == ' ' }),
		Log:    u.cfg.Logf,
	}
}

type mailPrograms struct {
	u     *Users
	mu    sync.Mutex
	tries map[string][]time.Time // failed sign-ins, by address
}

// failedLately counts an address's failed sign-ins in the last quarter of
// an hour (mail programs sign in often, so only failures count).
func (mp *mailPrograms) failedLately(ip string, now time.Time, add bool) int {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	keep := mp.tries[ip][:0]
	for _, t := range mp.tries[ip] {
		if now.Sub(t) < 15*time.Minute {
			keep = append(keep, t)
		}
	}
	if add {
		keep = append(keep, now)
	}
	if len(keep) == 0 {
		delete(mp.tries, ip)
	} else {
		mp.tries[ip] = keep
	}
	return len(keep)
}

// signInName finds who a mail program's user name means: their name on
// the box, the address their mail comes to, or (as for webmail) the part
// before the @.
func signInName(st HubState, list []peers.Peer, self, name string, routed func(Person) string) (Person, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, q := range st.People {
		if strings.EqualFold(q.Name, name) || (strings.Contains(name, "@") && routed(q) == name) {
			return q, true
		}
		if slices.Contains(insideAddresses(list, self, q.Name, ""), name) {
			return q, true
		}
	}
	local, _, _ := strings.Cut(name, "@")
	for _, q := range st.People {
		if peers.LocalPart(q.Name) == peers.LocalPart(local) {
			return q, true
		}
	}
	return Person{}, false
}

func (mp *mailPrograms) open(ctx context.Context, username, password, ip string) (*mailbridge.Bridge, error) {
	now := time.Now()
	if mp.failedLately(ip, now, false) >= 10 {
		return nil, errors.New("too many wrong passwords from here: wait a quarter of an hour")
	}
	u := mp.u
	ps := u.cfg.People
	if ps == nil {
		return nil, errors.New("this box has no people")
	}
	st, err := Load(u.cfg.StatePath)
	if err != nil {
		return nil, err
	}
	list, err := peers.Load(u.cfg.PeersPath)
	if err != nil {
		return nil, err
	}
	routed := func(q Person) string {
		if box, err := ps.Mailbox(q); err == nil {
			return routedAddress(box)
		}
		return ""
	}
	p, found := signInName(st, list, ps.cfg.Self, username, routed)
	if !found || !p.Active() || !p.Password.Live(now) || !p.Password.Matches(password) {
		mp.failedLately(ip, now, true)
		return nil, backend.ErrInvalidCredentials
	}
	if p.Password.Temp {
		return nil, errors.New("choose your own password first: sign in to webmail once")
	}
	box, err := ps.Mailbox(p)
	if err != nil {
		return nil, err
	}
	c := ps.cfg.Client
	name := p.Name
	return &mailbridge.Bridge{Box: box, Log: u.cfg.Logf, Trace: traceName(name),
		Keep: func(ctx context.Context, raw []byte, folder string, flags []string, date time.Time) error {
			online, err := ps.cfg.Online(ctx)
			if err != nil {
				return err
			}
			id, err := box.Keep(ctx, c, online, raw, folder, flags, date)
			if err != nil && id != "" {
				u.cfg.Logf("mail programs: %s: %s: %v (kept on the box only for now)", name, id, err)
				return nil
			}
			return err
		},
		Delete: func(ctx context.Context, id string) error { return box.Delete(ctx, c, id) },
		Send: func(ctx context.Context, raw []byte, rcpts []string) error {
			return mp.send(ctx, name, box, raw, rcpts)
		},
	}, nil
}

// send sends a message a person's mail program gives the box, if its From
// is one of their addresses, and counts it against their daily limit as
// webmail does.
func (mp *mailPrograms) send(ctx context.Context, name string, box *mail.Box, raw []byte, rcpts []string) error {
	u := mp.u
	ps := u.cfg.People
	msg, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("that message can't be read: %w", err)
	}
	from, err := netmail.ParseAddress(msg.Header.Get("From"))
	if err != nil {
		return errors.New("the message has no From address")
	}
	st, err := Load(u.cfg.StatePath)
	if err != nil {
		return err
	}
	i := st.person(name)
	if i < 0 {
		return errors.New("you're no longer on this box")
	}
	list, err := peers.Load(u.cfg.PeersPath)
	if err != nil {
		return err
	}
	if _, err := fromFor(list, ps.cfg.Self, st.People[i], box, from.Address); err != nil {
		return err
	}
	now := time.Now()
	if _, err := Update(ctx, u.cfg.StatePath, func(s *HubState) error { return s.reserve(name, len(rcpts), now) }); err != nil {
		return err
	}
	online, err := ps.cfg.Online(ctx)
	if err == nil {
		err = mail.Send(ctx, ps.cfg.Client, online, raw, rcpts)
	}
	if err != nil {
		unreserve(ctx, u.cfg.StatePath, name, len(rcpts), now)
		return fmt.Errorf("it couldn't be sent just now: %w", err)
	}
	u.cfg.Logf("hub: %s sent mail from %s to %d recipient(s) with their mail program", name, from.Address, len(rcpts))
	return nil
}

// onBoxNetworkIP says whether a machine is on the box's own network (or
// the box itself): mail programs are served there only.
func onBoxNetworkIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// traceName is the person's name if YGGSTORE_MAIL_TRACE (names, separated
// by commas) lists them: their mail programs' FETCHes are then logged, by
// what they ask and how much came back, never the mail itself.
func traceName(name string) string {
	for _, n := range strings.Split(os.Getenv("YGGSTORE_MAIL_TRACE"), ",") {
		if n = strings.TrimSpace(n); n != "" && strings.EqualFold(n, name) {
			return name
		}
	}
	return ""
}
