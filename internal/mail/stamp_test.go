package mail

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/client"
)

// The stamp changes with every change a mail program must hear of, and
// FolderUIDs gives what Folder gives, folder by folder.
func TestStampAndFolderUIDs(t *testing.T) {
	box := &Box{Dir: t.TempDir(), ID: identity(t)}
	ctx := context.Background()
	group := groupOf(t, 4)
	keep := func() string {
		id, err := box.Keep(ctx, client.New(), group, []byte(sample), Inbox, nil, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a := keep()
	keep()
	box.FolderUIDs() // files what came in

	check := func(what string, change func()) {
		t.Helper()
		before := box.Stamp()
		if box.Stamp() != before {
			t.Fatalf("%s: stamp changes with nothing done", what)
		}
		time.Sleep(10 * time.Millisecond)
		change()
		if box.Stamp() == before {
			t.Fatalf("%s: stamp did not change", what)
		}
		got, err := box.FolderUIDs()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range box.Folders() {
			es, err := box.Folder(f)
			if err != nil {
				t.Fatal(err)
			}
			var want []uint32
			for _, e := range es {
				want = append(want, e.UID)
			}
			if !slices.Equal(got[f], want) && len(got[f])+len(want) > 0 {
				t.Fatalf("%s: folder %s: FolderUIDs %v, Folder %v", what, f, got[f], want)
			}
		}
	}
	check("new message", func() { keep() })
	check("flags", func() {
		if err := box.SetFlags(a, []string{`\Seen`}); err != nil {
			t.Fatal(err)
		}
	})
	check("move", func() {
		if err := box.Move(a, Archive); err != nil {
			t.Fatal(err)
		}
	})
	check("new folder", func() {
		if err := box.CreateFolder("Later"); err != nil {
			t.Fatal(err)
		}
	})
}
