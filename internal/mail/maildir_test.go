package mail

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/localstore"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/server"
	"github.com/peterretief/yggstore/internal/transport"
)

// stopped are storage nodes in tests that are switched off.
var stopped = map[string]bool{}

func groupOf(t *testing.T, n int) []peers.Peer {
	var list []peers.Peer
	for i := range n {
		var addr string
		h := server.Handler(localstore.New(t.TempDir()), server.Options{
			Transport: transport.Loopback{}, Allowed: map[string]bool{"127.0.0.1": true}})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if stopped[addr] {
				http.Error(w, "switched off", http.StatusServiceUnavailable)
				return
			}
			h.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		addr = strings.TrimPrefix(srv.URL, "http://")
		list = append(list, peers.Peer{Name: string(rune('a' + i)), Addr: addr})
	}
	return list
}

// The mailbox is plain Maildir text: each message an .eml file, its
// folder the directory, its flags in its name.
func TestMailboxIsMaildirText(t *testing.T) {
	me := identity(t)
	box := &Box{Dir: t.TempDir(), ID: me}
	ctx := context.Background()
	id, err := box.Keep(ctx, client.New(), groupOf(t, 4), []byte(sample), Inbox, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(box.Dir, Inbox, "new", id))
	if err != nil || string(data) != sample {
		t.Fatalf("new message as text: %v", err)
	}
	if err := box.SetFlags(id, []string{`\Seen`, `\Flagged`, "junk"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(box.Dir, Inbox, "cur", id+":2,FSa")); err != nil {
		t.Fatalf("flags in the name: %v", err)
	}
	if kw, _ := os.ReadFile(filepath.Join(box.Dir, keywordsFile)); string(kw) != "0 junk\n" {
		t.Fatalf("keywords: %q", kw)
	}
	if err := box.CreateFolder("Projects"); err != nil {
		t.Fatal(err)
	}
	if err := box.Move(id, "Projects"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(box.Dir, "Projects", "cur", id+":2,FSa")); err != nil {
		t.Fatalf("moved: %v", err)
	}
	es, err := box.Folder("Projects")
	if err != nil || len(es) != 1 || es[0].UID != 1 || !slices.Equal(es[0].Flags, []string{`\Flagged`, `\Seen`, "junk"}) {
		t.Fatalf("folder: %+v %v", es, err)
	}
	ul, _ := os.ReadFile(filepath.Join(box.Dir, "Projects", uidListFile))
	if !strings.Contains(string(ul), "1 :"+id+"\n") {
		t.Fatalf("uidlist: %q", ul)
	}
}

// With only what the recovery copy carries (.yggstore and the folder
// lists), the whole mailbox comes back from the group: every message, in
// its folder, with its flags.
func TestMailboxRebuildsFromGroup(t *testing.T) {
	me := identity(t)
	dir := t.TempDir()
	box := &Box{Dir: dir, ID: me}
	ctx := context.Background()
	list := groupOf(t, 4)
	a, _ := box.Keep(ctx, client.New(), list, []byte(sample), Inbox, nil, time.Time{})
	b, _ := box.Keep(ctx, client.New(), list, []byte(strings.Replace(sample, "Café", "Tea", 1)), Sent, []string{`\Seen`}, time.Time{})
	box.CreateFolder("Old")
	box.Move(a, "Old")
	box.SetFlags(a, []string{`\Answered`})
	// The machine is lost: only the recovery copy's files come back.
	for _, f := range []string{Inbox, Sent, "Old"} {
		filepath.Walk(filepath.Join(dir, f), func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() && fi.Name() != uidListFile {
				os.Remove(p)
			}
			return nil
		})
	}
	fresh := &Box{Dir: dir, ID: me}
	uidOf := func(folder, id string) uint32 {
		es, _ := fresh.Folder(folder)
		for _, e := range es {
			if e.ID == id {
				return e.UID
			}
		}
		return 0
	}
	if got, _ := fresh.List(); len(got) != 0 {
		t.Fatalf("before refill: %d", len(got))
	}
	n, err := fresh.Refill(ctx, client.New())
	if err != nil || n != 2 {
		t.Fatalf("refilled %d: %v", n, err)
	}
	ma, err := fresh.Read(a)
	if err != nil || ma.Folder != "Old" || !slices.Equal(ma.Flags, []string{`\Answered`}) || ma.Subject != "Café on Friday" {
		t.Fatalf("a: %+v %v", ma.Summary, err)
	}
	if u := uidOf("Old", a); u != 1 {
		t.Fatalf("a's UID changed: %d", u)
	}
	if u := uidOf(Sent, b); u != 1 {
		t.Fatalf("b's UID changed: %d", u)
	}
	mb, err := fresh.Read(b)
	if err != nil || mb.Folder != Sent || !slices.Equal(mb.Flags, []string{`\Seen`}) {
		t.Fatalf("b: %+v %v", mb.Summary, err)
	}
}

// A mailbox kept before the Maildir (flat .sealed/.json/.ystub files and
// folders.json) is filed into it, keeping folders, flags and UIDs, so a
// mail program doesn't fetch everything again.
func TestFlatMailboxIsFiled(t *testing.T) {
	me := identity(t)
	dir := t.TempDir()
	put := func(id, meta string) {
		sealed, err := Seal(me.Code(), []byte(sample))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, id+".sealed"), sealed, 0o600)
		os.WriteFile(filepath.Join(dir, id+".json"), []byte(meta), 0o600)
		os.WriteFile(filepath.Join(dir, id+".ystub"), []byte(`{}`), 0o600)
	}
	put("m1", `{"received":1000,"uid":7,"flags":["\\Seen","junk"]}`)
	put("m2", `{"received":2000,"uid":3,"folder":"Work"}`)
	put("sent-x", `{"received":3000,"sent":true,"uid":5,"flags":["\\Seen"]}`)
	os.WriteFile(filepath.Join(dir, "folders.json"), []byte(`{"validity":1234,"next":{"INBOX":9,"Work":4,"Sent":6},"custom":["Work","Empty"]}`), 0o600)

	box := &Box{Dir: dir, ID: me}
	if v := box.Validity(); v != 1234 {
		t.Fatalf("validity %d", v)
	}
	in, _ := box.Folder(Inbox)
	if len(in) != 1 || in[0].ID != "m1" || in[0].UID != 7 || !slices.Equal(in[0].Flags, []string{`\Seen`, "junk"}) {
		t.Fatalf("inbox: %+v", in)
	}
	work, _ := box.Folder("Work")
	if len(work) != 1 || work[0].UID != 3 {
		t.Fatalf("work: %+v", work)
	}
	sent, _ := box.Folder(Sent)
	if len(sent) != 1 || sent[0].UID != 5 || !sent[0].Sent {
		t.Fatalf("sent: %+v", sent)
	}
	if !slices.Contains(box.Folders(), "Empty") {
		t.Fatalf("folders: %v", box.Folders())
	}
	if next, _ := box.UIDNext(Inbox); next != 9 {
		t.Fatalf("inbox next %d", next)
	}
	for _, gone := range []string{"folders.json", "m1.sealed", "m1.json", "m1.ystub"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); err == nil {
			t.Fatalf("%s still there", gone)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".yggstore", "m1.ystub")); err != nil {
		t.Fatalf("stub not kept: %v", err)
	}
	// Mail collected later is filed after them.
	sealed, _ := Seal(me.Code(), []byte(sample))
	os.WriteFile(filepath.Join(dir, "m3.json"), []byte(`{"received":4000}`), 0o600)
	os.WriteFile(filepath.Join(dir, "m3.sealed"), sealed, 0o600)
	in, _ = box.Folder(Inbox)
	if len(in) != 2 || in[1].ID != "m3" || in[1].UID != 9 {
		t.Fatalf("new mail: %+v", in)
	}
}

// A standby copy gets its own UIDVALIDITY in every folder, and every
// message keeps its UID.
func TestRenumberKeepsUIDs(t *testing.T) {
	box := &Box{Dir: t.TempDir(), ID: identity(t)}
	ctx := context.Background()
	id, err := box.Keep(ctx, client.New(), groupOf(t, 4), []byte(sample), Inbox, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	box.CreateFolder("Projects")
	other, _ := box.Keep(ctx, client.New(), groupOf(t, 4), []byte(strings.Replace(sample, "Subject:", "Subject: 2", 1)), "Projects", nil, time.Time{})
	before := box.Validity()
	es, _ := box.Folder(Inbox)
	v, err := box.Renumber()
	if err != nil || v == before || box.Validity() != v {
		t.Fatalf("renumber: %d -> %d (now %d) %v", before, v, box.Validity(), err)
	}
	for _, f := range []string{Inbox, "Projects"} {
		ul, _ := os.ReadFile(filepath.Join(box.Dir, f, uidListFile))
		if !strings.HasPrefix(string(ul), fmt.Sprintf("3 V%d ", v)) {
			t.Errorf("%s: %q", f, ul)
		}
	}
	after, _ := box.Folder(Inbox)
	if len(after) != 1 || after[0].UID != es[0].UID || after[0].ID != id {
		t.Errorf("inbox UIDs changed: %+v -> %+v", es, after)
	}
	if p, _ := box.Folder("Projects"); len(p) != 1 || p[0].ID != other || p[0].UID != 1 {
		t.Errorf("projects: %+v", p)
	}
}
