// Package localdns is a small nameserver for a box's own network: it
// answers for the group's internal names (a box's name under the group's
// .internal domain, and its short local mail domain, local.N) and passes
// every other question on to the network's usual nameservers. Only devices
// on the box's own network may ask: a question from anywhere else is
// refused (docs/local-names.md).
package localdns

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// Answer looks a name up in the group's own names. known says the name is
// in one of them (so with no addresses it doesn't exist); for any other
// name the question goes upstream.
type Answer func(name string) (addrs []netip.Addr, known bool)

// Server answers questions on one address.
type Server struct {
	Answer Answer
	// Upstream are the nameservers ("ip:53") other questions go to.
	Upstream func() []string
	Logf     func(string, ...any)
	// TTL of the group's own answers.
	TTL uint32
}

// Allowed says whether a device at addr may ask: the box itself, or a
// device on a private network.
func Allowed(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()
}

// ListenAndServe answers on addr (host:port), over UDP and TCP, until ctx
// ends.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		pc.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		pc.Close()
		ln.Close()
	}()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); s.serveUDP(ctx, pc) }()
	go func() { defer wg.Done(); s.serveTCP(ctx, ln) }()
	wg.Wait()
	return ctx.Err()
}

func (s *Server) serveUDP(ctx context.Context, pc net.PacketConn) {
	buf := make([]byte, 4096)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		ua, _ := from.(*net.UDPAddr)
		if ua == nil {
			continue
		}
		req := append([]byte(nil), buf[:n]...)
		go func() {
			ip, _ := netip.AddrFromSlice(ua.IP)
			if out := s.Handle(ctx, req, ip, false); out != nil {
				pc.WriteTo(out, from)
			}
		}()
	}
}

func (s *Server) serveTCP(ctx context.Context, ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			ta, _ := c.RemoteAddr().(*net.TCPAddr)
			if ta == nil {
				return
			}
			ip, _ := netip.AddrFromSlice(ta.IP)
			for {
				c.SetDeadline(time.Now().Add(10 * time.Second))
				req, err := readTCP(c)
				if err != nil {
					return
				}
				out := s.Handle(ctx, req, ip, true)
				if out == nil || writeTCP(c, out) != nil {
					return
				}
			}
		}()
	}
}

func readTCP(r io.Reader) ([]byte, error) {
	var l [2]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return nil, err
	}
	b := make([]byte, binary.BigEndian.Uint16(l[:]))
	_, err := io.ReadFull(r, b)
	return b, err
}

func writeTCP(w io.Writer, b []byte) error {
	out := make([]byte, 2, 2+len(b))
	binary.BigEndian.PutUint16(out, uint16(len(b)))
	_, err := w.Write(append(out, b...))
	return err
}

// Handle answers one question from a device at from; nil means no answer
// at all (the message couldn't be read).
func (s *Server) Handle(ctx context.Context, req []byte, from netip.Addr, tcp bool) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(req)
	if err != nil || h.Response {
		return nil
	}
	q, err := p.Question()
	if err != nil {
		return reply(h, nil, dnsmessage.RCodeFormatError, false, nil, 0)
	}
	if !Allowed(from) {
		return reply(h, &q, dnsmessage.RCodeRefused, false, nil, 0)
	}
	name := strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))
	if s.Answer != nil {
		if addrs, known := s.Answer(name); known {
			code := dnsmessage.RCodeSuccess
			if len(addrs) == 0 {
				code = dnsmessage.RCodeNameError
			}
			ttl := s.TTL
			if ttl == 0 {
				ttl = 60
			}
			return reply(h, &q, code, true, addrs, ttl)
		}
	}
	if out, err := s.forward(ctx, req, tcp); err == nil {
		return out
	} else if s.Logf != nil {
		s.Logf("localdns: %s: %v", name, err)
	}
	return reply(h, &q, dnsmessage.RCodeServerFailure, false, nil, 0)
}

// reply builds an answer to question q: addresses of q's type (A or AAAA;
// both for ANY), or none.
func reply(h dnsmessage.Header, q *dnsmessage.Question, code dnsmessage.RCode, authoritative bool, addrs []netip.Addr, ttl uint32) []byte {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{
		ID: h.ID, Response: true, OpCode: h.OpCode, RecursionDesired: h.RecursionDesired,
		RecursionAvailable: true, Authoritative: authoritative, RCode: code,
	})
	b.EnableCompression()
	if q == nil {
		out, _ := b.Finish()
		return out
	}
	b.StartQuestions()
	b.Question(*q)
	b.StartAnswers()
	rh := dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: ttl}
	for _, a := range addrs {
		a = a.Unmap()
		switch {
		case a.Is4() && (q.Type == dnsmessage.TypeA || q.Type == dnsmessage.TypeALL):
			rh.Type = dnsmessage.TypeA
			b.AResource(rh, dnsmessage.AResource{A: a.As4()})
		case a.Is6() && (q.Type == dnsmessage.TypeAAAA || q.Type == dnsmessage.TypeALL):
			rh.Type = dnsmessage.TypeAAAA
			b.AAAAResource(rh, dnsmessage.AAAAResource{AAAA: a.As16()})
		}
	}
	out, err := b.Finish()
	if err != nil {
		return nil
	}
	return out
}

// forward asks the upstream nameservers in turn, the way the question came.
func (s *Server) forward(ctx context.Context, req []byte, tcp bool) ([]byte, error) {
	if s.Upstream == nil {
		return nil, errors.New("no nameservers to ask")
	}
	ups := s.Upstream()
	if len(ups) == 0 {
		return nil, errors.New("no nameservers to ask")
	}
	var last error
	for _, up := range ups {
		out, err := ask(ctx, up, req, tcp)
		if err == nil {
			return out, nil
		}
		last = err
	}
	return nil, last
}

func ask(ctx context.Context, up string, req []byte, tcp bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	network := "udp"
	if tcp {
		network = "tcp"
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, network, up)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	if tcp {
		if err := writeTCP(c, req); err != nil {
			return nil, err
		}
		return readTCP(c)
	}
	if _, err := c.Write(req); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// SystemUpstream reads the nameservers the machine itself uses, skipping
// its own local stub (127.0.0.53): systemd-resolved's list of real ones
// first, then /etc/resolv.conf.
func SystemUpstream() []string {
	for _, path := range []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"} {
		if out := nameservers(path); len(out) > 0 {
			return out
		}
	}
	return nil
}

func nameservers(path string) []string {
	data, err := readFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(data, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		a, err := netip.ParseAddr(strings.Split(f[1], "%")[0])
		if err != nil || a.IsLoopback() {
			continue
		}
		out = append(out, net.JoinHostPort(a.String(), "53"))
	}
	return out
}

var readFile = func(path string) (string, error) {
	b, err := os.ReadFile(path)
	return string(b), err
}
