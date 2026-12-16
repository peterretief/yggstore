package mail

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Stamp changes whenever a message is added, removed, moved or has its
// flags changed, and whenever a folder is made or removed: it is the
// modification times of the mailbox's directories (a Maildir changes a
// directory for each of those). It reads no messages, so watching a big
// mailbox by its stamp is cheap.
func (b *Box) Stamp() string {
	var sb strings.Builder
	stamp := func(path string) {
		if fi, err := os.Stat(path); err == nil {
			fmt.Fprintf(&sb, "%s %d\n", path, fi.ModTime().UnixNano())
		}
	}
	stamp(b.Dir)
	stamp(filepath.Join(b.Dir, ".yggstore"))
	ents, _ := os.ReadDir(b.Dir)
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(b.Dir, e.Name())
		stamp(dir)
		stamp(filepath.Join(dir, "new"))
		stamp(filepath.Join(dir, "cur"))
	}
	return sb.String()
}

// FolderUIDs lists every folder's UIDs in order, reading the mailbox once
// (Folder reads it all for each folder).
func (b *Box) FolderUIDs() (map[string][]uint32, error) {
	defer b.lock()()
	all, err := b.entries()
	if err != nil {
		return nil, err
	}
	out := map[string][]uint32{}
	for _, f := range append(slices.Clone(StandardFolders), b.customFolders()...) {
		out[f] = []uint32{}
	}
	for _, e := range all {
		f := folderOf(e.Meta)
		out[f] = append(out[f], e.UID)
	}
	for f := range out {
		slices.Sort(out[f])
	}
	return out, nil
}
