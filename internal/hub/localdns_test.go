package hub

import (
	"net/netip"
	"testing"

	"github.com/peterretief/yggstore/internal/peers"
)

func TestGroupNames(t *testing.T) {
	list := []peers.Peer{
		{Name: "admin", Addr: "[200::1]:9", Admin: true, Domain: "group.example"},
		{Name: "localbox-004", Addr: "[200::4]:9"},
		{Name: "localbox-006", Addr: "[200::6]:9"},
		{Name: "gw", Addr: "[200::9]:9", Gateway: true},
	}
	lan := []netip.Addr{netip.MustParseAddr("192.168.0.5")}
	ans := GroupNames(list, "200::4", lan)
	check := func(name string, wantKnown bool, want ...string) {
		t.Helper()
		got, known := ans(name)
		if known != wantKnown || len(got) != len(want) {
			t.Fatalf("%s: %v %v", name, got, known)
		}
		for i := range want {
			if got[i].String() != want[i] {
				t.Fatalf("%s: %v", name, got)
			}
		}
	}
	check("localbox-004.group.internal", true, "192.168.0.5", "200::4") // this box: here and on the overlay
	check("LocalBox-006.group.internal.", true, "200::6")
	check("local.4", true, "192.168.0.5", "200::4")
	check("local.6", true, "200::6")
	check("local.9", true)           // no such box: not asked of the internet
	check("gw.group.internal", true) // gateways aren't boxes
	check("anything.group.internal", true)
	check("group.internal", true)
	check("example.org", false)
	check("mail.local", false) // .local is Avahi's
	check("www.local.4", false)
}
