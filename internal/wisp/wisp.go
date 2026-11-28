// Package wisp is a Wisp server (github.com/MercuryWorkshop/wisp-protocol,
// version 1) that lets a browser tab reach this box's own Yggdrasil, and
// nothing else.
//
// A tab running Linux in WebAssembly (unkernel) has no sockets of its own:
// it carries its TCP connections over one WebSocket, as Wisp streams. Here
// every stream goes to one place, Target (the box's Yggdrasil listener on
// 127.0.0.1), whatever host the tab asked for, and only for the port the
// tab is told to use. So the tab peers with this box's Yggdrasil, and
// Yggdrasil's keys say which device it is, as for any other device. It is
// never a proxy to anywhere else.
//
// The WebSocket's path holds a token (/wisp/TOKEN/), so only the people
// given one can peer this way.
package wisp

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Packet types and close reasons, from the protocol.
const (
	pConnect  = 0x01
	pData     = 0x02
	pContinue = 0x03
	pClose    = 0x04

	closeVoluntary  = 0x02
	closeNetwork    = 0x03
	closeInvalid    = 0x41
	closeRefused    = 0x44
	closeBlocked    = 0x48
	closeThrottled  = 0x49
	streamTCP       = 0x01
	bufferPackets   = 128     // DATA packets a stream may have in flight
	maxStreams      = 8       // streams open at once, per tab
	maxPacket       = 1 << 20 // a WebSocket message
	idleConnTimeout = 10 * time.Minute
)

// Server answers Wisp at /wisp/TOKEN/.
type Server struct {
	// Target is where every stream goes: the box's Yggdrasil listener,
	// such as 127.0.0.1:14416.
	Target string
	// Port is the port a tab must ask for (Target's port if 0).
	Port uint16
	// Tokens says whether a token is let in.
	Tokens func(token string) bool
	// Pages, if set, answers everything but /wisp/: the page that boots a
	// tab (static files, Range requests included, for the disk images).
	Pages http.Handler
	Logf   func(format string, args ...any)
}

func (s *Server) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	} else {
		log.Printf(format, args...)
	}
}

// TokenList lets in the tokens given, compared in constant time.
func TokenList(tokens []string) func(string) bool {
	return func(t string) bool {
		ok := false
		for _, want := range tokens {
			if want != "" && subtle.ConstantTimeCompare([]byte(t), []byte(want)) == 1 {
				ok = true
			}
		}
		return ok
	}
}

func (s *Server) port() uint16 {
	if s.Port != 0 {
		return s.Port
	}
	_, p, err := net.SplitHostPort(s.Target)
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseUint(p, 10, 16)
	return uint16(n)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/wisp/")
	if !ok && s.Pages != nil {
		// Isolated, as the kernel's shared memory wants; and nothing
		// from elsewhere.
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		s.Pages.ServeHTTP(w, r)
		return
	}
	token, _, _ := strings.Cut(rest, "/")
	if !ok || token == "" || s.Tokens == nil || !s.Tokens(token) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// Any origin: the token is what lets a tab in, and the page that boots
	// the tab may be served from anywhere (our sites, or a file).
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	c.SetReadLimit(maxPacket)
	who := r.Header.Get("Cf-Connecting-Ip")
	if who == "" {
		who = r.RemoteAddr
	}
	s.logf("wisp: a tab from %s connected", who)
	n := s.serve(r.Context(), c)
	s.logf("wisp: the tab from %s went (%d streams)", who, n)
}

type stream struct {
	conn net.Conn
	in   chan []byte // DATA from the tab, to the socket
	once sync.Once
}

type session struct {
	s       *Server
	c       *websocket.Conn
	ctx     context.Context
	wmu     sync.Mutex
	mu      sync.Mutex
	streams map[uint32]*stream
}

func packet(typ byte, id uint32, payload []byte) []byte {
	b := make([]byte, 5+len(payload))
	b[0] = typ
	binary.LittleEndian.PutUint32(b[1:], id)
	copy(b[5:], payload)
	return b
}

func (ss *session) send(typ byte, id uint32, payload []byte) error {
	ss.wmu.Lock()
	defer ss.wmu.Unlock()
	ctx, cancel := context.WithTimeout(ss.ctx, time.Minute)
	defer cancel()
	return ss.c.Write(ctx, websocket.MessageBinary, packet(typ, id, payload))
}

// sendContinue tells the tab how many more DATA packets it may send on
// stream id: the room left in its buffer (all of it for stream 0, the
// starting amount for every stream).
func (ss *session) sendContinue(id uint32, room int) error {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], uint32(room))
	return ss.send(pContinue, id, b[:])
}

func (ss *session) close(id uint32, reason byte, tell bool) {
	ss.mu.Lock()
	st := ss.streams[id]
	delete(ss.streams, id)
	ss.mu.Unlock()
	if st != nil {
		st.once.Do(func() {
			close(st.in)
			if st.conn != nil {
				st.conn.Close()
			}
		})
	}
	if tell {
		ss.send(pClose, id, []byte{reason})
	}
}

func (s *Server) serve(ctx context.Context, c *websocket.Conn) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ss := &session{s: s, c: c, ctx: ctx, streams: map[uint32]*stream{}}
	defer func() {
		ss.mu.Lock()
		ids := make([]uint32, 0, len(ss.streams))
		for id := range ss.streams {
			ids = append(ids, id)
		}
		ss.mu.Unlock()
		for _, id := range ids {
			ss.close(id, 0, false)
		}
		c.Close(websocket.StatusNormalClosure, "")
	}()
	// Version 1: the first packet is a CONTINUE on stream 0.
	if ss.sendContinue(0, bufferPackets) != nil {
		return 0
	}
	opened := 0
	for {
		rctx, rcancel := context.WithTimeout(ctx, idleConnTimeout)
		typ, b, err := c.Read(rctx)
		rcancel()
		if err != nil {
			return opened
		}
		if typ != websocket.MessageBinary || len(b) < 5 {
			continue
		}
		id := binary.LittleEndian.Uint32(b[1:5])
		payload := b[5:]
		switch b[0] {
		case pConnect:
			if id == 0 || len(payload) < 3 {
				ss.send(pClose, id, []byte{closeInvalid})
				continue
			}
			ss.mu.Lock()
			_, dup := ss.streams[id]
			full := len(ss.streams) >= maxStreams
			ss.mu.Unlock()
			if dup {
				ss.send(pClose, id, []byte{closeInvalid})
				continue
			}
			if full {
				ss.send(pClose, id, []byte{closeThrottled})
				continue
			}
			kind, port, host := payload[0], binary.LittleEndian.Uint16(payload[1:3]), string(payload[3:])
			if kind != streamTCP || port != s.port() {
				s.logf("wisp: refused a stream to %s port %d", host, port)
				ss.send(pClose, id, []byte{closeBlocked})
				continue
			}
			// Twice the credit: packets already on their way when a CONTINUE
			// goes out still fit.
			st := &stream{in: make(chan []byte, 2*bufferPackets)}
			ss.mu.Lock()
			ss.streams[id] = st
			ss.mu.Unlock()
			opened++
			go ss.run(id, st)
		case pData:
			ss.mu.Lock()
			st := ss.streams[id]
			ss.mu.Unlock()
			if st == nil {
				continue
			}
			data := append([]byte(nil), payload...)
			select {
			case st.in <- data:
			default: // more than the CONTINUE allowed: the tab broke the rules
				ss.close(id, closeThrottled, true)
			}
		case pClose:
			ss.close(id, 0, false)
		}
	}
}

// run connects a stream to Target and copies both ways.
func (ss *session) run(id uint32, st *stream) {
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ss.ctx, "tcp", ss.s.Target)
	if err != nil {
		ss.close(id, closeRefused, true)
		return
	}
	ss.mu.Lock()
	if ss.streams[id] != st { // closed while dialling
		ss.mu.Unlock()
		conn.Close()
		return
	}
	st.conn = conn
	ss.mu.Unlock()

	go func() { // socket to tab
		buf := make([]byte, 32<<10)
		for {
			n, err := conn.Read(buf)
			if n > 0 && ss.send(pData, id, buf[:n]) != nil {
				break
			}
			if err != nil {
				reason := byte(closeVoluntary)
				if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
					reason = closeNetwork
				}
				ss.close(id, reason, true)
				return
			}
		}
		ss.close(id, closeNetwork, true)
	}()
	// tab to socket, with a CONTINUE each half buffer
	got := 0
	for data := range st.in {
		if _, err := conn.Write(data); err != nil {
			ss.close(id, closeNetwork, true)
			return
		}
		got++
		if got >= bufferPackets/2 {
			got = 0
			if ss.sendContinue(id, max(0, bufferPackets-len(st.in))) != nil {
				return
			}
		}
	}
}
