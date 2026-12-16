package mail

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/peterretief/yggstore/internal/atomicfile"
)

// Archiving old mail: a big mailbox kept a machine busy, because every
// listing looked at every message. Archive packs messages received before
// a time into compressed files outside the mailbox, one per folder and
// month (FOLDER/YYYY-MM.tar.zst, with the message file and its notes), and
// takes them out of the mailbox. Nothing reads the archive afterwards.
//
// It is this device's own tidying, not a change to the mailbox: nothing
// goes to the log, so the web nodes and other devices keep their copies,
// and the archived IDs are noted (archivedFile) so the log never fetches
// them here again.

// archivedFile, in .yggstore, lists the IDs of archived messages.
const archivedFile = "archived.json"

func (b *Box) loadArchived() map[string]bool {
	var ids []string
	data, _ := os.ReadFile(filepath.Join(b.Dir, metaDir, archivedFile))
	json.Unmarshal(data, &ids)
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func (b *Box) saveArchived(set map[string]bool) error {
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	data, _ := json.Marshal(ids)
	return atomicfile.Replace(filepath.Join(b.Dir, metaDir, archivedFile), data, 0o600)
}

// archived says whether a message was archived on this device. The caller
// holds the lock.
func (b *Box) archived(id string) bool { return b.loadArchived()[id] }

// Archive moves the messages received before `before` into compressed
// files under out, and says how many it moved. A message leaves the
// mailbox only after its archive file is written and synced.
func (b *Box) Archive(before time.Time, out string) (int, error) {
	defer b.lock()()
	type item struct {
		id string
		l  loc
	}
	groups := map[string][]item{} // "FOLDER/YYYY-MM"
	for id, l := range b.scan() {
		m := b.readMeta(id)
		received := m.Received
		if received == 0 {
			if fi, err := os.Stat(b.path(l)); err == nil {
				received = fi.ModTime().UnixMilli()
			}
		}
		if received == 0 || !time.UnixMilli(received).Before(before) {
			continue
		}
		key := l.folder + "/" + time.UnixMilli(received).Format("2006-01")
		groups[key] = append(groups[key], item{id, l})
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	set := b.loadArchived()
	moved := 0
	for _, key := range keys {
		items := groups[key]
		dir := filepath.Join(out, filepath.Dir(key))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return moved, err
		}
		path := freeName(filepath.Join(out, key), ".tar.zst")
		err := atomicfile.WriteNewFrom(path, 0o600, func(w io.Writer) error {
			zw, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
			if err != nil {
				return err
			}
			tw := tar.NewWriter(zw)
			for _, it := range items {
				if err := addFile(tw, b.path(it.l), filepath.Join(it.l.folder, it.l.sub, it.l.name)); err != nil {
					return err
				}
				if err := addFile(tw, b.metaPath(it.id, ".json"), filepath.Join(metaDir, it.id+".json")); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			if err := tw.Close(); err != nil {
				return err
			}
			return zw.Close()
		})
		if err != nil {
			return moved, fmt.Errorf("%s: %w", path, err)
		}
		for _, it := range items {
			set[it.id] = true
		}
		// Noted before the files go, so the log can't fetch them back
		// in between.
		if err := b.saveArchived(set); err != nil {
			return moved, err
		}
		for _, it := range items {
			os.Remove(b.path(it.l))
			os.Remove(b.metaPath(it.id, ".json")) // its UID is then forgotten; the .ystub stays
			b.mu.Lock()
			delete(b.metas, it.id)
			b.mu.Unlock()
			moved++
		}
	}
	return moved, nil
}

// freeName is base+ext, or base-2+ext and so on if that is taken.
func freeName(base, ext string) string {
	p := base + ext
	for n := 2; ; n++ {
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			return p
		}
		p = fmt.Sprintf("%s-%d%s", base, n, ext)
	}
}

func addFile(tw *tar.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	h, err := tar.FileInfoHeader(fi, "")
	if err != nil {
		return err
	}
	h.Name = filepath.ToSlash(name)
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}
