// Package maillog keeps every mailbox's changes on all the group's web
// nodes, so a mailbox can be rebuilt, and kept up to date, from any of
// them while its owner's machine is off (docs/mail-anywhere.md, step 2).
//
// A mailbox's log is a list of entries, each one change: a message came
// in, was moved or flagged, or deleted. What an entry says is sealed for
// the mailbox's owner, so a web node keeps and passes on entries it can't
// read. A web node writes an entry when it takes a message for the
// mailbox; the owner's devices write one for each change they make. Every
// entry goes straight to the other web nodes over Yggdrasil, and each web
// node asks the others now and then for what it missed, as sites' data
// does (package site).
//
// On disk a mailbox's log is one text file, DIR/BOX.jsonl, one entry per
// line. BOX is the mailbox's ID: a hash of its owner's sharing code.
package maillog

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Path is where the node API answers for mailbox logs.
const Path = "/v1/mail-log/"

const (
	maxData   = 96 << 10 // an entry's sealed change
	pullBatch = 500
	pullEvery = time.Minute
	shareWait = 20 * time.Second
	othersAge = 5 * time.Minute
)

// By says who wrote an entry.
const (
	ByWeb   = "web"   // a web node, taking a message for the mailbox
	ByOwner = "owner" // one of the mailbox owner's devices
)

// Entry is one change to a mailbox.
type Entry struct {
	ID   string `json:"id"`   // NODE/SEQ
	Time int64  `json:"t"`    // unix ms, when the web node took it
	Node string `json:"node"` // the web node that took it
	Seq  int64  `json:"seq"`  // its number there
	By   string `json:"by"`   // ByWeb or ByOwner
	Data string `json:"data"` // the change, sealed for the owner (base64)
	Got  int64  `json:"got"`  // unix ms, when this web node got it
}

// Before is whether e comes before f in the one order every device
// applies entries in.
func (e Entry) Before(f Entry) bool {
	if e.Time != f.Time {
		return e.Time < f.Time
	}
	if e.Node != f.Node {
		return e.Node < f.Node
	}
	return e.Seq < f.Seq
}

// BoxID is a mailbox's ID, from its owner's sharing code.
func BoxID(code string) string {
	sum := sha256.Sum256([]byte("yggstore mailbox " + strings.TrimSpace(code)))
	return hex.EncodeToString(sum[:16])
}

var validBox = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Store is a web node's copy of every mailbox's log.
type Store struct {
	Dir  string
	Self string // this node's IP address
	// Others are the group's web nodes' node API addresses ([ip]:port),
	// this one among them or not.
	Others func(ctx context.Context) []string
	// Member says whether an IP address is a member node's: only members
	// may read a log or add to one.
	Member func(ip string) bool
	Client *http.Client
	Logf   func(string, ...any)

	mu    sync.Mutex
	boxes map[string]*boxLog
	pulls map[string]int64 // "box addr" → the got time reached there

	othersMu sync.Mutex
	others   []string
	othersAt time.Time
}

type boxLog struct {
	rec     sync.Mutex // one new entry at a time, so numbers aren't taken twice
	mu      sync.Mutex
	path    string
	entries []Entry
	ids     map[string]bool
	seq     map[string]int64 // per node: its highest number
	last    int64            // the highest time
}

func (s *Store) logf(f string, a ...any) {
	if s.Logf != nil {
		s.Logf(f, a...)
	}
}

func (s *Store) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// open is a mailbox's log, read from disk the first time.
func (s *Store) open(box string) (*boxLog, error) {
	if !validBox.MatchString(box) {
		return nil, errors.New("bad mailbox")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.boxes[box]; b != nil {
		return b, nil
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	b := &boxLog{path: filepath.Join(s.Dir, box+".jsonl"), ids: map[string]bool{}, seq: map[string]int64{}}
	if f, err := os.Open(b.path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 4*maxData)
		for sc.Scan() {
			var e Entry
			if json.Unmarshal(sc.Bytes(), &e) == nil && !b.ids[e.ID] {
				b.note(e)
			}
		}
		f.Close()
	}
	if s.boxes == nil {
		s.boxes = map[string]*boxLog{}
	}
	s.boxes[box] = b
	return b, nil
}

func (b *boxLog) note(e Entry) {
	b.entries = append(b.entries, e)
	b.ids[e.ID] = true
	b.seq[e.Node] = max(b.seq[e.Node], e.Seq)
	b.last = max(b.last, e.Time)
}

func valid(e Entry) bool {
	return e.ID == fmt.Sprintf("%s/%d", e.Node, e.Seq) && e.Node != "" && e.Seq > 0 && e.Time > 0 &&
		(e.By == ByWeb || e.By == ByOwner) && len(e.Data) > 0 && len(e.Data) <= maxData*4/3+4
}

// add keeps entries, giving those that are new here. got is when.
func (b *boxLog) add(entries []Entry, got time.Time) ([]Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var fresh []Entry
	var buf bytes.Buffer
	t := got.UnixMilli()
	for _, e := range entries {
		if !valid(e) || b.ids[e.ID] {
			continue
		}
		e.Got = max(t, b.lastGot()+1) // got times only go up here, for pulls
		line, _ := json.Marshal(e)
		buf.Write(line)
		buf.WriteByte('\n')
		b.note(e)
		fresh = append(fresh, e)
	}
	if buf.Len() == 0 {
		return nil, nil
	}
	f, err := os.OpenFile(b.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	return fresh, f.Close()
}

func (b *boxLog) lastGot() int64 {
	if len(b.entries) == 0 {
		return 0
	}
	return b.entries[len(b.entries)-1].Got
}

// since is the entries this web node got after got, oldest first, at most
// limit, and the got time of the last one given.
func (b *boxLog) since(got int64, limit int) ([]Entry, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := sort.Search(len(b.entries), func(i int) bool { return b.entries[i].Got > got })
	out := append([]Entry(nil), b.entries[i:min(len(b.entries), i+limit)]...)
	if len(out) > 0 {
		got = out[len(out)-1].Got
	}
	return out, got
}

// Record takes a new change for a mailbox at this web node, keeps it, and
// passes it to the other web nodes. data is the change, already sealed for
// the owner.
func (s *Store) Record(ctx context.Context, box, by string, data []byte) (Entry, error) {
	if len(data) == 0 || len(data) > maxData {
		return Entry{}, errors.New("a change is 1 byte to 96 KiB")
	}
	b, err := s.open(box)
	if err != nil {
		return Entry{}, err
	}
	b.rec.Lock()
	defer b.rec.Unlock()
	b.mu.Lock()
	now := time.Now()
	e := Entry{Node: s.Self, Seq: b.seq[s.Self] + 1, Time: max(now.UnixMilli(), b.last+1), By: by,
		Data: b64(data)}
	e.ID = fmt.Sprintf("%s/%d", e.Node, e.Seq)
	b.mu.Unlock()
	if _, err := b.add([]Entry{e}, now); err != nil {
		return Entry{}, err
	}
	s.share(ctx, box, []Entry{e})
	return e, nil
}

// share sends entries to the other web nodes, waiting a little for them;
// one that misses them gets them when it next pulls.
func (s *Store) share(ctx context.Context, box string, entries []Entry) {
	body, _ := json.Marshal(map[string]any{"box": box, "entries": entries})
	ctx, cancel := context.WithTimeout(ctx, shareWait)
	defer cancel()
	var wg sync.WaitGroup
	for _, addr := range s.otherNodes(ctx) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+Path+"entries", bytes.NewReader(body))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/json")
			if resp, err := s.client().Do(req); err == nil {
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
}

// otherNodes are the other web nodes' addresses, looked up now and then.
func (s *Store) otherNodes(ctx context.Context) []string {
	if s.Others == nil {
		return nil
	}
	s.othersMu.Lock()
	defer s.othersMu.Unlock()
	if s.othersAt.IsZero() || time.Since(s.othersAt) > othersAge {
		var out []string
		for _, a := range s.Others(ctx) {
			if ipOf(a) != ipOf(s.Self) {
				out = append(out, a)
			}
		}
		s.others, s.othersAt = out, time.Now()
	}
	return append([]string(nil), s.others...)
}

func (s *Store) isWebNode(ctx context.Context, ip string) bool {
	for _, a := range s.otherNodes(ctx) {
		if ipOf(a) == ipOf(ip) {
			return true
		}
	}
	return false
}

// Serve answers on the node API (Path…):
//
//	POST entries {box, entries}   another web node passing on entries
//	GET  entries?box=B&got=T      a mailbox's entries got after T (members)
//	GET  boxes                    the mailboxes this web node has logs for
//	POST change {box, data}       an owner's device adding a change (members)
func (s *Store) Serve(w http.ResponseWriter, r *http.Request, caller string) bool {
	path, ok := strings.CutPrefix(r.URL.Path, Path)
	if !ok {
		return false
	}
	member := s.Member != nil && s.Member(ipOf(caller))
	switch {
	case path == "entries" && r.Method == http.MethodPost:
		if !s.isWebNode(r.Context(), caller) {
			http.Error(w, "only the group's web nodes", http.StatusForbidden)
			return true
		}
		var in struct {
			Box     string  `json:"box"`
			Entries []Entry `json:"entries"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(&in); err != nil || len(in.Entries) > pullBatch {
			http.Error(w, "bad entries", http.StatusBadRequest)
			return true
		}
		b, err := s.open(in.Box)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		if _, err := b.add(in.Entries, time.Now()); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return true
		}
		w.WriteHeader(http.StatusNoContent)
	case path == "entries" && r.Method == http.MethodGet:
		if !member {
			http.Error(w, "only the group's members", http.StatusForbidden)
			return true
		}
		box := r.URL.Query().Get("box")
		got, _ := strconv.ParseInt(r.URL.Query().Get("got"), 10, 64)
		out := struct {
			Entries []Entry `json:"entries"`
			Got     int64   `json:"got"`
		}{Entries: []Entry{}, Got: got}
		if !validBox.MatchString(box) {
			http.Error(w, "bad mailbox", http.StatusBadRequest)
			return true
		}
		if _, err := os.Stat(filepath.Join(s.Dir, box+".jsonl")); err == nil {
			b, err := s.open(box)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return true
			}
			if es, g := b.since(got, pullBatch); len(es) > 0 {
				out.Entries, out.Got = es, g
			}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	case path == "boxes" && r.Method == http.MethodGet:
		if !member {
			http.Error(w, "only the group's members", http.StatusForbidden)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string][]string{"boxes": s.Boxes()})
	case path == "change" && r.Method == http.MethodPost:
		if !member {
			http.Error(w, "only the group's members", http.StatusForbidden)
			return true
		}
		var in struct {
			Box  string `json:"box"`
			Data []byte `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 2*maxData)).Decode(&in); err != nil {
			http.Error(w, "bad change", http.StatusBadRequest)
			return true
		}
		e, err := s.Record(r.Context(), in.Box, ByOwner, in.Data)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(e)
	default:
		http.NotFound(w, r)
	}
	return true
}

// Boxes are the mailboxes this web node keeps a log for.
func (s *Store) Boxes() []string {
	ents, _ := os.ReadDir(s.Dir)
	out := []string{}
	for _, e := range ents {
		if box, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && validBox.MatchString(box) {
			out = append(out, box)
		}
	}
	return out
}

// Run asks the other web nodes, every minute, for the mailboxes they have
// and the entries this one missed: after it was off, or when it is new.
func (s *Store) Run(ctx context.Context) {
	for {
		s.Pull(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(pullEvery):
		}
	}
}

// Pull catches up once with every other web node.
func (s *Store) Pull(ctx context.Context) {
	for _, addr := range s.otherNodes(ctx) {
		var in struct {
			Boxes []string `json:"boxes"`
		}
		if get(ctx, s.client(), "http://"+addr+Path+"boxes", &in) != nil {
			continue
		}
		for _, box := range in.Boxes {
			if !validBox.MatchString(box) {
				continue
			}
			key := box + " " + addr
			s.mu.Lock()
			got := s.pulls[key]
			s.mu.Unlock()
			got, err := Fetch(ctx, s.client(), addr, box, got, func(es []Entry) error {
				b, err := s.open(box)
				if err != nil {
					return err
				}
				_, err = b.add(es, time.Now())
				return err
			})
			if err != nil {
				s.logf("mail log: catching up on a mailbox from %s: %v", addr, err)
			}
			s.mu.Lock()
			if s.pulls == nil {
				s.pulls = map[string]int64{}
			}
			s.pulls[key] = got
			s.mu.Unlock()
		}
	}
}

// Fetch reads a mailbox's entries from the web node at addr got after got,
// in batches, handing each to take, and gives the got time reached: what
// to ask from next time. It stops at the first batch take turns down.
func Fetch(ctx context.Context, c *http.Client, addr, box string, got int64, take func([]Entry) error) (int64, error) {
	for range 1000 {
		var out struct {
			Entries []Entry `json:"entries"`
			Got     int64   `json:"got"`
		}
		url := "http://" + addr + Path + "entries?box=" + box + "&got=" + strconv.FormatInt(got, 10)
		if err := get(ctx, c, url, &out); err != nil {
			return got, err
		}
		if len(out.Entries) == 0 {
			return got, nil
		}
		if err := take(out.Entries); err != nil {
			return got, err
		}
		got = out.Got
		if len(out.Entries) < pullBatch {
			return got, nil
		}
	}
	return got, nil
}

// Send hands a change to the web node at addr for a mailbox, which keeps
// it and passes it on.
func Send(ctx context.Context, c *http.Client, addr, box string, data []byte) (Entry, error) {
	body, _ := json.Marshal(map[string]any{"box": box, "data": data})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+Path+"change", bytes.NewReader(body))
	if err != nil {
		return Entry{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return Entry{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return Entry{}, fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var e Entry
	return e, json.NewDecoder(resp.Body).Decode(&e)
}

func get(ctx context.Context, c *http.Client, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 128<<20)).Decode(out)
}

// Decode is an entry's sealed change.
func (e Entry) Decode() ([]byte, error) { return unb64(e.Data) }

func ipOf(addr string) string {
	h := addr
	if host, _, err := net.SplitHostPort(addr); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if ip := net.ParseIP(h); ip != nil {
		return ip.String()
	}
	return h
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func unb64(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }
