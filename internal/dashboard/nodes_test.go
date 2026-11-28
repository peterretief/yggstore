package dashboard

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/localstore"
	"github.com/peterretief/yggstore/internal/manifest"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/server"
	"github.com/peterretief/yggstore/internal/transport"
)

func TestParseNodeEntry(t *testing.T) {
	out := "node ID: 200:aa::1\npeers.json entry: {\"name\": \"laptop\", \"addr\": \"[200:aa::1]:7400\", \"admin\": true}\n"
	p, err := parseNodeEntry(out)
	if err != nil || p.Name != "laptop" || p.Addr != "[200:aa::1]:7400" || p.Admin {
		t.Fatalf("got %+v, %v; want laptop at [200:aa::1]:7400, not admin", p, err)
	}
	for _, bad := range []string{"", "hello", `{"name": "x", "addr": "10.0.0.1:7400"}`, `{"name": "a b", "addr": "[200::1]:7400"}`, `{"name": "x", "addr": "[fd00::1]:7400"}`} {
		if _, err := parseNodeEntry(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

// TestAddNodeReachesEveryNode: a node added on the dashboard is sent to the
// nodes, which then accept the new one.
func TestAddNodeReachesEveryNode(t *testing.T) {
	dir := t.TempDir()
	// The loopback transport sees every caller, this dashboard included, as 127.0.0.1.
	nodeBase := filepath.Join(dir, "node-peers.json")
	admin := peers.Peer{Name: "desktop", Addr: "127.0.0.1:1", Admin: true}
	peers.Write(nodeBase, []peers.Peer{admin})
	live, err := peers.NewLive(nodeBase, filepath.Join(dir, "node-pushed.json"), "200::9")
	if err != nil {
		t.Fatal(err)
	}
	node := httptest.NewServer(server.Handler(localstore.New(t.TempDir()), server.Options{Transport: transport.Loopback{}, Peers: live}))
	defer node.Close()

	mine := filepath.Join(dir, "peers.json")
	peers.Write(mine, []peers.Peer{admin, {Name: "pi", Addr: strings.TrimPrefix(node.URL, "http://")}})
	d := New(Config{PeersPath: mine, StubDir: dir, SelfID: "127.0.0.1", Client: client.New()})
	d.poll(context.Background())
	if want, _ := peers.Load(mine); live.Hash() != peers.Hash(want) {
		t.Fatal("node was not sent the list")
	}

	h := d.Handler()
	req := post("/api/nodes", strings.NewReader(`{"text": "peers.json entry: {\"name\": \"laptop\", \"addr\": \"[200:aa::1]:7400\"}", "host": "home", "slow": true}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("add node: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, post("/api/nodes", strings.NewReader(`{"text": "{\"name\": \"laptop\", \"addr\": \"[200:aa::2]:7400\"}"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate name: %d, want 409", rec.Code)
	}

	d.pushed = map[string]time.Time{} // skip the once-a-minute wait
	d.poll(context.Background())
	if !live.Allowed("200:aa::1") {
		t.Fatal("node does not accept the added node")
	}
	for _, p := range live.List() {
		if p.Name == "laptop" && (!p.Slow || p.Host != "home") {
			t.Fatalf("added node lost its options: %+v", p)
		}
	}
}

// post is a request as the dashboard page sends it.
func post(target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPost, target, body)
	r.Host = "127.0.0.1:7480"
	r.Header.Set("X-Yggstore", "1")
	return r
}

func TestGuardKeepsOtherPagesOut(t *testing.T) {
	d := New(Config{PeersPath: filepath.Join(t.TempDir(), "peers.json"), StubDir: t.TempDir(), Listen: "127.0.0.1:7480"})
	h := d.Handler()
	cases := []struct {
		name   string
		req    *http.Request
		status int
	}{
		{"page from another site, no header", func() *http.Request {
			r := post("/api/delete?stub=x", nil)
			r.Header.Del("X-Yggstore")
			return r
		}(), http.StatusForbidden},
		{"DNS rebinding: another host name", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
			r.Host = "evil.example:7480"
			return r
		}(), http.StatusForbidden},
		{"the dashboard page itself", post("/api/delete?stub=x", nil), http.StatusNotFound}, // unknown stub, but let in
		{"reading state on localhost", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/api/state", nil)
			r.Host = "localhost:7480"
			return r
		}(), http.StatusOK},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, c.req)
		if rec.Code != c.status {
			t.Errorf("%s: %d, want %d", c.name, rec.Code, c.status)
		}
	}
}

// A node that took the list but reports another one runs older software:
// it is marked so, and not sent the list again every minute, until it
// restarts (say, updated).
func TestOldNodeNotPushedForever(t *testing.T) {
	d := New(Config{PeersPath: filepath.Join(t.TempDir(), "peers.json"), StubDir: t.TempDir(), Listen: "127.0.0.1:7480"})
	list := []peers.Peer{{Name: "admin", Addr: "[200::1]:7400", Admin: true}, {Name: "old", Addr: "[200::2]:7400"}}
	states := []PeerState{{Name: "old", Addr: list[1].Addr, Info: &server.Info{PeersHash: "0123456789abcdef", StartedAt: 100}}}
	d.took[list[1].Addr] = peers.Hash(list) + "@100"
	d.syncLists(context.Background(), list, states, true)
	if states[0].List != "old software" {
		t.Fatalf("list state %q, want old software", states[0].List)
	}
	if !d.pushed[list[1].Addr].IsZero() {
		t.Fatal("the list was sent again")
	}
	// Restarted: it is due the list again (here, once the minute since the
	// last push is up).
	d.pushed[list[1].Addr] = time.Now()
	states[0].Info.StartedAt = 200
	d.syncLists(context.Background(), list, states, true)
	if states[0].List != "outdated" {
		t.Fatalf("after a restart: %q, want outdated", states[0].List)
	}
}

func TestInviteYggPeers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "peers.json")
	list := []peers.Peer{
		{Name: "desktop", Addr: "[200::1]:7400", Admin: true, YggPeers: []string{"tls://192.0.2.7:993", "tls://192.0.2.8:443"}},
		{Name: "office", Addr: "[200::2]:7400", YggListen: []string{"wss://ygg.office.example:443"}},
	}
	if err := peers.Write(path, list); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(inviteYggPeers(path, []string{"tls://192.0.2.8:443", "tls://192.0.2.9:1"}), " ")
	want := "wss://ygg.office.example:443 tls://192.0.2.7:993 tls://192.0.2.8:443 tls://192.0.2.9:1"
	if got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
}

// TestMarkLeaving: an admin marks a node leaving and back; the list is
// pushed to the nodes, repair is asked for a pass, and an admin node can't
// be marked.
func TestMarkLeaving(t *testing.T) {
	dir := t.TempDir()
	admin := peers.Peer{Name: "desktop", Addr: "127.0.0.1:1", Admin: true}
	mine := filepath.Join(dir, "peers.json")
	peers.Write(mine, []peers.Peer{admin, {Name: "pi", Addr: "[200::2]:7400"}})
	d := New(Config{PeersPath: mine, StubDir: dir, SelfID: "127.0.0.1", Client: client.New()})
	kicked := 0
	d.SetRepair(func() { kicked++ }, nil, nil)
	d.poll(context.Background())
	h := d.Handler()
	send := func(body string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, post("/api/nodes/leaving", strings.NewReader(body)))
		return rec.Code
	}
	if code := send(`{"name": "pi", "leaving": true}`); code != http.StatusNoContent {
		t.Fatalf("mark leaving: %d", code)
	}
	if list, _ := peers.Load(mine); !list[1].Leaving || kicked != 1 {
		t.Fatalf("after marking: %+v, kicked %d", list, kicked)
	}
	if code := send(`{"name": "desktop", "leaving": true}`); code != http.StatusConflict {
		t.Fatalf("marking the admin: %d", code)
	}
	if code := send(`{"name": "nobody", "leaving": true}`); code != http.StatusNotFound {
		t.Fatalf("marking an unknown node: %d", code)
	}
	if code := send(`{"name": "pi", "leaving": false}`); code != http.StatusNoContent {
		t.Fatalf("keep it on: %d", code)
	}
	if list, _ := peers.Load(mine); list[1].Leaving {
		t.Fatal("still leaving after Keep it on")
	}
}

// TestRemoveNode: an admin removes a down node for good; it leaves the
// list, the list is pushed and repair is asked for a pass, and the admin
// node can't be removed.
func TestRemoveNode(t *testing.T) {
	dir := t.TempDir()
	admin := peers.Peer{Name: "desktop", Addr: "127.0.0.1:1", Admin: true}
	mine := filepath.Join(dir, "peers.json")
	peers.Write(mine, []peers.Peer{admin, {Name: "pi", Addr: "[200::2]:7400"}})
	d := New(Config{PeersPath: mine, StubDir: dir, SelfID: "127.0.0.1", Client: client.New()})
	kicked := 0
	d.SetRepair(func() { kicked++ }, nil, nil)
	d.poll(context.Background())
	h := d.Handler()
	send := func(body string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, post("/api/nodes/remove", strings.NewReader(body)))
		return rec.Code
	}
	if code := send(`{"name": "nobody"}`); code != http.StatusNotFound {
		t.Fatalf("removing an unknown node: %d", code)
	}
	if code := send(`{"name": "desktop"}`); code != http.StatusConflict {
		t.Fatalf("removing the admin: %d", code)
	}
	if code := send(`{"name": "pi"}`); code != http.StatusNoContent {
		t.Fatalf("remove: %d", code)
	}
	list, _ := peers.Load(mine)
	if len(list) != 1 || list[0].Name != "desktop" || kicked != 1 {
		t.Fatalf("after removing: %+v, kicked %d", list, kicked)
	}
}

func TestMarkLeavingCountsMyShards(t *testing.T) {
	states := []PeerState{{Name: "pi", Addr: "[200::2]:7400"}, {Name: "nas", Addr: "[200::3]:7400"}}
	list := []peers.Peer{{Name: "pi", Addr: "[200::2]:7400", Leaving: true}, {Name: "nas", Addr: "[200::3]:7400"}}
	shards := []ShardState{{Peer: "pi"}, {Peer: "nas"}, {Peer: "pi"}}
	files := []FileState{{Chunks: []ChunkState{{Shards: shards}}}, {SharedBy: &manifest.Sender{}, Chunks: []ChunkState{{Shards: shards}}}}
	markLeaving(states, list, files, map[string]int{"[200::2]:7400": 1})
	if !states[0].Leaving || states[0].Mine != 2 || states[0].NoRoom != 1 || states[1].Leaving || states[1].Mine != 0 {
		t.Fatalf("got %+v", states)
	}
}

// TestLeftNodeDropped: a node marked leaving that has been down a day, with
// none of this dashboard's files on it, is taken off the list.
func TestLeftNodeDropped(t *testing.T) {
	dir := t.TempDir()
	admin := peers.Peer{Name: "desktop", Addr: "127.0.0.1:1", Admin: true}
	mine := filepath.Join(dir, "peers.json")
	peers.Write(mine, []peers.Peer{admin, {Name: "pi", Addr: "[200::2]:7400", Leaving: true}, {Name: "pi3", Addr: "[200::3]:7400"}})
	d := New(Config{PeersPath: mine, StubDir: dir, SelfID: "127.0.0.1", Client: client.New()})
	since := time.Now().Add(-2 * time.Hour).Unix()
	d.SetRepair(nil, nil, func() map[string]int64 {
		return map[string]int64{"[200::2]:7400": since, "[200::3]:7400": since - 3*86400}
	})
	d.poll(context.Background())
	if list, _ := peers.Load(mine); len(list) != 3 {
		t.Fatalf("dropped before a day was up: %+v", list)
	}
	since -= 86400
	d.poll(context.Background())
	list, _ := peers.Load(mine)
	if len(list) != 2 || list[0].Name != "desktop" || list[1].Name != "pi3" {
		t.Fatalf("after a day down: %+v (pi3 isn't leaving, so it stays)", list)
	}
}

// TestSetOwner: the admin sets a box's owner, on every node at its address.
func TestSetOwner(t *testing.T) {
	dir := t.TempDir()
	mine := filepath.Join(dir, "peers.json")
	peers.Write(mine, []peers.Peer{{Name: "desktop", Addr: "127.0.0.1:1", Admin: true, Owner: "peter"},
		{Name: "pi", Addr: "[200::2]:7400", Owner: "peter"}, {Name: "pi-usb1", Addr: "[200::2]:7401", Owner: "peter"}, {Name: "nas", Addr: "[200::3]:7400"}})
	d := New(Config{PeersPath: mine, StubDir: dir, SelfID: "127.0.0.1", Client: client.New()})
	d.poll(context.Background())
	h := d.Handler()
	send := func(body string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, post("/api/nodes/owner", strings.NewReader(body)))
		return rec.Code
	}
	if code := send(`{"name": "pi", "owner": " Tim "}`); code != http.StatusNoContent {
		t.Fatalf("set owner: %d", code)
	}
	list, _ := peers.Load(mine)
	if list[1].Owner != "Tim" || list[2].Owner != "Tim" || list[0].Owner != "peter" || list[3].Owner != "" {
		t.Fatalf("after setting: %+v", list)
	}
	if code := send(`{"name": "pi", "owner": ""}`); code != http.StatusBadRequest {
		t.Fatalf("empty owner: %d", code)
	}
	if code := send(`{"name": "nobody", "owner": "x"}`); code != http.StatusNotFound {
		t.Fatalf("unknown node: %d", code)
	}
}
