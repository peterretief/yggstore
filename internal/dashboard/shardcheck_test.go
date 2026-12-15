package dashboard

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/files"
	"github.com/peterretief/yggstore/internal/localstore"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/server"
	"github.com/peterretief/yggstore/internal/transport"
)

// A busy node is not a down node, and shards are not asked about on every poll.
func TestBusyNodeStaysUpAndShardsAreCached(t *testing.T) {
	dir := t.TempDir()
	var list []peers.Peer
	var busy [6]atomic.Bool
	var heads atomic.Int64
	for i := range 6 {
		h := server.Handler(localstore.New(t.TempDir()), server.Options{
			Transport: transport.Loopback{}, Allowed: map[string]bool{"127.0.0.1": true}})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if busy[i].Load() {
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			if r.Method == http.MethodHead {
				heads.Add(1)
			}
			h.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		list = append(list, peers.Peer{Name: string(rune('a' + i)), Addr: strings.TrimPrefix(srv.URL, "http://")})
	}
	peersPath := filepath.Join(dir, "peers.json")
	b, _ := json.Marshal(list)
	os.WriteFile(peersPath, b, 0o600)

	data := make([]byte, 200_000)
	rand.Read(data)
	src := filepath.Join(dir, "f.bin")
	os.WriteFile(src, data, 0o600)
	c := client.New()
	m, chal, err := files.Put(context.Background(), c, src, list, files.PutOptions{ChunkSize: 64 << 10, Challenges: 2})
	if err != nil {
		t.Fatal(err)
	}
	files.WriteJSON(src+files.StubExt, m)
	files.WriteJSON(src+files.StubExt+files.ChallengesExt, chal)

	d := New(Config{PeersPath: peersPath, StubDir: dir, Client: c})
	d.poll(context.Background())
	if s := d.state.Files[0].Status; s != "healthy" {
		t.Fatalf("status %s, want healthy", s)
	}
	first := heads.Load()
	if first == 0 {
		t.Fatal("no shard checks on the first poll")
	}
	d.poll(context.Background())
	if n := heads.Load() - first; n != 0 {
		t.Fatalf("second poll asked about %d shards again, want 0", n)
	}

	busy[0].Store(true)
	busy[1].Store(true)
	d.poll(context.Background())
	if s := d.state.Files[0].Status; s != "healthy" {
		t.Fatalf("status %s with two busy nodes, want healthy", s)
	}
	if !d.state.Peers[0].Up || d.state.Peers[0].Error != "busy" {
		t.Fatalf("busy node: up=%v error=%q, want up and busy", d.state.Peers[0].Up, d.state.Peers[0].Error)
	}
	for _, e := range d.events {
		if e.Kind == "down" || e.Kind == "warn" {
			t.Fatalf("unexpected event: %s", e.Msg)
		}
	}
}
