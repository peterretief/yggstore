package wisp

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// echo listens and sends back what it gets.
func echo(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 64<<10)
				for {
					n, err := c.Read(buf)
					if n > 0 {
						c.Write(buf[:n])
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return l.Addr().String()
}

type client struct {
	t *testing.T
	c *websocket.Conn
}

func dial(t *testing.T, url string) (*client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(maxPacket)
	t.Cleanup(func() { c.CloseNow() })
	return &client{t, c}, nil
}

func (c *client) send(typ byte, id uint32, payload []byte) {
	if err := c.c.Write(context.Background(), websocket.MessageBinary, packet(typ, id, payload)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) read() (byte, uint32, []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := c.c.Read(ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	return b[0], binary.LittleEndian.Uint32(b[1:5]), b[5:]
}

func connect(port uint16, host string) []byte {
	b := []byte{streamTCP, 0, 0}
	binary.LittleEndian.PutUint16(b[1:], port)
	return append(b, host...)
}

func TestWisp(t *testing.T) {
	target := echo(t)
	_, p, _ := net.SplitHostPort(target)
	s := &Server{Target: target, Tokens: TokenList([]string{"good-token-0123456789"}), Logf: t.Logf}
	ts := httptest.NewServer(s)
	defer ts.Close()
	base := "ws" + strings.TrimPrefix(ts.URL, "http")

	// No token, or a wrong one: no WebSocket at all.
	for _, path := range []string{"/wisp/", "/wisp/wrong/", "/other/good-token-0123456789/"} {
		if _, err := dial(t, base+path); err == nil {
			t.Fatalf("%s: let in", path)
		}
	}

	c, err := dial(t, base+"/wisp/good-token-0123456789/")
	if err != nil {
		t.Fatal(err)
	}
	if typ, id, pl := c.read(); typ != pContinue || id != 0 || binary.LittleEndian.Uint32(pl) != bufferPackets {
		t.Fatalf("first packet %x %d %v, want CONTINUE on 0", typ, id, pl)
	}

	var port uint16
	for _, ch := range p {
		port = port*10 + uint16(ch-'0')
	}

	// Another port: blocked. The host asked for doesn't matter.
	c.send(pConnect, 7, connect(22, "127.0.0.1"))
	if typ, id, pl := c.read(); typ != pClose || id != 7 || pl[0] != closeBlocked {
		t.Fatalf("port 22: %x %d %v, want CLOSE blocked", typ, id, pl)
	}

	// The right port, any host name: goes to the target. Data sent at
	// once, before any answer, as clients do.
	c.send(pConnect, 9, connect(port, "anything.example"))
	c.send(pData, 9, []byte("hello "))
	c.send(pData, 9, []byte("yggdrasil"))
	var got []byte
	for len(got) < len("hello yggdrasil") {
		typ, id, pl := c.read()
		if typ == pData && id == 9 {
			got = append(got, pl...)
		}
	}
	if string(got) != "hello yggdrasil" {
		t.Fatalf("echo %q", got)
	}

	// Lots of packets: CONTINUEs come, nothing is lost.
	want := bytes.Repeat([]byte("0123456789abcdef"), 8)
	go func() {
		for range 3 * bufferPackets {
			c.send(pData, 9, want)
		}
	}()
	total, conts := 0, 0
	for total < 3*bufferPackets*len(want) {
		typ, id, pl := c.read()
		switch {
		case typ == pData && id == 9:
			total += len(pl)
		case typ == pContinue && id == 9:
			conts++
		case typ == pClose:
			t.Fatalf("closed: %v", pl)
		}
	}
	if conts == 0 {
		t.Fatal("no CONTINUE for a busy stream")
	}

	// The tab closes it.
	c.send(pClose, 9, []byte{closeVoluntary})
	// Too many streams at once.
	for i := uint32(100); i < 100+maxStreams; i++ {
		c.send(pConnect, i, connect(port, "x"))
	}
	c.send(pConnect, 999, connect(port, "x"))
	for {
		typ, id, pl := c.read()
		if id == 999 {
			if typ != pClose || pl[0] != closeThrottled {
				t.Fatalf("stream over the limit: %x %v", typ, pl)
			}
			break
		}
	}
}
