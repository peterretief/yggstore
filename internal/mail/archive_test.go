package mail

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/peterretief/yggstore/internal/client"
)

// Old mail goes into a compressed file and out of the mailbox; new mail
// stays; the archived message is noted so the log leaves it alone.
func TestArchive(t *testing.T) {
	box := &Box{Dir: t.TempDir(), ID: identity(t)}
	ctx := context.Background()
	group := groupOf(t, 4)
	old := time.Now().AddDate(0, 0, -200)
	oldID, err := box.Keep(ctx, client.New(), group, []byte(sample), Inbox, nil, old)
	if err != nil {
		t.Fatal(err)
	}
	newID, err := box.Keep(ctx, client.New(), group, []byte(sample), Inbox, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	box.FolderUIDs() // files what came in

	out := t.TempDir()
	n, err := box.Archive(time.Now().AddDate(0, 0, -90), out)
	if err != nil || n != 1 {
		t.Fatalf("Archive: %d, %v; want 1", n, err)
	}
	es, err := box.Folder(Inbox)
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0].ID != newID {
		t.Fatalf("Inbox after archiving: %v; want only %s", es, newID)
	}
	// Refill (which brings back messages with a stub but no copy) leaves
	// archived mail alone.
	if n, err := box.Refill(ctx, client.New()); err != nil || n != 0 {
		t.Fatalf("Refill after archiving: %d, %v; want 0", n, err)
	}
	if es, _ := box.Folder(Inbox); len(es) != 1 {
		t.Fatalf("Inbox after Refill: %d messages; want 1", len(es))
	}
	unlock := box.lock()
	if !box.archived(oldID) || box.archived(newID) {
		t.Fatal("archived list wrong")
	}
	unlock()

	path := filepath.Join(out, Inbox, old.Format("2006-01")+".tar.zst")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	var names []string
	var body string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
		if strings.HasPrefix(h.Name, Inbox+"/") {
			data, _ := io.ReadAll(tr)
			body = string(data)
		}
	}
	if len(names) != 2 || !strings.Contains(body, "Subject:") {
		t.Fatalf("archive holds %v", names)
	}
}

// RefillAtMost fetches no more than it is allowed in one round.
func TestRefillAtMost(t *testing.T) {
	box := &Box{Dir: t.TempDir(), ID: identity(t)}
	ctx := context.Background()
	group := groupOf(t, 4)
	for range 3 {
		if _, err := box.Keep(ctx, client.New(), group, []byte(sample), Sent, nil, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	os.RemoveAll(filepath.Join(box.Dir, Sent)) // the copies go; the stubs stay
	for _, want := range []int{2, 1, 0} {
		if n, err := box.RefillAtMost(ctx, client.New(), 2); err != nil || n != want {
			t.Fatalf("RefillAtMost: %d, %v; want %d", n, err, want)
		}
	}
}
