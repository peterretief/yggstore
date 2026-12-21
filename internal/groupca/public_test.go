package groupca

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/peterretief/yggstore/internal/peers"
)

func TestPublicNames(t *testing.T) {
	p := &Public{Dir: t.TempDir()}
	if err := p.Give("Mail.NGO.example.", "localbox-004"); err != nil {
		t.Fatal(err)
	}
	p.Give("mail.other.example", "localbox-006")
	if err := p.Give("example", "localbox-004"); err == nil {
		t.Fatal("gave a bare domain")
	}
	if got := p.For("localbox-004"); len(got) != 1 || got[0] != "mail.ngo.example" {
		t.Fatalf("for 004: %v", got)
	}
	// A box can't ask for a name given to another, or not given at all.
	for _, names := range [][]string{{"mail.other.example"}, {"mail.ngo.example", "www.ngo.example"}} {
		if _, err := p.Issue(context.Background(), "localbox-004", csrFor(t, names...)); err == nil || !strings.Contains(err.Error(), "isn't given") {
			t.Fatalf("%v: %v", names, err)
		}
	}
	p.Give("mail.ngo.example", "")
	if len(p.For("localbox-004")) != 0 {
		t.Fatal("not taken back")
	}
}

func TestServicePublicNames(t *testing.T) {
	p := &Public{Dir: t.TempDir()}
	p.Give("mail.ngo.example", "localbox-004")
	list := []peers.Peer{{Name: "localbox-004", Addr: "[200::4]:9"}, {Name: "gw", Addr: "[200::9]:9", Gateway: true}}
	s := &Service{CA: &CA{Dir: t.TempDir()}, Public: p, Peers: func() []peers.Peer { return list }}
	for caller, want := range map[string]string{"200::4": `["mail.ngo.example"]`, "200::9": "403", "200::7": "403"} {
		w := httptest.NewRecorder()
		s.Serve(w, httptest.NewRequest("GET", PublicPath, nil), caller)
		got := strings.TrimSpace(w.Body.String())
		if w.Code != 200 {
			got = strings.TrimSpace(strings.Fields(w.Result().Status)[0])
		}
		var names []string
		if w.Code == 200 && json.Unmarshal([]byte(got), &names) != nil {
			t.Fatalf("%s: %q", caller, got)
		}
		if got != want {
			t.Errorf("%s: got %s, want %s", caller, got, want)
		}
	}
}

func TestPublicAlso(t *testing.T) {
	p := &Public{Dir: t.TempDir()}
	if err := p.Also("mail.ngo.example", "localbox-006"); err == nil {
		t.Fatal("a standby for a name given to nobody")
	}
	p.Give("mail.ngo.example", "localbox-004")
	if err := p.Also("mail.ngo.example", "localbox-006"); err != nil {
		t.Fatal(err)
	}
	p.Also("mail.ngo.example", "LOCALBOX-006") // twice is once
	for _, box := range []string{"localbox-004", "localbox-006"} {
		if got := p.For(box); len(got) != 1 || got[0] != "mail.ngo.example" {
			t.Fatalf("for %s: %v", box, got)
		}
	}
	if m, _ := p.Names(); m["mail.ngo.example"] != "localbox-004,localbox-006" {
		t.Fatalf("names: %v", m)
	}
	if got := p.For("localbox-00"); len(got) != 0 {
		t.Fatalf("a box named like another: %v", got)
	}
}
