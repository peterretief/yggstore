package hub

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/peterretief/yggstore/internal/peers"
)

func TestBoxLoginOf(t *testing.T) {
	dir := t.TempDir()
	list := []peers.Peer{{Name: "admin", Addr: "[200::1]:9", Admin: true, Domain: "group.example"}, {Name: "box", Addr: "[200::4]:9"}}
	st := HubState{People: []Person{{Name: "Kath", Folder: "p-k"}, {Name: "alex", Folder: "p-a"}}}
	os.MkdirAll(filepath.Join(dir, "p-k", "mail"), 0o700)
	os.WriteFile(filepath.Join(dir, "p-k", "mail", "address"), []byte("kath@ngo.example\n"), 0o600)
	if got := BoxLoginOf(list, "200::4", st, dir, "Kath"); got != "kath@ngo.example" {
		t.Errorf("Kath: %q", got)
	}
	if got := BoxLoginOf(list, "200::4", st, dir, "alex"); got != LoginOf(list, "200::4", "alex") {
		t.Errorf("alex: %q", got)
	}
}
