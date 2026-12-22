package mailstandby

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/password"
	"github.com/peterretief/yggstore/internal/share"
)

func standby(t *testing.T) (*Standby, string) {
	dir := t.TempDir()
	for _, n := range []string{"own", "anna"} {
		if _, err := share.LoadOrCreate(filepath.Join(dir, n+".key")); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "own.pw"), []byte("abc-def-ghj-kmn\n"), 0o600)
	light := map[string]any{"boxes": map[string]any{"localbox-004": []map[string]any{
		{"name": "Anna", "password": password.Password{Hash: password.Hash("annas-own-password"), Set: 1}},
		{"name": "Ben", "password": password.Password{Hash: password.Hash("a-temporary-one"), Temp: true, Expires: time.Now().Add(time.Hour).Unix()}},
	}}}
	b, _ := json.Marshal(light)
	os.WriteFile(filepath.Join(dir, "light.json"), b, 0o600)
	cfg := `{"relays":["200::9"],"light":"` + filepath.Join(dir, "light.json") + `","mailboxes":[
	 {"name":"own","dir":"` + filepath.Join(dir, "own") + `","key":"` + filepath.Join(dir, "own.key") + `",
	  "logins":["me@example.org"],"from":["me@example.org","me@example.net"],"password_file":"` + filepath.Join(dir, "own.pw") + `"},
	 {"name":"anna","dir":"` + filepath.Join(dir, "anna") + `","key":"` + filepath.Join(dir, "anna.key") + `",
	  "logins":["anna@example.org","anna"],"from":["anna@example.org"],"box":"localbox-004","person":"Anna"},
	 {"name":"ben","dir":"` + filepath.Join(dir, "ben") + `","key":"` + filepath.Join(dir, "anna.key") + `",
	  "logins":["ben"],"from":["ben@example.org"],"box":"localbox-004","person":"Ben"}]}`
	os.WriteFile(filepath.Join(dir, "standby.json"), []byte(cfg), 0o600)
	c, err := Load(filepath.Join(dir, "standby.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := &Standby{Cfg: c, Logf: t.Logf, tries: map[string][]time.Time{}}
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestSignIn(t *testing.T) {
	s, _ := standby(t)
	ctx := context.Background()
	for _, c := range []struct {
		user, pw, box string // box "": refused
	}{
		{"me@example.org", "abc-def-ghj-kmn", "own"},
		{"ME@Example.org", "abc-def-ghj-kmn", "own"},
		{"me@example.org", "annas-own-password", ""},
		{"anna", "annas-own-password", "anna"},
		{"anna@example.org", "annas-own-password", "anna"},
		{"anna@example.org", "abc-def-ghj-kmn", ""},
		{"ben", "a-temporary-one", ""}, // a temporary password is changed on the box first
		{"nobody@example.org", "abc-def-ghj-kmn", ""},
	} {
		b, err := s.signIn(ctx, c.user, c.pw, "198.51.100."+string(rune('1'+len(c.user)%9)))
		switch {
		case c.box == "" && err == nil:
			t.Errorf("%s with %s: let in", c.user, c.pw)
		case c.box != "" && err != nil:
			t.Errorf("%s: %v", c.user, err)
		case c.box != "" && !strings.HasSuffix(b.Box.Dir, string(filepath.Separator)+c.box):
			t.Errorf("%s got mailbox %s", c.user, b.Box.Dir)
		}
	}
}

func TestSignInLocksAfterTen(t *testing.T) {
	s, _ := standby(t)
	ctx := context.Background()
	for range 10 {
		s.signIn(ctx, "me@example.org", "wrong", "203.0.113.5")
	}
	if _, err := s.signIn(ctx, "me@example.org", "abc-def-ghj-kmn", "203.0.113.5"); err == nil {
		t.Fatal("let in right after ten wrong passwords")
	}
	if _, err := s.signIn(ctx, "me@example.org", "abc-def-ghj-kmn", "203.0.113.6"); err != nil {
		t.Fatalf("another address: %v", err)
	}
}

func TestSendsOnlyFromItsAddresses(t *testing.T) {
	msg := func(from string) []byte {
		return []byte("From: " + from + "\r\nTo: x@example.com\r\nSubject: hi\r\n\r\nhi\r\n")
	}
	from := []string{"me@example.org", "me@example.net"}
	if err := fromAllowed(msg("Me <ME@example.net>"), from); err != nil {
		t.Fatal(err)
	}
	if err := fromAllowed(msg("someone@example.com"), from); err == nil {
		t.Fatal("sent as someone else")
	}
}

func TestLoadChecks(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{
		`{"mailboxes":[]}`, // no relay
		`{"relays":["200::9"],"mailboxes":[{"name":"x","dir":"d","key":"k","logins":["a"],"from":["a@b"]}]}`,                                            // no password
		`{"relays":["200::9"],"mailboxes":[{"name":"x","dir":"d","key":"k","logins":["a"],"from":["a@b"],"box":"b","person":"p"}]}`,                     // no light
		`{"relays":["200::9"],"mailboxes":[{"name":"x","dir":"d","key":"k","logins":["a"],"from":["a@b"],"password_file":"f","box":"b","person":"p"}]}`, // both
	} {
		os.WriteFile(filepath.Join(dir, "c.json"), []byte(bad), 0o600)
		if _, err := Load(filepath.Join(dir, "c.json")); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// A copy made from the owner's files carries the owner's UIDVALIDITY; the
// standby gives it its own, once, and keeps it after.
func TestCopyGetsItsOwnNumbers(t *testing.T) {
	dir := t.TempDir()
	inbox := filepath.Join(dir, "INBOX")
	os.MkdirAll(inbox, 0o700)
	os.WriteFile(filepath.Join(inbox, "dovecot-uidlist"), []byte("3 V1700000000 N3\n1 :aaa\n2 :bbb\n"), 0o600)
	box := &mail.Box{Dir: dir}
	if err := ownNumbers(box); err != nil {
		t.Fatal(err)
	}
	v := box.Validity()
	if v == 1700000000 {
		t.Fatal("still the owner's numbering")
	}
	ul, _ := os.ReadFile(filepath.Join(inbox, "dovecot-uidlist"))
	if !strings.Contains(string(ul), "1 :aaa\n2 :bbb\n") {
		t.Fatalf("UIDs lost: %q", ul)
	}
	if err := ownNumbers(box); err != nil || box.Validity() != v {
		t.Fatalf("changed again: %d -> %d %v", v, box.Validity(), err)
	}
}
