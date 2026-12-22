package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestImportMaildir(t *testing.T) {
	src := t.TempDir()
	put := func(sub, part, name, mid string, age time.Duration) {
		dir := filepath.Join(src, sub, part)
		os.MkdirAll(dir, 0o700)
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("Message-ID: <"+mid+">\r\nSubject: x\r\n\r\nhello\r\n"), 0o600)
		when := time.Now().Add(-age)
		os.Chtimes(p, when, when)
	}
	put("", "cur", "1.a:2,S", "a@x", 3*time.Hour)
	put("", "new", "2.b", "b@x", 1*time.Hour)
	put("", "cur", "3.c:2,RS", "c@x", 2*time.Hour)
	put("", "cur", "4.d:2,ST", "d@x", time.Hour)  // marked to delete: left out
	put("", "cur", "5.e:2,S", "a@x", time.Minute) // the same message again
	put(".Sent", "cur", "6.f:2,S", "f@x", time.Hour)
	put(".Spam", "cur", "7.g:2,", "g@x", time.Hour)
	put(".Archive", "cur", "8.h:2,FS", "h@x", time.Hour)

	type kept struct {
		folder string
		flags  []string
	}
	var got []kept
	keep := func(_ context.Context, raw []byte, folder string, flags []string, _ time.Time) error {
		got = append(got, kept{folder, flags})
		return nil
	}
	done := filepath.Join(t.TempDir(), "done")
	added, skipped, err := importInto(context.Background(), src, done, 0, keep, t.Logf)
	if err != nil || added != 6 || skipped != 1 {
		t.Fatalf("added %d skipped %d: %v", added, skipped, err)
	}
	want := []kept{{"INBOX", []string{`\Seen`}}, {"INBOX", []string{`\Answered`, `\Seen`}}, {"INBOX", nil},
		{"Archives", []string{`\Flagged`, `\Seen`}}, {"Sent", []string{`\Seen`}}, {"Junk", nil}}
	if !slices.EqualFunc(got, want, func(a, b kept) bool { return a.folder == b.folder && slices.Equal(a.flags, b.flags) }) {
		t.Fatalf("kept %v, want %v", got, want)
	}

	// Run again after a new message arrived: only that one is added, even
	// if the others' flags changed since.
	os.Rename(filepath.Join(src, "new", "2.b"), filepath.Join(src, "cur", "2.b:2,S"))
	put("", "new", "9.i", "i@x", 0)
	got = nil
	added, _, err = importInto(context.Background(), src, done, 0, keep, t.Logf)
	if err != nil || added != 1 || len(got) != 1 {
		t.Fatalf("second run added %d (%v): %v", added, got, err)
	}
}
