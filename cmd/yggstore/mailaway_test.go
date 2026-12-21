package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMailAwayCheck(t *testing.T) {
	pwPath := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pwPath, []byte("right-one-123\n"), 0o600)
	m := &mailAway{pwPath: pwPath, tries: map[string][]time.Time{}}
	if err := m.check("right-one-123", "198.51.100.7"); err != nil {
		t.Fatalf("right password refused: %v", err)
	}
	for i := 0; i < 10; i++ {
		if err := m.check("wrong", "198.51.100.7"); err == nil {
			t.Fatal("wrong password let in")
		}
	}
	if err := m.check("right-one-123", "198.51.100.7"); err == nil {
		t.Fatal("ten wrong passwords in a row, then let in at once")
	}
	if err := m.check("right-one-123", "203.0.113.9"); err != nil {
		t.Fatalf("another address shut out too: %v", err)
	}
}

func TestNewAwayPassword(t *testing.T) {
	pw := newAwayPassword()
	if len(pw) != 15 || strings.Count(pw, "-") != 3 || strings.ContainsAny(pw, "01ilo") {
		t.Fatalf("new password %q", pw)
	}
	path := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(path, []byte("short\n"), 0o600)
	if _, err := readAwayPassword(path); err == nil {
		t.Fatal("a 5-letter password accepted")
	}
}
