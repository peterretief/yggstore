package mail

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peterretief/yggstore/internal/atomicfile"
)

// A mailbox is a Maildir: plain text that any mail program can read.
//
//	DIR/INBOX/new/ID              a message nobody has looked at yet
//	DIR/INBOX/cur/ID:2,S          one with flags (S: \Seen), in the name
//	DIR/INBOX/dovecot-uidlist     the folder's UIDs, for mail programs
//	DIR/Sent/..., DIR/Archives/... one Maildir per folder
//	DIR/dovecot-keywords          letters for flags beyond the standard five
//	DIR/.yggstore/ID.ystub        where the message is stored in the group
//	DIR/.yggstore/ID.json         when it came, and (for recovery) its folder
//	                              and flags
//	DIR/address                   the owner's address
//
// Each message is a normal .eml file. Its folder is the directory it is in
// and its flags are in its name, so moving it or marking it read is a
// rename. The copy in the group is sealed for the owner; the .yggstore
// notes are what the recovery copy carries to rebuild the mailbox from
// the group (Refill).
//
// Mail arriving is first written beside them, still sealed (ID.sealed,
// ID.json, ID.ystub in DIR), by the node that collects it, which has no
// key to open it. A Box with the key files it into the Maildir the next
// time it is read. Mailboxes kept before the Maildir (folders.json and
// those flat files) are filed the same way, keeping their UIDs.

const (
	metaDir      = ".yggstore"
	uidListFile  = "dovecot-uidlist"
	keywordsFile = "dovecot-keywords"
	oldStateFile = "folders.json" // the flat mailbox's folders and UIDs
)

// validName is a message's file name in the Maildir, without its flags:
// our own IDs, and those other Maildir programs make.
var validName = regexp.MustCompile(`^[A-Za-z0-9_.,=-]{1,128}$`)

// standard flags and their letters in a Maildir name.
var flagLetter = map[string]byte{`\Draft`: 'D', `\Flagged`: 'F', `\Answered`: 'R', `\Seen`: 'S', `\Deleted`: 'T'}

// loc is where a message's file is.
type loc struct {
	folder string // INBOX, Sent, ...
	sub    string // cur or new
	name   string // the file name, with its flags
}

func (b *Box) folderDir(folder string) string { return filepath.Join(b.Dir, folder) }

func (b *Box) path(l loc) string { return filepath.Join(b.Dir, l.folder, l.sub, l.name) }

func (b *Box) metaPath(id, ext string) string { return filepath.Join(b.Dir, metaDir, id+ext) }

// splitName is a message file's ID and the flags part of its name.
func splitName(name string) (id, info string) {
	id, info, _ = strings.Cut(name, ":2,")
	if i := strings.Index(id, ":"); i >= 0 { // ":1,..." experimental info: ignore it
		id = id[:i]
	}
	return id, info
}

// keywords are the flags that aren't standard, by letter (a-z), as in
// Dovecot's dovecot-keywords.
type keywords struct {
	names   []string // index 0 is 'a'
	changed bool
}

func (b *Box) loadKeywords() *keywords {
	k := &keywords{}
	f, err := os.Open(filepath.Join(b.Dir, keywordsFile))
	if err != nil {
		return k
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		n, name, ok := strings.Cut(strings.TrimSpace(sc.Text()), " ")
		i, err := strconv.Atoi(n)
		if !ok || err != nil || i < 0 || i >= 26 || name == "" {
			continue
		}
		for len(k.names) <= i {
			k.names = append(k.names, "")
		}
		k.names[i] = name
	}
	return k
}

func (b *Box) saveKeywords(k *keywords) error {
	if !k.changed {
		return nil
	}
	var sb strings.Builder
	for i, n := range k.names {
		if n != "" {
			fmt.Fprintf(&sb, "%d %s\n", i, n)
		}
	}
	return atomicfile.Replace(filepath.Join(b.Dir, keywordsFile), []byte(sb.String()), 0o600)
}

// letter is a keyword's letter, giving it one if it has none. Past 26
// keywords it gives none, and the flag isn't kept.
func (k *keywords) letter(name string) (byte, bool) {
	for i, n := range k.names {
		if strings.EqualFold(n, name) {
			return byte('a' + i), true
		}
	}
	for i, n := range k.names {
		if n == "" {
			k.names[i], k.changed = name, true
			return byte('a' + i), true
		}
	}
	if len(k.names) >= 26 {
		return 0, false
	}
	k.names = append(k.names, name)
	k.changed = true
	return byte('a' + len(k.names) - 1), true
}

// flagsOf reads the flags in a name's info part.
func (k *keywords) flagsOf(info string) []string {
	var out []string
	for _, c := range []byte(info) {
		if c >= 'a' && c <= 'z' {
			if i := int(c - 'a'); i < len(k.names) && k.names[i] != "" {
				out = append(out, k.names[i])
			}
			continue
		}
		for f, l := range flagLetter {
			if l == c {
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return out
}

// info is the flags part of a name: their letters, in order.
func (k *keywords) info(flags []string) string {
	var ls []byte
	for _, f := range flags {
		if l, ok := flagLetter[f]; ok {
			ls = append(ls, l)
		} else if f != `\Recent` && f != "" {
			if l, ok := k.letter(f); ok {
				ls = append(ls, l)
			}
		}
	}
	slices.Sort(ls)
	return string(slices.Compact(ls))
}

// uidList is a folder's dovecot-uidlist: its UIDVALIDITY, its next UID, and
// each message's UID.
type uidList struct {
	validity, next uint32
	uids           map[string]uint32 // by message ID
	changed        bool
}

func (b *Box) loadUIDs(folder string, validity uint32, next uint32) *uidList {
	u := &uidList{uids: map[string]uint32{}}
	f, err := os.Open(filepath.Join(b.folderDir(folder), uidListFile))
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		first := true
		for sc.Scan() {
			line := sc.Text()
			if first {
				first = false
				for _, w := range strings.Fields(line)[1:] {
					n, _ := strconv.ParseUint(w[1:], 10, 32)
					switch w[0] {
					case 'V':
						u.validity = uint32(n)
					case 'N':
						u.next = uint32(n)
					}
				}
				continue
			}
			n, name, ok := strings.Cut(line, " :")
			uid, err := strconv.ParseUint(strings.TrimSpace(n), 10, 32)
			if !ok || err != nil || uid == 0 {
				continue
			}
			id, _ := splitName(name)
			u.uids[id] = uint32(uid)
		}
	}
	if u.validity == 0 {
		u.validity, u.changed = validity, true
	}
	if u.next < max(next, 1) {
		u.next, u.changed = max(next, 1), true
	}
	return u
}

func (b *Box) saveUIDs(folder string, u *uidList) error {
	if !u.changed {
		return nil
	}
	type kv struct {
		id  string
		uid uint32
	}
	var all []kv
	for id, uid := range u.uids {
		all = append(all, kv{id, uid})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].uid < all[j].uid })
	var sb strings.Builder
	fmt.Fprintf(&sb, "3 V%d N%d\n", u.validity, u.next)
	for _, e := range all {
		fmt.Fprintf(&sb, "%d :%s\n", e.uid, e.id)
	}
	for _, sub := range []string{"tmp", "new", "cur"} {
		if err := os.MkdirAll(filepath.Join(b.folderDir(folder), sub), 0o700); err != nil {
			return err
		}
	}
	return atomicfile.Replace(filepath.Join(b.folderDir(folder), uidListFile), []byte(sb.String()), 0o600)
}

// add gives a message the next UID, or uid if it is free and below next
// (as when a flat mailbox is filed and keeps its numbers).
func (u *uidList) add(id string, uid uint32) uint32 {
	if have, ok := u.uids[id]; ok {
		return have
	}
	if uid == 0 || slices.Contains(mapValues(u.uids), uid) {
		uid = u.next
	}
	u.uids[id] = uid
	u.next = max(u.next, uid+1)
	u.changed = true
	return uid
}

func mapValues(m map[string]uint32) []uint32 {
	out := make([]uint32, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// oldState is a flat mailbox's folders.json, read once when it is filed.
type oldState struct {
	Validity uint32            `json:"validity"`
	Next     map[string]uint32 `json:"next"`
	Custom   []string          `json:"custom,omitempty"`
}

func (b *Box) loadOldState() (oldState, bool) {
	var st oldState
	data, err := os.ReadFile(filepath.Join(b.Dir, oldStateFile))
	if err != nil {
		return st, false
	}
	json.Unmarshal(data, &st)
	return st, true
}

// validity is the mailbox's UIDVALIDITY: the Inbox's, else the flat
// mailbox's, else new.
func (b *Box) validity() uint32 {
	if u := b.loadUIDs(Inbox, 0, 0); u.validity != 0 {
		return u.validity
	}
	if st, ok := b.loadOldState(); ok && st.Validity != 0 {
		return st.Validity
	}
	return uint32(time.Now().Unix())
}

// customFolders are the folders made beside the standard ones.
func (b *Box) customFolders() []string {
	ents, _ := os.ReadDir(b.Dir)
	var out []string
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || strings.HasPrefix(n, ".") || slices.Contains(StandardFolders, n) || strings.EqualFold(n, Inbox) {
			continue
		}
		out = append(out, n)
	}
	if st, ok := b.loadOldState(); ok {
		for _, c := range st.Custom {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

// scan finds every message file: where each is, by ID.
func (b *Box) scan() map[string]loc {
	out := map[string]loc{}
	for _, folder := range append(slices.Clone(StandardFolders), b.customFolders()...) {
		for _, sub := range []string{"new", "cur"} {
			ents, _ := os.ReadDir(filepath.Join(b.Dir, folder, sub))
			for _, e := range ents {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				id, _ := splitName(e.Name())
				if !validName.MatchString(id) {
					continue
				}
				if _, dup := out[id]; dup {
					continue // the same message twice: the first found wins
				}
				out[id] = loc{folder, sub, e.Name()}
			}
		}
	}
	return out
}

// readMeta reads what the mailbox notes about a message: from .yggstore,
// else (not yet filed) from beside its sealed copy.
//
// Notes read from .yggstore are kept in memory and read again only when
// their file changes: listing a big mailbox read thousands of them each
// time.
func (b *Box) readMeta(id string) Meta {
	path := b.metaPath(id, ".json")
	fi, err := os.Stat(path)
	if err == nil {
		key := metaKey{fi.ModTime().UnixNano(), fi.Size()}
		b.mu.Lock()
		c, ok := b.metas[id]
		b.mu.Unlock()
		if ok && c.key == key {
			m := c.meta
			m.Flags = slices.Clone(m.Flags)
			return m
		}
		if data, err := os.ReadFile(path); err == nil {
			var m Meta
			json.Unmarshal(data, &m)
			b.mu.Lock()
			if b.metas == nil {
				b.metas = map[string]cachedMeta{}
			}
			b.metas[id] = cachedMeta{key, m}
			b.mu.Unlock()
			m.Flags = slices.Clone(m.Flags)
			return m
		}
	}
	var m Meta
	data, _ := os.ReadFile(filepath.Join(b.Dir, id+".json"))
	json.Unmarshal(data, &m)
	return m
}

// metaKey tells whether a notes file changed since it was read.
type metaKey struct {
	mtime int64
	size  int64
}

type cachedMeta struct {
	key  metaKey
	meta Meta
}

func (b *Box) writeMetaFile(id string, m Meta) error {
	m.UID = 0 // the folder's uidlist holds it
	if err := os.MkdirAll(filepath.Join(b.Dir, metaDir), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(m)
	return atomicfile.Replace(b.metaPath(id, ".json"), data, 0o600)
}

// writeMessage puts a message's text in a folder with its flags: in new/
// if it has none, else cur/. It is written to tmp/ first, so a reader
// never sees half of it.
func (b *Box) writeMessage(id, folder string, flags []string, raw []byte, received time.Time, k *keywords) (loc, error) {
	for _, sub := range []string{"tmp", "new", "cur"} {
		if err := os.MkdirAll(filepath.Join(b.folderDir(folder), sub), 0o700); err != nil {
			return loc{}, err
		}
	}
	l := loc{folder, "new", id}
	if info := k.info(flags); len(flags) > 0 {
		l = loc{folder, "cur", id + ":2," + info}
	}
	tmp := filepath.Join(b.folderDir(folder), "tmp", id)
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return loc{}, err
	}
	if !received.IsZero() {
		os.Chtimes(tmp, received, received)
	}
	if err := os.Rename(tmp, b.path(l)); err != nil {
		os.Remove(tmp)
		return loc{}, err
	}
	return l, nil
}

// rename moves a message's file to folder with flags; same place, no-op.
func (b *Box) rename(from loc, folder string, flags []string, k *keywords) (loc, error) {
	id, _ := splitName(from.name)
	to := loc{folder, "cur", id + ":2," + k.info(flags)}
	if to == from {
		return to, nil
	}
	if err := os.MkdirAll(filepath.Join(b.folderDir(folder), "cur"), 0o700); err != nil {
		return from, err
	}
	for _, sub := range []string{"tmp", "new"} {
		os.MkdirAll(filepath.Join(b.folderDir(folder), sub), 0o700)
	}
	if err := os.Rename(b.path(from), b.path(to)); err != nil {
		return from, err
	}
	return to, nil
}

// fileIncoming files the sealed messages beside the Maildir into it: mail
// the node collected, or a mailbox kept before the Maildir. It needs the
// key; without it they wait. The caller holds the lock.
func (b *Box) fileIncoming() {
	if b.ID == nil {
		return
	}
	ents, err := os.ReadDir(b.Dir)
	if err != nil {
		return
	}
	old, hadOld := b.loadOldState()
	domains := b.loadDomainFolders()
	var have map[string]loc
	k := b.loadKeywords()
	lists := map[string]*uidList{}
	list := func(folder string) *uidList {
		if lists[folder] == nil {
			lists[folder] = b.loadUIDs(folder, b.validity(), old.Next[folder])
		}
		return lists[folder]
	}
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		if id, ok := strings.CutSuffix(name, ".ystub"); ok && validID.MatchString(id) {
			// A stub the node wrote after its message was filed.
			if _, err := os.Stat(filepath.Join(b.Dir, id+".sealed")); errors.Is(err, os.ErrNotExist) {
				if have == nil {
					have = b.scan()
				}
				if _, ok := have[id]; ok {
					os.MkdirAll(filepath.Join(b.Dir, metaDir), 0o700)
					if os.Rename(filepath.Join(b.Dir, name), b.metaPath(id, ".ystub")) == nil {
						if c, ok := b.addChange(id); ok {
							b.note(c)
						}
					}
				}
			}
			continue
		}
		id, ok := strings.CutSuffix(name, ".sealed")
		if !ok || !validID.MatchString(id) || b.notMine(id) {
			continue
		}
		sealedPath := filepath.Join(b.Dir, name)
		if have == nil {
			have = b.scan()
		}
		m := b.readMeta(id)
		folder := folderOf(m)
		if f, ok := b.canonicalFolder(folder); ok {
			folder = f
		} else {
			folder = Inbox // its folder was removed
		}
		if _, ok := have[id]; !ok {
			sealed, err := os.ReadFile(sealedPath)
			if err != nil {
				continue
			}
			raw, err := Open(b.ID, sealed)
			if err != nil {
				b.markNotMine(id)
				continue
			}
			if m.Folder == "" && !m.Sent && !hadOld {
				// New mail: in its domain's folder, if it has one.
				if f := domains.folderFor(raw); f != "" {
					folder = f
				}
			}
			received := time.Time{}
			if m.Received != 0 {
				received = time.UnixMilli(m.Received)
			}
			l, err := b.writeMessage(id, folder, m.Flags, raw, received, k)
			if err != nil {
				continue
			}
			have[id] = l
			uid := uint32(0)
			if hadOld && folderOf(m) == folder {
				uid = m.UID // keep the number a mail program knows it by
			}
			list(folder).add(id, uid)
		}
		m.Folder = folder
		if err := b.writeMetaFile(id, m); err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(b.Dir, id+".ystub")); err == nil {
			if os.Rename(filepath.Join(b.Dir, id+".ystub"), b.metaPath(id, ".ystub")) == nil {
				if c, ok := b.addChange(id); ok {
					b.note(c)
				}
			}
		}
		os.Remove(filepath.Join(b.Dir, id+".json"))
		os.Remove(sealedPath) // last: until it goes, it is filed again
	}
	b.saveKeywords(k)
	for folder, u := range lists {
		b.saveUIDs(folder, u)
	}
	if hadOld {
		// Folders made before, even empty ones, become directories, then
		// the flat mailbox's state goes.
		for _, c := range old.Custom {
			for _, sub := range []string{"tmp", "new", "cur"} {
				os.MkdirAll(filepath.Join(b.folderDir(c), sub), 0o700)
			}
		}
		left := false
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".sealed") {
				if _, err := os.Stat(filepath.Join(b.Dir, e.Name())); err == nil && !b.notMine(strings.TrimSuffix(e.Name(), ".sealed")) {
					left = true
				}
			}
		}
		if !left {
			// Every folder gets the old next UIDs, so none is used twice.
			for _, f := range append(slices.Clone(StandardFolders), old.Custom...) {
				u := list(f)
				b.saveUIDs(f, u)
			}
			os.Remove(filepath.Join(b.Dir, oldStateFile))
		}
	}
}

func (b *Box) notMine(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.foreign[id]
}

func (b *Box) markNotMine(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.foreign == nil {
		b.foreign = map[string]bool{}
	}
	b.foreign[id] = true
}

// canonicalFolder is a folder's name as the mailbox knows it.
func (b *Box) canonicalFolder(name string) (string, bool) {
	if strings.EqualFold(name, Inbox) {
		return Inbox, true
	}
	for _, f := range append(slices.Clone(StandardFolders), b.customFolders()...) {
		if f == name {
			return f, true
		}
	}
	return "", false
}
