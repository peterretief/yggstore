package hub

import (
	"net"
	"testing"
)

func TestSignInName(t *testing.T) {
	st := HubState{People: []Person{{Name: "kath"}, {Name: "alex"}}}
	routed := func(p Person) string {
		if p.Name == "kath" {
			return "kath@ngoacademy.example"
		}
		return ""
	}
	for name, want := range map[string]string{
		"kath": "kath", "KATH": "kath", "kath@ngoacademy.example": "kath",
		"alex@anywhere.example": "alex", "nobody": "", "nobody@ngoacademy.example": "",
	} {
		p, ok := signInName(st, nil, "", name, routed)
		if got := map[bool]string{true: p.Name}[ok]; got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
}

func TestOnBoxNetworkIP(t *testing.T) {
	for ip, want := range map[string]bool{"192.168.0.20": true, "10.1.2.3": true, "127.0.0.1": true, "fe80::1": true,
		"8.8.8.8": false, "201:2833:bb73:58d3:efdd:9d35:aa53:d65b": false} {
		if got := onBoxNetworkIP(net.ParseIP(ip)); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
}
