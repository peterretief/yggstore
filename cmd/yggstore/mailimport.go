package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	ymail "github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/share"
)

// Importing someone's old mail (a Maildir from another mail server, such
// as Dovecot's) into their mailbox, while the machine that keeps their
// mailbox goes on using it: the messages go into a copy of the mailbox
// here, sealed with their key and stored in the group, and reach their
// mailbox through its log, a few each round (mail.FetchPerRound).

// importFolder is the mailbox folder for a Maildir subfolder (".Sent",
// or "" for the Inbox).
func importFolder(sub string) string {
	name := strings.TrimPrefix(sub, ".")
	switch strings.ToLower(name) {
	case "":
		return ymail.Inbox
	case "sent", "sent items", "sent messages", "sent mail":
		return ymail.Sent
	case "drafts":
		return ymail.Drafts
	case "trash", "deleted items", "deleted messages":
		return ymail.Trash
	case "junk", "spam", "junk e-mail", "junk email":
		return ymail.Junk
	case "archive", "archives":
		return ymail.Archive
	}
	return strings.ReplaceAll(name, ".", "-")
}

// maildirFlags are the IMAP flags in a Maildir file name's ":2,"
// part; trashed is whether it is marked to be deleted.
func maildirFlags(name string, isNew bool) (flags []string, trashed bool) {
	_, info, ok := strings.Cut(name, ":2,")
	if !ok || isNew {
		return nil, false
	}
	for _, r := range info {
		switch r {
		case 'D':
			flags = append(flags, `\Draft`)
		case 'F':
			flags = append(flags, `\Flagged`)
		case 'R':
			flags = append(flags, `\Answered`)
		case 'S':
			flags = append(flags, `\Seen`)
		case 'T':
			trashed = true
		}
	}
	return flags, trashed
}

type importMessage struct {
	path, folder, key string
	flags             []string
	received          time.Time
}

// maildirMessages lists a Maildir's messages, oldest first in each folder,
// leaving out those marked to be deleted.
func maildirMessages(src string) ([]importMessage, error) {
	subs := []string{""}
	ents, err := os.ReadDir(src)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if e.IsDir() && strings.HasPrefix(e.Name(), ".") && e.Name() != "." && e.Name() != ".." {
			subs = append(subs, e.Name())
		}
	}
	var out []importMessage
	for _, sub := range subs {
		var here []importMessage
		for _, part := range []string{"cur", "new"} {
			dir := filepath.Join(src, sub, part)
			fs, err := os.ReadDir(dir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, f := range fs {
				if !f.Type().IsRegular() {
					continue
				}
				flags, trashed := maildirFlags(f.Name(), part == "new")
				if trashed {
					continue
				}
				info, err := f.Info()
				if err != nil {
					continue
				}
				base, _, _ := strings.Cut(f.Name(), ":2,")
				folder := importFolder(sub)
				here = append(here, importMessage{path: filepath.Join(dir, f.Name()), folder: folder,
					key: folder + "/" + base, flags: flags, received: info.ModTime()})
			}
		}
		slices.SortStableFunc(here, func(a, b importMessage) int { return a.received.Compare(b.received) })
		out = append(out, here...)
	}
	return out, nil
}

// messageID is a message's Message-ID, or "".
func messageID(raw []byte) string {
	m, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(m.Header.Get("Message-Id"))
}

// importInto keeps each message of src not done before (as the file at
// done lists), pausing between them. It returns how many it added and how
// many it left out as already there.
func importInto(ctx context.Context, src, done string, pause time.Duration,
	keep func(ctx context.Context, raw []byte, folder string, flags []string, received time.Time) error,
	logf func(string, ...any)) (added, skipped int, err error) {
	msgs, err := maildirMessages(src)
	if err != nil {
		return 0, 0, err
	}
	seen := map[string]bool{}
	if f, err := os.Open(done); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			seen[sc.Text()] = true
		}
		f.Close()
	}
	out, err := os.OpenFile(done, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, 0, err
	}
	defer out.Close()
	for i, m := range msgs {
		if ctx.Err() != nil {
			return added, skipped, ctx.Err()
		}
		if seen[m.key] {
			skipped++
			continue
		}
		raw, err := os.ReadFile(m.path)
		if errors.Is(err, os.ErrNotExist) {
			continue // moved by its mail server since the listing: the next run has it
		}
		if err != nil {
			return added, skipped, err
		}
		if len(raw) > ymail.MaxSize {
			logf("leaving out %s: %d bytes, more than a mailbox takes", m.path, len(raw))
			continue
		}
		var keys []string
		if id := messageID(raw); id != "" {
			keys = append(keys, m.folder+"/id:"+id)
		}
		if slices.ContainsFunc(keys, func(k string) bool { return seen[k] }) {
			skipped++
			fmt.Fprintln(out, m.key)
			continue
		}
		if err := keep(ctx, raw, m.folder, m.flags, m.received); err != nil {
			return added, skipped, fmt.Errorf("%s: %w", m.path, err)
		}
		added++
		for _, k := range append(keys, m.key) {
			seen[k] = true
			fmt.Fprintln(out, k)
		}
		if added%100 == 0 {
			logf("added %d of %d", added, len(msgs)-i-1+added)
		}
		if pause > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(pause):
			}
		}
	}
	return added, skipped, nil
}

// runMailImport is `yggstore mail import`.
func runMailImport(ctx context.Context, boxDir, keyPath, peersPath, src string, pause time.Duration) error {
	if st, err := os.Stat(filepath.Join(src, "cur")); err != nil || !st.IsDir() {
		return fmt.Errorf("%s isn't a Maildir (no cur folder)", src)
	}
	id, err := share.Load(keyPath)
	if err != nil {
		return fmt.Errorf("sharing key: %w", err)
	}
	if err := os.MkdirAll(boxDir, 0o700); err != nil {
		return err
	}
	box := &ymail.Box{Dir: boxDir, ID: id, Journal: true}
	c := client.New()
	c.HTTP.Timeout = 2 * time.Minute
	sync := &ymail.Sync{Box: box, Client: c, HTTP: &http.Client{Timeout: time.Minute}, SendOnly: true,
		WebNodes: func(ctx context.Context) []string { return webNodes(ctx, client.New(), peersPath) },
		Logf:     func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }}
	send := func() error {
		var err error
		for range 5 {
			if _, err = sync.Once(ctx); err == nil {
				return nil
			}
			fmt.Fprintf(os.Stderr, "sending to the log: %v (trying again)\n", err)
			time.Sleep(10 * time.Second)
		}
		return err
	}
	// The copy's first round marks it published while it is empty, so
	// nothing goes into the log twice.
	if err := send(); err != nil {
		return err
	}
	list, err := peers.Load(peersPath)
	if err != nil {
		return err
	}
	keep := func(ctx context.Context, raw []byte, folder string, flags []string, received time.Time) error {
		if !slices.Contains(box.Folders(), folder) {
			box.CreateFolder(folder)
		}
		if _, err := box.Keep(ctx, c, list, raw, folder, flags, received); err != nil {
			return err
		}
		return nil
	}
	logf := func(f string, a ...any) { fmt.Printf(f+"\n", a...) }
	added, skipped, err := importInto(ctx, src, filepath.Join(boxDir, "imported.txt"), pause, keep, logf)
	fmt.Printf("added %d messages, %d were in already\n", added, skipped)
	if serr := send(); serr != nil && err == nil {
		err = fmt.Errorf("added, but not all in the log yet (run again to send the rest): %w", serr)
	}
	return err
}
