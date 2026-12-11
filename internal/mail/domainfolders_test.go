package mail

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/client"
)

func to(addr string) []byte {
	return []byte("Delivered-To: " + addr + "\r\n" + strings.TrimLeft(sample, "\r\n"))
}

func TestMailSortedByDomain(t *testing.T) {
	me := identity(t)
	ctx := context.Background()
	group := groupOf(t, 4)
	box := &Box{Dir: t.TempDir(), ID: me}
	// Already in the Inbox before the domain gets a folder.
	old, err := box.Keep(ctx, client.New(), group, to("me@example.net"), Inbox, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err := box.SetDomainFolders([]string{"example.net", "Example.com"}); err != nil {
		t.Fatal(err)
	}
	if n, err := box.SortInbox(); err != nil || n != 1 {
		t.Fatalf("sorted %d: %v", n, err)
	}
	if m, _ := box.Read(old); m.Folder != "example.net" {
		t.Fatalf("old example.net mail in %q", m.Folder)
	}
	if n, _ := box.SortInbox(); n != 0 {
		t.Fatal("sorted twice")
	}

	// New mail, as the node drops it in the mailbox.
	n := 0
	deliver := func(addr string) string {
		n++
		id := strings.Repeat("ab", 15) + fmt.Sprintf("%02d", n)
		sealed, _ := Seal(me.Code(), to(addr))
		os.WriteFile(filepath.Join(box.Dir, id+".sealed"), sealed, 0o600)
		os.WriteFile(filepath.Join(box.Dir, id+".json"), []byte(`{"received":1791000000000}`), 0o600)
		return id
	}
	nix, home := deliver("info@example.com"), deliver("me@withcare.co.za")
	if _, err := box.List(); err != nil {
		t.Fatal(err)
	}
	if m, _ := box.Read(nix); m.Folder != "example.com" {
		t.Fatalf("example.com mail in %q", m.Folder)
	}
	if m, _ := box.Read(home); m.Folder != Inbox {
		t.Fatalf("withcare mail in %q", m.Folder)
	}
	if !strings.Contains(strings.Join(box.Folders(), ","), "example.com") {
		t.Fatalf("folders: %v", box.Folders())
	}
}
