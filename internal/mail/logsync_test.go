package mail

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/files"
	"github.com/peterretief/yggstore/internal/maillog"
	"github.com/peterretief/yggstore/internal/manifest"
	"github.com/peterretief/yggstore/internal/peers"
)

// webNodes makes n web nodes keeping mailbox logs, and gives their
// addresses and stores.
func webNodes(t *testing.T, n int) ([]string, []*maillog.Store) {
	var addrs []string
	var stores []*maillog.Store
	for i := range n {
		s := &maillog.Store{Dir: t.TempDir(), Self: "10.0.0." + string(rune('1'+i)), Member: func(string) bool { return true }}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if !s.Serve(w, r, host) {
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		addrs = append(addrs, strings.TrimPrefix(srv.URL, "http://"))
		stores = append(stores, s)
	}
	for _, s := range stores {
		s.Others = func(context.Context) []string { return addrs }
	}
	return addrs, stores
}

func syncer(box *Box, addrs []string) *Sync {
	return &Sync{Box: box, HTTP: http.DefaultClient, Client: client.New(),
		WebNodes: func(context.Context) []string { return addrs }}
}

func TestTwoDevicesKeepInStep(t *testing.T) {
	me := identity(t)
	ctx := context.Background()
	group := groupOf(t, 4)
	addrs, _ := webNodes(t, 2)
	desk := &Box{Dir: t.TempDir(), ID: me, Journal: true}
	laptop := &Box{Dir: t.TempDir(), ID: me, Journal: true}
	ds, ls := syncer(desk, addrs), syncer(laptop, addrs[1:]) // each talks to a different web node

	id, err := desk.Keep(ctx, client.New(), group, []byte(sample), Inbox, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ds.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := ls.Once(ctx); err != nil || n == 0 {
		t.Fatalf("laptop applied %d: %v", n, err)
	}
	m, err := laptop.Read(id)
	if err != nil || m.Subject != "Café on Friday" || m.Folder != Inbox {
		t.Fatalf("laptop has %+v %v", m.Summary, err)
	}

	// Filed and flagged on the desk: the laptop follows.
	desk.CreateFolder("Friends")
	desk.Move(id, "Friends")
	desk.SetFlags(id, []string{`\Seen`, `\Flagged`})
	ds.Once(ctx)
	ls.Once(ctx)
	if m, _ := laptop.Read(id); m.Folder != "Friends" || !slices.Equal(m.Flags, []string{`\Flagged`, `\Seen`}) {
		t.Fatalf("laptop: %s %v", m.Folder, m.Flags)
	}

	// Deleted on the laptop: gone from the desk too.
	if err := laptop.Delete(ctx, client.New(), id); err != nil {
		t.Fatal(err)
	}
	ls.Once(ctx)
	ds.Once(ctx)
	if _, err := desk.Read(id); err == nil {
		t.Fatal("still on the desk")
	}
}

// Mail a web node takes is in the log at once: a device rebuilds it from
// there with the owner's machine off.
func TestWebNodeAddsMail(t *testing.T) {
	me := identity(t)
	ctx := context.Background()
	group := groupOf(t, 4)
	addrs, stores := webNodes(t, 2)
	sealed, _ := Seal(me.Code(), []byte(sample))
	m, _, _, err := files.PutReader(ctx, client.New(), bytes.NewReader(sealed), "mail", group, files.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stub, _ := manifest.Marshal(m)
	change, _ := SealChange(me.Code(), Change{Op: "add", ID: m.FileID, Stub: stub, Received: 1791000000000})
	if _, err := stores[0].Record(ctx, maillog.BoxID(me.Code()), maillog.ByWeb, change); err != nil {
		t.Fatal(err)
	}
	phone := &Box{Dir: t.TempDir(), ID: me, Journal: true}
	if _, err := syncer(phone, addrs[1:]).Once(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := phone.Read(m.FileID)
	if err != nil || got.Subject != "Café on Friday" || got.Folder != Inbox {
		t.Fatalf("phone: %+v %v", got.Summary, err)
	}
	if _, err := os.Stat(filepath.Join(phone.Dir, ".yggstore", m.FileID+".ystub")); err != nil {
		t.Fatal("no stub kept")
	}
}

// Only the owner can move, flag or delete: a change another key made, or a
// web node's anything but "add", is passed over.
func TestOnlyTheOwnerChangesMail(t *testing.T) {
	me, other := identity(t), identity(t)
	ctx := context.Background()
	group := groupOf(t, 4)
	addrs, stores := webNodes(t, 1)
	desk := &Box{Dir: t.TempDir(), ID: me, Journal: true}
	id, _ := desk.Keep(ctx, client.New(), group, []byte(sample), Inbox, nil, time.Time{})
	ds := syncer(desk, addrs)
	ds.Once(ctx)
	box := maillog.BoxID(me.Code())

	// Someone else's MAC, sealed for me.
	forger := &Box{Dir: t.TempDir(), ID: other}
	c := Change{Op: "del", ID: id}
	c.MAC, _ = forger.mac(c)
	data, _ := SealChange(me.Code(), c)
	// SealChange drops the MAC; put it back as a forger would.
	raw := []byte(`{"op":"del","id":"` + id + `","mac":"` + c.MAC + `"}`)
	data, _ = Seal(me.Code(), raw)
	stores[0].Record(ctx, box, maillog.ByOwner, data)
	// A web node trying to delete.
	webDel, _ := SealChange(me.Code(), Change{Op: "del", ID: id})
	stores[0].Record(ctx, box, maillog.ByWeb, webDel)

	ds.Once(ctx)
	if _, err := desk.Read(id); err != nil {
		t.Fatalf("a forged change deleted it: %v", err)
	}
}

// Setting the flags a message already has changes nothing, and adds
// nothing to the log.
func TestSameFlagsNoteNothing(t *testing.T) {
	me := identity(t)
	box := &Box{Dir: t.TempDir(), ID: me, Journal: true}
	id, _ := box.Keep(context.Background(), client.New(), groupOf(t, 4), []byte(sample), Inbox, nil, time.Time{})
	box.SetFlags(id, []string{"junk"})
	n := len(box.pending())
	box.SetFlags(id, []string{"junk"})
	box.SetFlags(id, []string{"junk"})
	if len(box.pending()) != n {
		t.Fatalf("%d changes noted, want %d", len(box.pending()), n)
	}
}

// A message the group can't give now doesn't hold up the rest; it is
// tried again later.
func TestUnfetchableMessageWaits(t *testing.T) {
	me := identity(t)
	ctx := context.Background()
	addrs, stores := webNodes(t, 1)
	box := maillog.BoxID(me.Code())
	put := func(group []peers.Peer) {
		sealed, _ := Seal(me.Code(), []byte(sample))
		m, _, _, err := files.PutReader(ctx, client.New(), bytes.NewReader(sealed), "mail", group, files.PutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		stub, _ := manifest.Marshal(m)
		change, _ := SealChange(me.Code(), Change{Op: "add", ID: m.FileID, Stub: stub})
		stores[0].Record(ctx, box, maillog.ByWeb, change)
	}
	gone := groupOf(t, 4)
	put(gone)
	put(groupOf(t, 4))
	for _, p := range gone { // those machines switch off
		stopped[p.Addr] = true
	}
	phone := &Box{Dir: t.TempDir(), ID: me}
	s := syncer(phone, addrs)
	if _, err := s.Once(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := phone.List()
	if len(list) != 1 {
		t.Fatalf("%d messages, want the one that could be fetched", len(list))
	}
	if st := phone.loadLogState(); len(st.Missing) != 1 {
		t.Fatalf("missing: %v", st.Missing)
	}
}

// Mail a web node takes and a device fetches from the log goes in its
// domain's folder too, as mail the node collects does.
func TestLogMailSortedByDomain(t *testing.T) {
	me := identity(t)
	ctx := context.Background()
	group := groupOf(t, 4)
	addrs, stores := webNodes(t, 1)
	sealed, _ := Seal(me.Code(), []byte("Delivered-To: me@example.net\r\n"+sample))
	m, _, _, err := files.PutReader(ctx, client.New(), bytes.NewReader(sealed), "mail", group, files.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stub, _ := manifest.Marshal(m)
	change, _ := SealChange(me.Code(), Change{Op: "add", ID: m.FileID, Stub: stub})
	stores[0].Record(ctx, maillog.BoxID(me.Code()), maillog.ByWeb, change)
	box := &Box{Dir: t.TempDir(), ID: me}
	box.SetDomainFolders([]string{"example.net"})
	if _, err := syncer(box, addrs).Once(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := box.Read(m.FileID); err != nil || got.Folder != "example.net" {
		t.Fatalf("in %q (%v)", got.Folder, err)
	}
}

// Many messages added at once (an import) come to another device a few a
// round, in order, and a copy that only sends applies nothing.
func TestBigAddComesInRounds(t *testing.T) {
	me := identity(t)
	ctx := context.Background()
	group := groupOf(t, 4)
	addrs, _ := webNodes(t, 1)
	importer := &Box{Dir: t.TempDir(), ID: me, Journal: true}
	home := &Box{Dir: t.TempDir(), ID: me, Journal: true}
	is, hs := syncer(importer, addrs), syncer(home, addrs)
	is.SendOnly = true
	hs.MaxFetch = 3

	if _, err := is.Once(ctx); err != nil { // an empty copy: nothing to publish
		t.Fatal(err)
	}
	var ids []string
	for range 7 {
		id, err := importer.Keep(ctx, client.New(), group, []byte(sample), Archive, []string{`\Seen`}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := is.Once(ctx); err != nil {
		t.Fatal(err)
	}
	for round, want := range []int{3, 6, 7, 7} {
		hs.Once(ctx)
		es, _ := home.Folder(Archive)
		if len(es) != want {
			t.Fatalf("round %d: home has %d, want %d", round, len(es), want)
		}
	}
	for _, id := range ids {
		if m, err := home.Read(id); err != nil || !slices.Contains(m.Flags, `\Seen`) {
			t.Fatalf("%s: %+v %v", id, m.Summary, err)
		}
	}

	// Home deletes one; the send-only copy doesn't follow.
	if err := home.Delete(ctx, client.New(), ids[0]); err != nil {
		t.Fatal(err)
	}
	hs.Once(ctx)
	is.Once(ctx)
	if _, err := importer.Read(ids[0]); err != nil {
		t.Fatal("the send-only copy applied a change")
	}
}
