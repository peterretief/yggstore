package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/peterretief/yggstore/internal/atomicfile"
	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/files"
	"github.com/peterretief/yggstore/internal/maillog"
	"github.com/peterretief/yggstore/internal/manifest"
)

// A mailbox kept in step with its log on the web nodes (package maillog;
// docs/mail-anywhere.md, step 2). Each change to the mailbox is a Change,
// sealed for the owner in a log entry. A web node writes "add" when it
// takes a message; the owner's devices write a Change for each thing they
// do (Box.Journal), and apply everyone's (Sync).
//
// A Change from the owner carries a MAC that only the owner's key can make
// (and check): anyone in the group can add an entry to a log, but only the
// owner can move, flag or delete their mail. A web node's "add" has none;
// it can only add a message, as mail coming in does.
//
// Every device applies entries in the one order of the log (time, web
// node, number), and for each message keeps the place of the last entry
// it applied, so the newest change wins wherever it was made.

// Change is one change to a mailbox.
type Change struct {
	Op       string          `json:"op"` // add, set or del
	ID       string          `json:"id"`
	Stub     json.RawMessage `json:"stub,omitempty"`     // add: where the sealed message is in the group
	Received int64           `json:"received,omitempty"` // add
	InGroup  string          `json:"in_group,omitempty"` // add
	Folder   string          `json:"folder,omitempty"`   // add (owner), set
	Flags    []string        `json:"flags,omitempty"`    // add (owner), set
	MAC      string          `json:"mac,omitempty"`      // the owner's
}

// SealChange seals a change for a mailbox's owner, as a web node does.
func SealChange(code string, c Change) ([]byte, error) {
	c.MAC = ""
	data, _ := json.Marshal(c)
	return Seal(code, data)
}

// macKey is the key of the owner's MACs: from their key agreed with their
// own public key, which only their key can do.
func (b *Box) macKey() ([]byte, error) {
	if b.ID == nil {
		return nil, errors.New("no sharing key")
	}
	secret, err := b.ID.Agree(b.ID.PublicKey())
	if err != nil {
		return nil, err
	}
	return hkdf.Key(sha256.New, secret, nil, "yggstore mailbox log v1", 32)
}

func (b *Box) mac(c Change) (string, error) {
	key, err := b.macKey()
	if err != nil {
		return "", err
	}
	c.MAC = ""
	data, _ := json.Marshal(c)
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}

// sealOwn seals one of the owner's own changes, with its MAC.
func (b *Box) sealOwn(c Change) ([]byte, error) {
	mac, err := b.mac(c)
	if err != nil {
		return nil, err
	}
	c.MAC = mac
	data, _ := json.Marshal(c)
	return Seal(b.ID.Code(), data)
}

// open opens a log entry's change, checking that one the owner made really
// is theirs.
func (b *Box) openChange(e maillog.Entry) (Change, error) {
	sealed, err := e.Decode()
	if err != nil {
		return Change{}, err
	}
	data, err := Open(b.ID, sealed)
	if err != nil {
		return Change{}, err
	}
	var c Change
	if err := json.Unmarshal(data, &c); err != nil {
		return Change{}, err
	}
	if !validName.MatchString(c.ID) {
		return Change{}, errors.New("bad message ID")
	}
	switch e.By {
	case maillog.ByOwner:
		want, err := b.mac(c)
		if err != nil || !hmac.Equal([]byte(want), []byte(c.MAC)) {
			return Change{}, errors.New("not the owner's")
		}
	case maillog.ByWeb:
		if c.Op != "add" {
			return Change{}, errors.New("a web node can only add mail")
		}
		c.Folder, c.Flags = "", nil
	default:
		return Change{}, errors.New("unknown writer")
	}
	return c, nil
}

// journalFile, in .yggstore, says the mailbox is kept in step with its
// log, so every Box on it notes its changes (a Sync makes it).
const journalFile = "log-on"

// pendingFile, in .yggstore, holds the owner's changes made here that no
// web node has yet, one per line.
const pendingFile = "log-pending.jsonl"

// note keeps a change made here, to send to the log (if Journal is on).
// The caller holds the lock.
func (b *Box) note(c Change) {
	if !b.Journal && fileSize(filepath.Join(b.Dir, metaDir, journalFile)) == 0 {
		return
	}
	data, _ := json.Marshal(c)
	os.MkdirAll(filepath.Join(b.Dir, metaDir), 0o700)
	f, err := os.OpenFile(filepath.Join(b.Dir, metaDir, pendingFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(data, '\n'))
	f.Close()
}

func (b *Box) pending() []Change {
	f, err := os.Open(filepath.Join(b.Dir, metaDir, pendingFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Change
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var c Change
		if json.Unmarshal(sc.Bytes(), &c) == nil {
			out = append(out, c)
		}
	}
	return out
}

// addChange is the change that adds a message with its stub, from the
// mailbox's own notes.
func (b *Box) addChange(id string) (Change, bool) {
	stub, err := os.ReadFile(b.metaPath(id, ".ystub"))
	if err != nil || !json.Valid(stub) {
		return Change{}, false
	}
	m := b.readMeta(id)
	c := Change{Op: "add", ID: id, Stub: json.RawMessage(bytes.TrimSpace(stub)), Received: m.Received, InGroup: m.InGroup}
	if l, ok := b.find(id); ok {
		_, info := splitName(l.name)
		c.Folder, c.Flags = l.folder, b.loadKeywords().flagsOf(info)
	}
	return c, true
}

// version is where in the log a message's last applied change was:
// "TIME NODE SEQ", compared as an entry's place.
func versionOf(e maillog.Entry) string { return fmt.Sprintf("%d %s %d", e.Time, e.Node, e.Seq) }

func parseVersion(v string) (maillog.Entry, bool) {
	var e maillog.Entry
	_, err := fmt.Sscanf(v, "%d %s %d", &e.Time, &e.Node, &e.Seq)
	return e, err == nil
}

// logState, in .yggstore/log.json, is how far this device has applied each
// web node's copy of the log, and each message's last applied change.
type logState struct {
	Got       map[string]int64  `json:"got"`       // per web node: the got time reached
	Versions  map[string]string `json:"versions"`  // per message
	Published bool              `json:"published"` // the whole mailbox was sent once
	// Missing are log entries adding a message that couldn't be fetched
	// from the group yet (too few of its parts reachable), to try again.
	Missing map[string]maillog.Entry `json:"missing,omitempty"`
}

func (b *Box) loadLogState() logState {
	var st logState
	data, _ := os.ReadFile(filepath.Join(b.Dir, metaDir, "log.json"))
	json.Unmarshal(data, &st)
	if st.Got == nil {
		st.Got = map[string]int64{}
	}
	if st.Versions == nil {
		st.Versions = map[string]string{}
	}
	if st.Missing == nil {
		st.Missing = map[string]maillog.Entry{}
	}
	return st
}

func (b *Box) saveLogState(st logState) error {
	os.MkdirAll(filepath.Join(b.Dir, metaDir), 0o700)
	data, _ := json.Marshal(st)
	return atomicfile.Replace(filepath.Join(b.Dir, metaDir, "log.json"), data, 0o600)
}

// Sync keeps a mailbox in step with its log on the web nodes: it sends the
// changes made here, and applies everyone's.
type Sync struct {
	Box *Box
	// WebNodes are the group's web nodes' node API addresses, to try in
	// turn.
	WebNodes func(ctx context.Context) []string
	HTTP     *http.Client  // to the web nodes' API
	Client   client.Client // to fetch messages from the group
	Logf     func(string, ...any)
	// MaxFetch is how many messages one round fetches from the group at
	// most (0: FetchPerRound; below 0: no limit). The rest wait for the
	// next round, so a mailbox that gains thousands of messages at once
	// (an import) comes in a little at a time, not all in one go.
	MaxFetch int
	// SendOnly sends this device's changes and applies none: for a copy
	// made only to add to the mailbox, such as an import.
	SendOnly bool

	fetched int // this round
}

// FetchPerRound is how many messages a round fetches at most, unless
// Sync.MaxFetch says otherwise.
const FetchPerRound = 50

// errEnough stops a round that has fetched as many messages as it may.
var errEnough = errors.New("fetched enough messages for this round")

func (s *Sync) mayFetch() bool {
	max := s.MaxFetch
	if max == 0 {
		max = FetchPerRound
	}
	return max < 0 || s.fetched < max
}

func (s *Sync) logf(f string, a ...any) {
	if s.Logf != nil {
		s.Logf(f, a...)
	}
}

// Run syncs every interval until ctx ends.
func (s *Sync) Run(ctx context.Context, every time.Duration) {
	for {
		if _, err := s.Once(ctx); err != nil {
			s.logf("mail log: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// Once sends what is pending and applies what is new, from the first web
// node that answers. It returns how many changes it applied.
func (s *Sync) Once(ctx context.Context) (int, error) {
	b := s.Box
	if b.ID == nil {
		return 0, errors.New("no sharing key")
	}
	s.fetched = 0
	box := maillog.BoxID(b.ID.Code())
	nodes := s.WebNodes(ctx)
	if len(nodes) == 0 {
		return 0, errors.New("no web node answers")
	}
	// Mail for a domain just given its own folder moves there.
	if n, err := b.SortInbox(); err != nil {
		s.logf("mail: sorting the Inbox by domain: %v", err)
	} else if n > 0 {
		s.logf("mail: moved %d messages from the Inbox into their domains' folders", n)
	}
	// The first time, the whole mailbox goes in the log, so other devices
	// can rebuild it.
	unlock := b.lock()
	os.MkdirAll(filepath.Join(b.Dir, metaDir), 0o700)
	if fileSize(filepath.Join(b.Dir, metaDir, journalFile)) == 0 {
		os.WriteFile(filepath.Join(b.Dir, metaDir, journalFile), []byte("this mailbox is kept in step with its log on the web nodes\n"), 0o600)
	}
	b.fileIncoming() // mail the node collected: its "add" goes to the log
	if st := b.loadLogState(); !st.Published {
		for id := range b.scan() {
			if c, ok := b.addChange(id); ok {
				b.note(c)
			}
		}
		st.Published = true
		b.saveLogState(st)
	}
	pend := b.pending()
	unlock()
	// Send what was done here, in order.
	sent := 0
	for _, c := range pend {
		data, err := b.sealOwn(c)
		if err != nil {
			return 0, err
		}
		var lastErr error
		for _, addr := range nodes {
			if _, lastErr = maillog.Send(ctx, s.HTTP, addr, box, data); lastErr == nil {
				break
			}
		}
		if lastErr != nil {
			break // the rest next time
		}
		sent++
	}
	if sent > 0 {
		unlock := b.lock()
		rest := b.pending()[sent:]
		var buf bytes.Buffer
		for _, c := range rest {
			data, _ := json.Marshal(c)
			buf.Write(append(data, '\n'))
		}
		err := atomicfile.Replace(filepath.Join(b.Dir, metaDir, pendingFile), buf.Bytes(), 0o600)
		unlock()
		if err != nil {
			return 0, err
		}
	}
	if s.SendOnly {
		if sent < len(pend) {
			return 0, fmt.Errorf("sent %d of %d changes; the rest next time", sent, len(pend))
		}
		return 0, nil
	}
	// Messages that couldn't be fetched before.
	unlock = b.lock()
	missing := b.loadLogState().Missing
	unlock()
	for _, e := range missing {
		if c, err := b.openChange(e); err == nil {
			if _, err := s.apply(ctx, e, c); err == nil {
				s.noteMissing(e, false)
			}
		}
	}
	// Apply, from the first web node that answers.
	var lastErr error
	for _, addr := range nodes {
		n, err := s.pullFrom(ctx, addr, box)
		if err == nil || errors.Is(err, errEnough) {
			return n, nil // enough: the rest next round, from where this stopped
		}
		lastErr = err
	}
	return 0, lastErr
}

func (s *Sync) pullFrom(ctx context.Context, addr, box string) (int, error) {
	b := s.Box
	unlock := b.lock()
	st := b.loadLogState()
	unlock()
	applied := 0
	got, err := maillog.Fetch(ctx, s.HTTP, addr, box, st.Got[addr], func(es []maillog.Entry) error {
		slices.SortStableFunc(es, func(x, y maillog.Entry) int {
			if x.Before(y) {
				return -1
			}
			if y.Before(x) {
				return 1
			}
			return 0
		})
		for _, e := range es {
			c, err := b.openChange(e)
			if err != nil {
				s.logf("mail log: skipping entry %s: %v", e.ID, err)
				continue
			}
			ok, err := s.apply(ctx, e, c)
			if errors.Is(err, errEnough) {
				return err // keeps this batch's place in the log, to carry on next round
			}
			var nf notFetched
			if errors.As(err, &nf) {
				// Don't hold up the rest of the log: try it again later.
				s.logf("mail log: %s not fetched yet (will try again): %v", c.ID, nf.err)
				s.noteMissing(e, true)
				continue
			}
			if err != nil {
				return fmt.Errorf("entry %s (%s %s): %w", e.ID, c.Op, c.ID, err)
			}
			if ok {
				applied++
			}
		}
		return nil
	})
	unlock = b.lock()
	st = b.loadLogState()
	if got > st.Got[addr] {
		st.Got[addr] = got
		b.saveLogState(st)
	}
	unlock()
	return applied, err
}

// apply makes one change to the mailbox here, if it is newer than the last
// one applied to that message. A message to add is fetched from the group
// if it isn't here.
func (s *Sync) apply(ctx context.Context, e maillog.Entry, c Change) (bool, error) {
	b := s.Box
	unlock := b.lock()
	st := b.loadLogState()
	if v, ok := parseVersion(st.Versions[c.ID]); ok && !v.Before(e) {
		unlock()
		return false, nil // already has this, or something newer
	}
	_, here := b.find(c.ID)
	pendingHere := slices.ContainsFunc(b.pending(), func(p Change) bool { return p.ID == c.ID })
	archived := b.archived(c.ID)
	unlock()
	if pendingHere {
		return false, nil // a change made here is on its way, and comes after
	}
	if archived {
		return false, nil // archived on this device (see archive.go): left alone
	}
	switch c.Op {
	case "add":
		if !here {
			if !s.mayFetch() {
				return false, errEnough
			}
			s.fetched++
			if err := s.fetch(ctx, c); err != nil {
				return false, err
			}
		}
		if e.By == maillog.ByOwner && c.Folder != "" {
			if err := b.place(c.ID, c.Folder, c.Flags); err != nil && !errors.Is(err, ErrNoMessage) {
				return false, err
			}
		}
		if len(c.Stub) > 0 {
			if _, err := os.Stat(b.metaPath(c.ID, ".ystub")); err != nil {
				os.MkdirAll(filepath.Join(b.Dir, metaDir), 0o700)
				atomicfile.Replace(b.metaPath(c.ID, ".ystub"), c.Stub, 0o600)
			}
		}
	case "set":
		if !here {
			break // a change to a message this device hasn't got (yet)
		}
		if err := b.place(c.ID, c.Folder, c.Flags); err != nil && !errors.Is(err, ErrNoMessage) {
			return false, err
		}
	case "del":
		if here {
			if err := b.forget(c.ID); err != nil {
				return false, err
			}
		}
	default:
		return false, nil
	}
	unlock = b.lock()
	st = b.loadLogState()
	st.Versions[c.ID] = versionOf(e)
	err := b.saveLogState(st)
	unlock()
	return true, err
}

// notFetched is a message the group couldn't give now.
type notFetched struct{ err error }

func (e notFetched) Error() string { return e.err.Error() }

func (s *Sync) noteMissing(e maillog.Entry, missing bool) {
	defer s.Box.lock()()
	st := s.Box.loadLogState()
	if missing {
		st.Missing[e.ID] = e
	} else {
		delete(st.Missing, e.ID)
	}
	s.Box.saveLogState(st)
}

// fetch brings a message in the log into the mailbox from the group.
func (s *Sync) fetch(ctx context.Context, c Change) error {
	b := s.Box
	if len(c.Stub) == 0 {
		return errors.New("no stub to fetch it with")
	}
	m, err := manifest.Unmarshal(c.Stub)
	if err != nil {
		return err
	}
	if m.PlaintextSize > MaxSize {
		return errors.New("too large for a message")
	}
	var buf bytes.Buffer
	if err := files.Get(ctx, s.Client, m, &buf, func(string, ...any) {}); err != nil {
		return notFetched{err}
	}
	raw, err := Open(b.ID, buf.Bytes())
	if err != nil {
		return err
	}
	defer b.lock()()
	if _, ok := b.find(c.ID); ok {
		return nil
	}
	folder := Inbox
	if f, ok := b.canonicalFolder(c.Folder); ok {
		folder = f
	} else if c.Folder != "" && !strings.ContainsAny(c.Folder, "/\\:") && !strings.HasPrefix(c.Folder, ".") {
		folder = c.Folder // a folder made on another device
	} else if c.Folder == "" && !strings.HasPrefix(c.ID, "sent-") {
		// New mail, as fileIncoming files it: in its domain's folder, if
		// it has one.
		if f := b.loadDomainFolders().folderFor(raw); f != "" {
			folder = f
		}
	}
	received := time.Now()
	if c.Received != 0 {
		received = time.UnixMilli(c.Received)
	}
	k := b.loadKeywords()
	if _, err := b.writeMessage(c.ID, folder, c.Flags, raw, received, k); err != nil {
		return err
	}
	b.saveKeywords(k)
	u := b.loadUIDs(folder, b.validity(), 0)
	u.add(c.ID, 0)
	b.saveUIDs(folder, u)
	meta := Meta{Received: received.UnixMilli(), InGroup: c.InGroup, Sent: strings.HasPrefix(c.ID, "sent-"), Folder: folder, Flags: c.Flags}
	if err := b.writeMetaFile(c.ID, meta); err != nil {
		return err
	}
	return atomicfile.Replace(b.metaPath(c.ID, ".ystub"), c.Stub, 0o600)
}

// place puts a message in a folder with flags, from another device's
// change: not noted again for the log.
func (b *Box) place(id, folder string, flags []string) error {
	defer b.lock()()
	l, ok := b.find(id)
	if !ok {
		return ErrNoMessage
	}
	if folder == "" {
		folder = l.folder
	}
	if _, ok := b.canonicalFolder(folder); !ok {
		for _, sub := range []string{"tmp", "new", "cur"} {
			os.MkdirAll(filepath.Join(b.folderDir(folder), sub), 0o700)
		}
	}
	k := b.loadKeywords()
	if _, err := b.rename(l, folder, flags, k); err != nil {
		return err
	}
	b.saveKeywords(k)
	v := b.validity()
	if l.folder != folder {
		from, to := b.loadUIDs(l.folder, v, 0), b.loadUIDs(folder, v, 0)
		delete(from.uids, id)
		from.changed = true
		to.add(id, 0)
		b.saveUIDs(l.folder, from)
		b.saveUIDs(folder, to)
	}
	m := b.readMeta(id)
	m.Folder, m.Flags = folder, k.flagsOf(k.info(flags))
	return b.writeMetaFile(id, m)
}

// forget removes a message here, from another device's delete (which took
// its copy out of the group).
func (b *Box) forget(id string) error {
	defer b.lock()()
	if l, ok := b.find(id); ok {
		if err := os.Remove(b.path(l)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, p := range []string{b.metaPath(id, ".json"), b.metaPath(id, ".ystub")} {
		os.Remove(p)
	}
	b.mu.Lock()
	delete(b.cache, id)
	b.mu.Unlock()
	return nil
}
