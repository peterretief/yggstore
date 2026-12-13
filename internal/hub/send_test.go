package hub

import (
	"strings"
	"testing"
	"time"

	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/peers"
)

func TestSendLimits(t *testing.T) {
	now := time.Now()
	s := HubState{People: []Person{{Name: "tommy", Trial: &Trial{Email: "t@example.net"}}, {Name: "kath"}}}
	if err := s.reserve("tommy", TrialSendPerMessage+1, now); err == nil {
		t.Fatal("a trial message to too many people")
	}
	for range TrialSendPerDay / TrialSendPerMessage {
		if err := s.reserve("tommy", TrialSendPerMessage, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.reserve("tommy", 1, now); err == nil || !strings.Contains(err.Error(), "the most you may") {
		t.Fatalf("over the day's limit: %v", err)
	}
	if err := s.reserve("tommy", 1, now.Add(25*time.Hour)); err != nil {
		t.Fatalf("a day later: %v", err)
	}
	// Someone the box's owner added has more room.
	if err := s.reserve("kath", SendPerMessage, now); err != nil {
		t.Fatal(err)
	}
	s.People[0].Trial.Leaving = now.Unix()
	if err := s.reserve("tommy", 1, now.Add(25*time.Hour)); err == nil {
		t.Fatal("sent after leaving")
	}
}

func TestSendRecipientsAndHeaders(t *testing.T) {
	if _, err := recipients("anna@example.net, not an address"); err == nil {
		t.Fatal("took a bad address")
	}
	got, err := recipients("Anna <Anna@Example.net>, bob@example.net")
	if err != nil || strings.Join(got, ",") != "anna@example.net,bob@example.net" {
		t.Fatalf("%v %v", got, err)
	}
	// A subject can't add headers of its own.
	raw, rcpts, err := mail.Draft{From: "tommy@example.org", To: "anna@example.net", Subject: "hi\r\nBcc: victim@example.net", Text: "x"}.Compose()
	if err != nil {
		t.Fatal(err)
	}
	if len(rcpts) != 1 || strings.Contains(string(raw), "\r\nBcc:") {
		t.Fatalf("a header slipped in: %v\n%s", rcpts, raw)
	}
}

func TestTrialWaitsADayToSend(t *testing.T) {
	now := time.Now()
	s := HubState{People: []Person{{Name: "new", Added: now.Add(-time.Hour).Unix(), Trial: &Trial{}}, {Name: "kath", Added: now.Unix()}}}
	if err := s.reserve("new", 1, now); err == nil || !strings.Contains(err.Error(), "after their first day") {
		t.Fatalf("a new trial account sent: %v", err)
	}
	if err := s.reserve("new", 1, now.Add(24*time.Hour)); err != nil {
		t.Fatalf("a day later: %v", err)
	}
	if err := s.reserve("kath", 1, now); err != nil {
		t.Fatalf("someone the owner added waits too: %v", err)
	}
}

func TestChooseFrom(t *testing.T) {
	own := []string{"acme.com"}
	for _, c := range []struct {
		want, group, got string
		ok               bool
	}{
		{"", "tommy@example.org", "tommy@example.org", true},
		{"tommy@example.org", "tommy@example.org", "tommy@example.org", true},
		{"Info@Acme.com", "tommy@example.org", "info@acme.com", true},
		{"first.last@acme.com", "", "first.last@acme.com", true},
		{"", "", "", false},
		{"kath@example.org", "tommy@example.org", "", false},
		{"boss@other.com", "tommy@example.org", "", false},
		{"a b@acme.com", "tommy@example.org", "", false},
		{"x@acme.com\r\nBcc: y@z.com", "tommy@example.org", "", false},
	} {
		got, err := chooseFrom(c.want, c.group, own, "")
		if (err == nil) != c.ok || got != c.got {
			t.Errorf("%q: %q %v", c.want, got, err)
		}
	}
}

// Someone whose outside mail comes to their mailbox sends from that address,
// and a reply from it is allowed.
func TestChooseRoutedFrom(t *testing.T) {
	if got, err := chooseFrom("", "", nil, "Tim@Example.net"); err != nil || got != "tim@example.net" {
		t.Fatalf("no From: %q %v", got, err)
	}
	if got, err := chooseFrom("tim@example.net", "tim@withcare.co.za", nil, "tim@example.net"); err != nil || got != "tim@example.net" {
		t.Fatalf("asked for it: %q %v", got, err)
	}
	if got, err := chooseFrom("", "tim@withcare.co.za", nil, "tim@example.net"); err != nil || got != "tim@withcare.co.za" {
		t.Fatalf("group address first when they have one: %q %v", got, err)
	}
	if _, err := chooseFrom("alex@example.net", "", nil, "tim@example.net"); err == nil {
		t.Fatal("sent as someone else")
	}
}

// A person's addresses inside the group: their local one and their group
// name's internal twin.
func TestInsideAddresses(t *testing.T) {
	list := []peers.Peer{
		{Name: "admin", Addr: "127.0.0.1:9", Admin: true, Domain: "group.example"},
		{Name: "localbox-004", Addr: "[200::4]:9"},
	}
	got := insideAddresses(list, "200::4", "Tim", "")
	if strings.Join(got, " ") != "tim@local.4" {
		t.Fatal(got)
	}
	got = insideAddresses(list, "200::4", "Kath Smith", "kath@group.example")
	if strings.Join(got, " ") != "kath-smith@local.4 kath@group.internal" {
		t.Fatal(got)
	}
	if got := insideAddresses(nil, "200::4", "Tim", ""); len(got) != 0 {
		t.Fatal(got)
	}
}
