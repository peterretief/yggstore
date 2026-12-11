package maillog

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type node struct {
	s   *Store
	srv *httptest.Server
}

// nodes makes n web nodes that know each other. Each serves its log as a
// node's API would, naming the caller by its address.
func nodes(t *testing.T, n int, member func(string) bool) []*node {
	var out []*node
	for i := range n {
		nd := &node{s: &Store{Dir: t.TempDir(), Self: "10.0.0." + string(rune('1'+i)), Member: member}}
		nd.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if !nd.s.Serve(w, r, host) {
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(nd.srv.Close)
		out = append(out, nd)
	}
	for _, nd := range out {
		nd.s.Others = func(context.Context) []string {
			var addrs []string
			for _, o := range out {
				addrs = append(addrs, strings.TrimPrefix(o.srv.URL, "http://"))
			}
			return addrs
		}
	}
	return out
}

func all(string) bool { return true }

func TestEntriesReachEveryWebNode(t *testing.T) {
	ns := nodes(t, 2, all)
	ctx := context.Background()
	box := BoxID("ys1abc")
	e, err := ns[0].s.Record(ctx, box, ByWeb, []byte("sealed change"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := ns[1].s.open(box)
	got, _ := b.since(0, 10)
	if len(got) != 1 || got[0].ID != e.ID {
		t.Fatalf("the other web node has %+v", got)
	}
	if data, _ := got[0].Decode(); string(data) != "sealed change" {
		t.Fatalf("data %q", data)
	}
	// It's text: one line per entry.
	line, _ := os.ReadFile(filepath.Join(ns[1].s.Dir, box+".jsonl"))
	if strings.Count(string(line), "\n") != 1 || !strings.Contains(string(line), `"id":"10.0.0.1/1"`) {
		t.Fatalf("file: %s", line)
	}
}

// A web node that was off (or is new) catches up from the others.
func TestAWebNodeCatchesUp(t *testing.T) {
	ns := nodes(t, 2, all)
	ctx := context.Background()
	box := BoxID("ys1abc")
	late := ns[1]
	ns[1].srv.Close() // off while these come in
	for range 3 {
		ns[0].s.Record(ctx, box, ByWeb, []byte("x"))
	}
	if b, _ := late.s.open(box); len(b.entries) != 0 {
		t.Fatal("should have missed them")
	}
	late.srv = httptest.NewServer(late.srv.Config.Handler)
	late.s.Pull(ctx)
	if b, _ := late.s.open(box); len(b.entries) != 3 {
		t.Fatalf("caught up %d of 3", len(b.entries))
	}
	// Pulling again brings nothing twice.
	late.s.Pull(ctx)
	if b, _ := late.s.open(box); len(b.entries) != 3 {
		t.Fatalf("%d after a second pull", len(b.entries))
	}
}

// An owner's device sends a change to any web node; it reaches the rest,
// and Fetch reads a mailbox from any of them.
func TestOwnersChangeAndFetch(t *testing.T) {
	ns := nodes(t, 3, all)
	ctx := context.Background()
	box := BoxID("ys1me")
	addr := func(i int) string { return strings.TrimPrefix(ns[i].srv.URL, "http://") }
	if _, err := Send(ctx, http.DefaultClient, addr(1), box, []byte("moved to Archives")); err != nil {
		t.Fatal(err)
	}
	ns[0].s.Record(ctx, box, ByWeb, []byte("new mail"))
	var seen []Entry
	got, err := Fetch(ctx, http.DefaultClient, addr(2), box, 0, func(es []Entry) error {
		seen = append(seen, es...)
		return nil
	})
	if err != nil || len(seen) != 2 || got == 0 {
		t.Fatalf("fetched %+v got %d: %v", seen, got, err)
	}
	if seen[0].By != ByOwner || seen[1].By != ByWeb {
		t.Fatalf("by: %s, %s", seen[0].By, seen[1].By)
	}
	// Nothing new since.
	more := 0
	Fetch(ctx, http.DefaultClient, addr(2), box, got, func(es []Entry) error { more += len(es); return nil })
	if more != 0 {
		t.Fatalf("%d again", more)
	}
}

func TestOnlyMembersReadOrWrite(t *testing.T) {
	ns := nodes(t, 1, func(string) bool { return false })
	addr := strings.TrimPrefix(ns[0].srv.URL, "http://")
	if _, err := Send(context.Background(), http.DefaultClient, addr, BoxID("ys1x"), []byte("x")); err == nil {
		t.Fatal("a non-member wrote a change")
	}
	if _, err := Fetch(context.Background(), http.DefaultClient, addr, BoxID("ys1x"), 0, func([]Entry) error { return nil }); err == nil {
		t.Fatal("a non-member read a log")
	}
}

func TestEntriesSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	s := &Store{Dir: dir, Self: "10.0.0.1"}
	box := BoxID("ys1abc")
	s.Record(context.Background(), box, ByWeb, []byte("a"))
	s.Record(context.Background(), box, ByWeb, []byte("b"))
	again := &Store{Dir: dir, Self: "10.0.0.1"}
	e, err := again.Record(context.Background(), box, ByWeb, []byte("c"))
	if err != nil || e.Seq != 3 {
		t.Fatalf("after a restart: %+v %v", e, err)
	}
}
