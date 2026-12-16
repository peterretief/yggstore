package hub

import (
	"context"
	"path/filepath"
	"testing"
)

// Without -syncthing the hub runs, and pairing is off: no device ID, no
// folders for devices, no working from a device.
func TestUsersWithoutSyncthing(t *testing.T) {
	u := NewUsers(UsersConfig{StatePath: filepath.Join(t.TempDir(), "hub.json")})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { u.Run(ctx); close(done) }()
	cancel()
	<-done
	s := u.Status()
	if s.Pairing || s.DeviceID != "" || s.Problem != "" {
		t.Fatalf("status without Syncthing: %+v", s)
	}
	if list, err := u.FoldersFor(context.Background(), "ABCDEFG"); err != nil || list != nil {
		t.Fatalf("folders without Syncthing: %v, %v", list, err)
	}
	if _, err := u.WorkHere(context.Background(), WorkRequest{}); err == nil {
		t.Fatal("working from a device without Syncthing should fail")
	}
}
