package hub

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/maillog"
	"github.com/peterretief/yggstore/internal/peers"
)

// A person's mailbox on a box goes to its log, and what they do on the box
// (here, filing a message) follows: a standby elsewhere has it too.
func TestSyncMailToLog(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	statePath := filepath.Join(dir, "hub.json")
	st, _ := Update(ctx, statePath, func(s *HubState) error {
		_, err := s.AddPerson("Anna", filepath.Join(dir, "users"))
		return err
	})
	anna := st.People[0]
	key, err := PersonKey(statePath, anna)
	if err != nil {
		t.Fatal(err)
	}
	peersPath := filepath.Join(dir, "peers.json")
	peers.Write(peersPath, []peers.Peer{{Name: "box", Addr: "[200::2]:7400"}})
	ps := NewPeopleSites(PeopleSitesConfig{StatePath: statePath, PeersPath: peersPath, Self: "200::2",
		Dir: filepath.Join(dir, "people"), Logf: t.Logf})

	// A message in her mailbox, as the box files it from the node.
	mailDir := ps.mailDir(anna)
	os.MkdirAll(mailDir, 0o700)
	sealed, _ := mail.Seal(key.Code(), []byte("Subject: hi\r\n\r\nhello\r\n"))
	os.WriteFile(filepath.Join(mailDir, "m1.sealed"), sealed, 0o600)
	os.WriteFile(filepath.Join(mailDir, "m1.json"), []byte(`{"received":1}`), 0o600)
	os.WriteFile(filepath.Join(mailDir, "m1.ystub"), []byte(`{"v":3}`), 0o600)

	store := &maillog.Store{Dir: t.TempDir(), Self: "10.0.0.1", Member: func(string) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if !store.Serve(w, r, host) {
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	nodes := []string{strings.TrimPrefix(srv.URL, "http://")}
	entries := func() []maillog.Entry {
		var out []maillog.Entry
		maillog.Fetch(ctx, http.DefaultClient, nodes[0], maillog.BoxID(key.Code()), 0, func(es []maillog.Entry) error {
			out = append(out, es...)
			return nil
		})
		return out
	}

	ps.syncMailOnce(ctx, nodes, http.DefaultClient)
	first := len(entries())
	if first == 0 {
		t.Fatal("nothing in her log after the first pass")
	}
	box, _ := ps.Mailbox(anna)
	if err := box.CreateFolder("Friends"); err != nil {
		t.Fatal(err)
	}
	if err := box.Move("m1", "Friends"); err != nil {
		t.Fatal(err)
	}
	ps.syncMailOnce(ctx, nodes, http.DefaultClient)
	if n := len(entries()); n != first+1 {
		t.Fatalf("%d entries after filing it, want %d", n, first+1)
	}

	// Removed people's mailboxes are left alone.
	Update(ctx, statePath, func(s *HubState) error { s.People[0].Removed = true; return nil })
	box.Move("m1", mail.Inbox)
	ps.syncMailOnce(ctx, nodes, http.DefaultClient)
	if n := len(entries()); n != first+1 {
		t.Fatalf("%d entries after she was removed, want %d", n, first+1)
	}
}
