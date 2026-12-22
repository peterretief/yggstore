package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/mailbridge"
	"github.com/peterretief/yggstore/internal/msg"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/share"
	"github.com/peterretief/yggstore/internal/transport"
)

const mailUsage = `yggstore mail: the group's email (see docs/mail.md)

  yggstore mail address ADDRESS   set your address; prints your entries for the mail
                                  Worker's MAILBOXES and the web nodes' -mail-out file
  yggstore mail domain-folders [DOMAIN...]   keep each domain's mail in a folder of its
                                  own, named after it (no DOMAIN: show them; "-": none)
  yggstore mail token   FILE      make the Worker's token (if FILE is missing) and print it
  yggstore mail relay   FILE      make a -mail-out file to fill in (if FILE is missing)
  yggstore mail list              your mailbox, newest first
  yggstore mail read    ID        one message (-raw for it as it arrived)
  yggstore mail send -to ADDRESSES -subject TEXT [-cc ...] [-bcc ...] < BODY
                                  send a plain-text message from your address
  yggstore mail bridge            settings for Thunderbird or another mail program
  yggstore mail standby [-config ~/.yggstore/mail-standby.json]
                                  keep copies of mailboxes here and serve them through the
                                  relay while their machines are down (docs/mail-standby.md)
  yggstore mail import -mailbox COPY -sharing-key KEY MAILDIR
                                  add someone's old mail (a Maildir, such as Dovecot's) to
                                  their mailbox through its log: COPY is a new folder here
  yggstore mail archive [-days 90]   pack mail older than that into compressed files
                                  (~/.yggstore/mail-archive/FOLDER/YYYY-MM.tar.zst) and
                                  take it out of the mailbox, on this machine only

Options: -mailbox ~/.yggstore/mail, -sharing-key ~/.yggstore/sharing.key,
-peers (send).
`

func cmdMail(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, mailUsage)
		os.Exit(2)
	}
	sub := args[0]
	fs := flag.NewFlagSet("mail "+sub, flag.ExitOnError)
	boxDir := fs.String("mailbox", filepath.Join(yggstoreHome(), "mail"), "your mailbox")
	keyPath := fs.String("sharing-key", filepath.Join(yggstoreHome(), "sharing.key"), "your sharing key")
	tname := fs.String("transport", "ygg", "ygg or loopback (address)")
	raw := fs.Bool("raw", false, "print the message as it arrived (read)")
	peersPath := fs.String("peers", defaultPeers(), "allow-list of peers (send)")
	to := fs.String("to", "", "recipients, comma-separated (send)")
	cc := fs.String("cc", "", "copies (send)")
	bcc := fs.String("bcc", "", "hidden copies (send)")
	subject := fs.String("subject", "", "subject (send)")
	name := fs.String("name", "", "your name, shown with your address (send)")
	var extra []string
	fs.Func("header", "an X- header of your own, as \"X-Name: value\" (send; can be repeated)", func(s string) error {
		extra = append(extra, s)
		return nil
	})
	auto := fs.Bool("auto", false, "a program sends it, not a person: marked Auto-Submitted, so nothing answers it or passes it on (send)")
	fromFlag := fs.String("from", "", "send as this address, if it's this node's: your internal one (NAME@GROUP.internal, which stays in the group), or an app's (send)")
	days := fs.Int("days", 90, "archive mail older than this many days (archive)")
	archiveDir := fs.String("archive", filepath.Join(yggstoreHome(), "mail-archive"), "where archived mail goes (archive)")
	pause := fs.Duration("pause", 100*time.Millisecond, "wait between messages (import)")
	standbyConfig := fs.String("config", filepath.Join(yggstoreHome(), "mail-standby.json"), "the standby's file (standby)")
	fs.Parse(args[1:])
	box := func() (*mail.Box, error) {
		id, err := share.Load(*keyPath)
		if err != nil {
			return nil, fmt.Errorf("sharing key: %w", err)
		}
		return &mail.Box{Dir: *boxDir, ID: id}, nil
	}

	switch sub {
	case "standby":
		return runMailStandby(ctx, *standbyConfig, *peersPath)
	case "import":
		if fs.NArg() != 1 {
			return errors.New("usage: yggstore mail import -mailbox COPY -sharing-key KEY MAILDIR")
		}
		return runMailImport(ctx, *boxDir, *keyPath, *peersPath, fs.Arg(0), *pause)
	case "archive":
		if *days < 1 {
			return errors.New("-days must be at least 1")
		}
		n, err := (&mail.Box{Dir: *boxDir}).Archive(time.Now().AddDate(0, 0, -*days), *archiveDir)
		fmt.Printf("Archived %d messages into %s\n", n, *archiveDir)
		return err
	case "domain-folders":
		b := &mail.Box{Dir: *boxDir}
		if fs.NArg() > 0 {
			domains := fs.Args()
			if len(domains) == 1 && domains[0] == "-" {
				domains = nil
			}
			if err := b.SetDomainFolders(domains); err != nil {
				return err
			}
		}
		if ds := b.DomainFolders(); len(ds) > 0 {
			fmt.Printf("Each in a folder of its own (mail already in the Inbox moves within a minute):\n  %s\n", strings.Join(ds, "\n  "))
		} else {
			fmt.Println("All mail comes into the Inbox.")
		}
		return nil
	case "address":
		if fs.NArg() != 1 || !strings.Contains(fs.Arg(0), "@") {
			return errors.New("usage: yggstore mail address you@example.org")
		}
		id, err := share.LoadOrCreate(*keyPath)
		if err != nil {
			return fmt.Errorf("sharing key: %w", err)
		}
		t, err := transport.ByName(*tname)
		if err != nil {
			return err
		}
		ip, err := t.LocalIP()
		if err != nil {
			return err
		}
		addr := strings.ToLower(fs.Arg(0))
		if err := (&mail.Box{Dir: *boxDir}).SetAddress(addr); err != nil {
			return err
		}
		entry, _ := json.Marshal(map[string]string{"node": ip.String(), "code": id.Code()})
		fmt.Printf("For the mail Worker's MAILBOXES (receiving):\n  %q: %s\n", addr, entry)
		fmt.Printf("For \"senders\" in the web nodes' -mail-out file (sending):\n  %q: %q\n", addr, ip.String())
		return nil

	case "relay":
		if fs.NArg() != 1 {
			return errors.New("usage: yggstore mail relay FILE")
		}
		f, err := os.OpenFile(fs.Arg(0), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s is there already", fs.Arg(0))
		} else if err != nil {
			return err
		}
		if _, err := f.WriteString(mail.RelayExample); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		fmt.Printf("made %s: fill in the relay's user and password, and the senders (see docs/mail.md)\n", fs.Arg(0))
		return nil

	case "bridge":
		addr := (&mail.Box{Dir: *boxDir}).Address()
		if addr == "" {
			return errors.New("set your address first: yggstore mail address you@example.org")
		}
		pw, err := msg.LoadOrCreateToken(filepath.Join(yggstoreHome(), "mail-bridge.password"))
		if err != nil {
			return err
		}
		ihost, iport, _ := net.SplitHostPort(mailbridge.DefaultIMAP)
		shost, sport, _ := net.SplitHostPort(mailbridge.DefaultSMTP)
		fmt.Printf(`The dashboard serves your mailbox to mail programs on this machine.
In Thunderbird: Account Settings > Account Actions > Add Mail Account, then
"Configure manually":

  Your name:      as you like
  Email address:  %[1]s
  Password:       %[2]s

  Incoming  IMAP  server %[3]s  port %[4]s  connection security: None  authentication: Normal password
  Outgoing  SMTP  server %[5]s  port %[6]s  connection security: None  authentication: Normal password
  Username (both): %[1]s

Thunderbird warns that the connection isn't encrypted: it never leaves this
machine, so confirm. Keep the password private; it is in
%[7]s.
`, addr, pw, ihost, iport, shost, sport, filepath.Join(yggstoreHome(), "mail-bridge.password"))
		return nil

	case "send":
		b, err := box()
		if err != nil {
			return err
		}
		from := b.Address()
		if *fromFlag != "" {
			from = *fromFlag // the web nodes say whether this node may send as it
		}
		if from == "" {
			return errors.New("no address to send from: set yours with yggstore mail address you@example.org")
		}
		body, err := io.ReadAll(io.LimitReader(os.Stdin, mail.MaxSize))
		if err != nil {
			return err
		}
		raw, rcpts, err := mail.Draft{From: from, Name: *name, To: *to, Cc: *cc, Bcc: *bcc, Subject: *subject, Text: string(body), Extra: extra, Auto: map[bool]string{true: "auto-generated"}[*auto]}.Compose()
		if err != nil {
			return err
		}
		list, err := peers.Load(*peersPath)
		if err != nil {
			return err
		}
		c := client.New()
		if err := mail.Send(ctx, c, list, raw, rcpts); err != nil {
			return err
		}
		fmt.Printf("sent to %s\n", strings.Join(rcpts, ", "))
		if id, err := b.KeepSent(ctx, c, list, raw); err != nil {
			fmt.Fprintf(os.Stderr, "the sent copy: %v\n", err)
		} else {
			fmt.Printf("kept as %s\n", id)
		}
		return nil

	case "token":
		if fs.NArg() != 1 {
			return errors.New("usage: yggstore mail token FILE")
		}
		path := fs.Arg(0)
		if b, err := os.ReadFile(path); err == nil {
			fmt.Println(strings.TrimSpace(string(b)))
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		secret := make([]byte, 32)
		rand.Read(secret)
		token := base64.RawURLEncoding.EncodeToString(secret)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.WriteString(token + "\n"); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		fmt.Println(token)
		return nil

	case "list":
		b, err := box()
		if err != nil {
			return err
		}
		list, err := b.List()
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("no mail")
		}
		for _, s := range list {
			if s.Error != "" {
				fmt.Printf("%s  (%s)\n", s.ID, s.Error)
				continue
			}
			who := s.From
			if s.Sent {
				who = "to " + s.To
			}
			fmt.Printf("%s  %s  %-30.30s  %s\n", s.ID, time.UnixMilli(s.Received).Format("2006-01-02 15:04"), who, s.Subject)
		}
		return nil

	case "read":
		if fs.NArg() != 1 {
			return errors.New("usage: yggstore mail read ID")
		}
		b, err := box()
		if err != nil {
			return err
		}
		if *raw {
			data, err := b.Raw(fs.Arg(0))
			if err != nil {
				return err
			}
			os.Stdout.Write(data)
			return nil
		}
		m, err := b.Read(fs.Arg(0))
		if err != nil {
			return err
		}
		fmt.Printf("From:    %s\nTo:      %s\n", m.From, m.To)
		if m.Cc != "" {
			fmt.Printf("Cc:      %s\n", m.Cc)
		}
		if m.Date != 0 {
			fmt.Printf("Date:    %s\n", time.UnixMilli(m.Date).Format("Mon 2 Jan 2006 15:04"))
		}
		fmt.Printf("Subject: %s\n\n%s\n", m.Subject, m.Text)
		for _, a := range m.Attachments {
			fmt.Printf("\n[attachment: %s, %s, %s]", a.Name, a.Type, size(int64(a.Size)))
		}
		if len(m.Attachments) > 0 {
			fmt.Println()
		}
		return nil
	}
	fmt.Fprint(os.Stderr, mailUsage)
	os.Exit(2)
	return nil
}
