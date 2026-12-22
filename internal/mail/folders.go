package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/atomicfile"
	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/files"
	"github.com/peterretief/yggstore/internal/peers"
)

// Folders: a message's folder is the Maildir directory it is in, its
// flags are in its file name, and its number (UID) for a mail program is
// in the folder's dovecot-uidlist (see maildir.go). Mail the node
// collects lands in the Inbox; messages written here go to Sent.

// The folders every mailbox has. Others can be made (see CreateFolder).
const (
	Inbox   = "INBOX"
	Sent    = "Sent"
	Drafts  = "Drafts"
	Trash   = "Trash"
	Archive = "Archives"
	Junk    = "Junk"
)

// StandardFolders are always there, in this order.
var StandardFolders = []string{Inbox, Sent, Drafts, Trash, Archive, Junk}

// Entry is a message in a folder.
type Entry struct {
	ID string
	Meta
	Size int64 // bytes, as text
	path string
}

var metaMu sync.Map // per mailbox dir: *sync.Mutex, shared by every Box on it

func (b *Box) lock() func() {
	m, _ := metaMu.LoadOrStore(filepath.Clean(b.Dir), &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func folderOf(m Meta) string {
	switch {
	case m.Folder != "":
		return m.Folder
	case m.Sent:
		return Sent
	}
	return Inbox
}

// Folders lists the mailbox's folders.
func (b *Box) Folders() []string {
	defer b.lock()()
	return append(slices.Clone(StandardFolders), b.customFolders()...)
}

// Validity is the mailbox's UIDVALIDITY.
func (b *Box) Validity() uint32 {
	defer b.lock()()
	b.fileIncoming()
	v := b.validity()
	u := b.loadUIDs(Inbox, v, 0)
	b.saveUIDs(Inbox, u)
	return u.validity
}

// Renumber gives the mailbox a new UIDVALIDITY, keeping every message's
// UID. A copy kept elsewhere (a standby) numbers what reaches it in its own
// order, so it must not share the original's UIDVALIDITY: with its own, a
// mail program that is moved from one to the other sees a new mailbox and
// reads it afresh, instead of asking one copy for the other's numbers
// (which shows as empty or wrong messages).
func (b *Box) Renumber() (uint32, error) {
	defer b.lock()()
	old := b.validity()
	v := uint32(time.Now().Unix())
	if v == old {
		v++
	}
	for _, f := range append(slices.Clone(StandardFolders), b.customFolders()...) {
		u := b.loadUIDs(f, old, 0)
		u.validity, u.changed = v, true
		if err := b.saveUIDs(f, u); err != nil {
			return 0, err
		}
	}
	return v, nil
}

// ErrNoFolder means there is no folder by that name.
var ErrNoFolder = errors.New("no such folder")

// CreateFolder makes a folder.
func (b *Box) CreateFolder(name string) error {
	defer b.lock()()
	if _, ok := b.canonicalFolder(name); ok {
		return errors.New("that folder exists")
	}
	if name == "" || strings.ContainsAny(name, "/\\\r\n\"*%:") || strings.HasPrefix(name, ".") ||
		len(name) > 100 || name == "new" || name == "cur" || name == "tmp" {
		return errors.New("folder names can't start with a dot or contain / \\ \" * % : or line breaks")
	}
	for _, sub := range []string{"tmp", "new", "cur"} {
		if err := os.MkdirAll(filepath.Join(b.folderDir(name), sub), 0o700); err != nil {
			return err
		}
	}
	return nil
}

// DeleteFolder removes an empty folder that isn't a standard one.
func (b *Box) DeleteFolder(name string) error {
	defer b.lock()()
	if !slices.Contains(b.customFolders(), name) {
		return errors.New("only empty folders you made can be removed")
	}
	for _, l := range b.scan() {
		if l.folder == name {
			return errors.New("the folder isn't empty")
		}
	}
	return os.RemoveAll(b.folderDir(name))
}

// entries files what has come in, then lists every message with its UID,
// giving new ones theirs (oldest first) and forgetting those gone. The
// caller holds the lock.
func (b *Box) entries() ([]Entry, error) {
	b.fileIncoming()
	found := b.scan()
	k := b.loadKeywords()
	byFolder := map[string][]Entry{}
	for id, l := range found {
		m := b.readMeta(id)
		_, info := splitName(l.name)
		m.Folder, m.Flags = l.folder, k.flagsOf(info)
		if m.Received == 0 {
			if fi, err := os.Stat(b.path(l)); err == nil {
				m.Received = fi.ModTime().UnixMilli()
			}
		}
		byFolder[l.folder] = append(byFolder[l.folder], Entry{ID: id, Meta: m, Size: fileSize(b.path(l)), path: b.path(l)})
	}
	// Messages not yet filed (no key here) are listed in the Inbox, with
	// no UID, so their counts are right.
	var out []Entry
	if b.ID == nil {
		ents, _ := os.ReadDir(b.Dir)
		for _, e := range ents {
			id, ok := strings.CutSuffix(e.Name(), ".sealed")
			if !ok || !validID.MatchString(id) {
				continue
			}
			if _, filed := found[id]; filed {
				continue
			}
			m := b.readMeta(id)
			out = append(out, Entry{ID: id, Meta: m, Size: fileSize(filepath.Join(b.Dir, e.Name()))})
		}
	}
	v := b.validity()
	for _, folder := range append(slices.Clone(StandardFolders), b.customFolders()...) {
		es := byFolder[folder]
		u := b.loadUIDs(folder, v, 0)
		if len(es) == 0 && len(u.uids) == 0 {
			continue
		}
		sort.SliceStable(es, func(i, j int) bool {
			if es[i].Received != es[j].Received {
				return es[i].Received < es[j].Received
			}
			return es[i].ID < es[j].ID
		})
		here := map[string]bool{}
		for i := range es {
			here[es[i].ID] = true
			es[i].UID = u.add(es[i].ID, 0)
		}
		for id := range u.uids {
			// Forget a UID only when the message is gone, not when it is
			// just not fetched yet (its notes are still here).
			if !here[id] && fileSize(b.metaPath(id, ".json")) == 0 {
				delete(u.uids, id)
				u.changed = true
			}
		}
		if err := b.saveUIDs(folder, u); err != nil {
			return nil, err
		}
		out = append(out, es...)
	}
	b.saveKeywords(k)
	return out, nil
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

// Folder lists a folder's messages in UID order.
func (b *Box) Folder(name string) ([]Entry, error) {
	defer b.lock()()
	name, ok := b.canonicalFolder(name)
	if !ok {
		return nil, ErrNoFolder
	}
	all, err := b.entries()
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, e := range all {
		if folderOf(e.Meta) == name {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out, nil
}

// Entries lists every message in the mailbox, with its folder, flags and
// size.
func (b *Box) Entries() ([]Entry, error) {
	defer b.lock()()
	return b.entries()
}

// UIDNext is the UID the folder's next message will get. It never goes
// down, even when the newest message is moved or deleted.
func (b *Box) UIDNext(name string) (uint32, error) {
	defer b.lock()()
	name, ok := b.canonicalFolder(name)
	if !ok {
		return 0, ErrNoFolder
	}
	if _, err := b.entries(); err != nil {
		return 0, err
	}
	return max(b.loadUIDs(name, b.validity(), 0).next, 1), nil
}

// SetFlags replaces a message's flags (\Seen, \Flagged, ...).
func (b *Box) SetFlags(id string, flags []string) error {
	defer b.lock()()
	return b.setFlags(id, func([]string) []string { return flags })
}

// MarkSeen sets \Seen on a message.
func (b *Box) MarkSeen(id string) error {
	defer b.lock()()
	return b.setFlags(id, func(have []string) []string {
		if slices.Contains(have, `\Seen`) {
			return have
		}
		return append(have, `\Seen`)
	})
}

// setFlags renames a message's file for its new flags, and notes them for
// the recovery copy. The caller holds the lock.
func (b *Box) setFlags(id string, change func([]string) []string) error {
	b.fileIncoming()
	l, ok := b.find(id)
	if !ok {
		return ErrNoMessage
	}
	k := b.loadKeywords()
	_, info := splitName(l.name)
	have := k.flagsOf(info)
	flags := change(slices.Clone(have))
	if slices.Equal(k.flagsOf(k.info(flags)), have) {
		return nil // nothing changes: no rename, nothing for the log
	}
	if _, err := b.rename(l, l.folder, flags, k); err != nil {
		return err
	}
	b.saveKeywords(k)
	m := b.readMeta(id)
	m.Folder, m.Flags = l.folder, k.flagsOf(k.info(flags))
	b.note(Change{Op: "set", ID: id, Folder: m.Folder, Flags: m.Flags})
	return b.writeMetaFile(id, m)
}

// find is where a message's file is.
func (b *Box) find(id string) (loc, bool) {
	if !validName.MatchString(id) {
		return loc{}, false
	}
	l, ok := b.scan()[id]
	return l, ok
}

func (b *Box) meta(id string) (Meta, error) {
	l, ok := b.find(id)
	if !ok {
		return Meta{}, ErrNoMessage
	}
	m := b.readMeta(id)
	_, info := splitName(l.name)
	m.Folder, m.Flags = l.folder, b.loadKeywords().flagsOf(info)
	return m, nil
}

// Move puts a message in another folder, under a new UID there.
func (b *Box) Move(id, folder string) error {
	defer b.lock()()
	folder, ok := b.canonicalFolder(folder)
	if !ok {
		return ErrNoFolder
	}
	b.fileIncoming()
	l, ok := b.find(id)
	if !ok {
		// Not filed yet (no key here): note the folder, to file it there.
		side := filepath.Join(b.Dir, id+".json")
		if !validID.MatchString(id) || fileSize(filepath.Join(b.Dir, id+".sealed")) == 0 {
			return ErrNoMessage
		}
		var m Meta
		if data, err := os.ReadFile(side); err == nil {
			json.Unmarshal(data, &m)
		}
		m.Folder, m.UID = folder, 0
		data, _ := json.Marshal(m)
		return atomicfile.Replace(side, data, 0o600)
	}
	if l.folder == folder {
		return nil
	}
	k := b.loadKeywords()
	_, info := splitName(l.name)
	flags := k.flagsOf(info)
	v := b.validity()
	from, to := b.loadUIDs(l.folder, v, 0), b.loadUIDs(folder, v, 0)
	if _, err := b.rename(l, folder, flags, k); err != nil {
		return err
	}
	delete(from.uids, id)
	from.changed = true
	to.add(id, 0)
	b.saveUIDs(l.folder, from)
	b.saveUIDs(folder, to)
	m := b.readMeta(id)
	m.Folder, m.Flags = folder, flags
	b.note(Change{Op: "set", ID: id, Folder: folder, Flags: flags})
	return b.writeMetaFile(id, m)
}

// Keep puts a message in a folder and stores a copy in the group, sealed
// for the owner. The message is kept even if the group copy fails; that
// error is returned with its ID.
func (b *Box) Keep(ctx context.Context, c client.Client, list []peers.Peer, raw []byte, folder string, flags []string, received time.Time) (string, error) {
	if b.ID == nil {
		return "", errors.New("no sharing key to keep mail with")
	}
	sealed, err := Seal(b.ID.Code(), raw)
	if err != nil {
		return "", err
	}
	id := "kept-" + randomID()
	if folder == Sent {
		id = "sent-" + randomID()
	}
	if received.IsZero() {
		received = time.Now()
	}
	unlock := b.lock()
	folder, ok := b.canonicalFolder(folder)
	if !ok {
		unlock()
		return "", ErrNoFolder
	}
	m := Meta{Received: received.UnixMilli(), Sent: folder == Sent, Folder: folder, Flags: flags}
	k := b.loadKeywords()
	_, err = b.writeMessage(id, folder, flags, raw, received, k)
	if err == nil {
		b.saveKeywords(k)
		u := b.loadUIDs(folder, b.validity(), 0)
		u.add(id, 0)
		err = b.saveUIDs(folder, u)
	}
	if err == nil {
		err = b.writeMetaFile(id, m)
	}
	unlock()
	if err != nil {
		return "", err
	}
	stub, _, _, err := files.PutReader(ctx, c, bytes.NewReader(sealed), "mail-"+id, online(ctx, c, list), files.PutOptions{})
	if err != nil {
		return id, fmt.Errorf("kept here, but not stored in the group: %w", err)
	}
	if err := files.WriteJSON(b.metaPath(id, ".ystub"), stub); err != nil {
		return id, err
	}
	defer b.lock()()
	if ch, ok := b.addChange(id); ok {
		b.note(ch)
	}
	return id, nil
}
