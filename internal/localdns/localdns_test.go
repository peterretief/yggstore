package localdns

import (
	"context"
	"net"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

func query(t *testing.T, name string, typ dnsmessage.Type) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 7, RecursionDesired: true})
	b.StartQuestions()
	b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET})
	out, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func parse(t *testing.T, out []byte) (dnsmessage.Header, []dnsmessage.Resource) {
	t.Helper()
	var m dnsmessage.Message
	if err := m.Unpack(out); err != nil {
		t.Fatal(err)
	}
	return m.Header, m.Answers
}

func TestAnswers(t *testing.T) {
	box4 := netip.MustParseAddr("192.168.0.5")
	box6 := netip.MustParseAddr("200::4")
	s := &Server{Answer: func(name string) ([]netip.Addr, bool) {
		switch name {
		case "localbox-004.group.internal":
			return []netip.Addr{box4, box6}, true
		case "nobox.group.internal":
			return nil, true
		}
		return nil, false
	}}
	lan := netip.MustParseAddr("192.168.0.20")
	ctx := context.Background()

	h, ans := parse(t, s.Handle(ctx, query(t, "LocalBox-004.group.internal.", dnsmessage.TypeA), lan, false))
	if h.RCode != dnsmessage.RCodeSuccess || !h.Authoritative || len(ans) != 1 || ans[0].Body.(*dnsmessage.AResource).A != box4.As4() {
		t.Fatalf("A: %v %v", h, ans)
	}
	_, ans = parse(t, s.Handle(ctx, query(t, "localbox-004.group.internal.", dnsmessage.TypeAAAA), lan, false))
	if len(ans) != 1 || ans[0].Body.(*dnsmessage.AAAAResource).AAAA != box6.As16() {
		t.Fatalf("AAAA: %v", ans)
	}
	h, ans = parse(t, s.Handle(ctx, query(t, "nobox.group.internal.", dnsmessage.TypeA), lan, false))
	if h.RCode != dnsmessage.RCodeNameError || len(ans) != 0 {
		t.Fatalf("unknown box: %v", h)
	}
	// Only devices on the box's own network.
	h, _ = parse(t, s.Handle(ctx, query(t, "localbox-004.group.internal.", dnsmessage.TypeA), netip.MustParseAddr("8.8.8.8"), false))
	if h.RCode != dnsmessage.RCodeRefused {
		t.Fatalf("outsider: %v", h.RCode)
	}
	for _, ok := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.9", "192.168.1.1", "fd00::1", "fe80::1", "::ffff:192.168.0.2"} {
		if !Allowed(netip.MustParseAddr(ok)) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, no := range []string{"8.8.8.8", "200::4", "2001:db8::1", "105.225.9.52"} {
		if Allowed(netip.MustParseAddr(no)) {
			t.Errorf("%s allowed", no)
		}
	}
}

// Every other question goes to the usual nameservers, and their answer
// comes back as it was.
func TestForwards(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 512)
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		var p dnsmessage.Parser
		h, _ := p.Start(buf[:n])
		q, _ := p.Question()
		pc.WriteTo(reply(h, &q, dnsmessage.RCodeSuccess, false, []netip.Addr{netip.MustParseAddr("93.184.216.34")}, 300), from)
	}()
	s := &Server{Answer: func(string) ([]netip.Addr, bool) { return nil, false },
		Upstream: func() []string { return []string{pc.LocalAddr().String()} }}
	h, ans := parse(t, s.Handle(context.Background(), query(t, "example.org.", dnsmessage.TypeA), netip.MustParseAddr("192.168.0.20"), false))
	if h.ID != 7 || h.RCode != dnsmessage.RCodeSuccess || len(ans) != 1 || ans[0].Header.TTL != 300 {
		t.Fatalf("forwarded: %v %v", h, ans)
	}
	// No upstream: a failure, not silence.
	s.Upstream = func() []string { return nil }
	h, _ = parse(t, s.Handle(context.Background(), query(t, "example.org.", dnsmessage.TypeA), netip.MustParseAddr("192.168.0.20"), false))
	if h.RCode != dnsmessage.RCodeServerFailure {
		t.Fatal(h.RCode)
	}
}

func TestNameservers(t *testing.T) {
	old := readFile
	defer func() { readFile = old }()
	readFile = func(string) (string, error) {
		return "# x\nnameserver 127.0.0.53\nnameserver 192.168.0.1\nnameserver fe80::1%eth0\nsearch lan\n", nil
	}
	got := SystemUpstream()
	if len(got) != 2 || got[0] != "192.168.0.1:53" || got[1] != "[fe80::1]:53" {
		t.Fatal(got)
	}
}
