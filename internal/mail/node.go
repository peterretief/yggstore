package mail

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/atomicfile"
	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/files"
	"github.com/peterretief/yggstore/internal/idle"
	"github.com/peterretief/yggstore/internal/maillog"
	"github.com/peterretief/yggstore/internal/manifest"
	"github.com/peterretief/yggstore/internal/msg"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/share"
)

const (
	// MaxSize is the largest sealed message taken in. Cloudflare passes
	// messages of up to 25 MiB.
	MaxSize = 32 << 20
	// IngestPath is where the Worker posts messages on a web node.
	IngestPath = "/_yggstore/mail"
	// MailboxPath is where the Worker asks a web node whose an address is.
	MailboxPath = "/_yggstore/mailbox"

	typeMail = "mail"     // web node → recipient: a message is stored for you
	typeGot  = "mail-got" // recipient → web node: I have my own copy now
)

// Messages is the node's messaging, as mail uses it.
type Messages interface {
	Send(to, typ, body string) (msg.Message, error)
	Wait(ctx context.Context, after int64, topic string) []msg.Stored
}

// Node is a node's part in the group's mail: on a web node it takes
// messages from the Worker (Token set), and on anyone's node it collects the
// messages sent to its owner into Box.
type Node struct {
	Dir string // the node's mail state
	Box string // the owner's mailbox; "" if this node collects no mail
	// LocalCode is the sharing code of a person on a box, by the box's name
	// and their local part, for mail to their local address
	// (peers.LocalAddress); nil on a node that isn't a web node.
	LocalCode func(box, local string) (string, bool)
	// Apps holds apps' own addresses on this machine (docs/app-workflow.md):
	// APPS/NAME/sharing.key, and APPS/NAME/inbox for mail sealed for it.
	Apps   string
	Token  string // the Worker's token; "" if this node takes no mail in
	Self   string // this node's ID
	Msgs   Messages
	Peers  func() []peers.Peer
	Client client.Client
	Log    func(string, ...any)
	// Record, if set (on a web node), adds a change to a mailbox's log on
	// the web nodes (package maillog): each message taken is added there,
	// sealed for its owner, so their mailbox is whole while their node is
	// off.
	Record func(ctx context.Context, box string, data []byte) error

	mu        sync.Mutex
	st        state
	wake      chan struct{}
	refillErr string       // the last refill error logged, so it is logged once
	cpu       idle.Sampler // refills wait for an idle machine
	refused   []time.Time  // addresses the Worker was told are no one's, in the last day
}

type state struct {
	After int64 `json:"after"` // last message handled
	// Taken are messages this web node stored and handed on, kept until
	// the recipient has its own copy.
	Taken map[string]*taken `json:"taken,omitempty"`
	// Todo are messages for this node's owner not collected yet.
	Todo map[string]*notice `json:"todo,omitempty"`
}

type taken struct {
	Node  string            `json:"node"`
	Time  int64             `json:"time"`
	Stub  manifest.Manifest `json:"stub"`
	Error string            `json:"error,omitempty"`
}

// notice is what a web node sends the recipient.
type notice struct {
	ID       string          `json:"id"`
	Received int64           `json:"received"` // unix ms, when the web node took it
	Stub     json.RawMessage `json:"stub"`
	From     string          `json:"from,omitempty"` // the web node, filled in by the recipient
	Error    string          `json:"error,omitempty"`
	// InGroup is the sender's address when a member sent it through the
	// group's own mail, checked by the web node that delivered it.
	InGroup string `json:"in_group,omitempty"`
}

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (n *Node) logf(format string, args ...any) {
	if n.Log != nil {
		n.Log(format, args...)
	}
}

func (n *Node) statePath() string { return filepath.Join(n.Dir, "state.json") }

func (n *Node) load() error {
	if err := os.MkdirAll(n.Dir, 0o700); err != nil {
		return err
	}
	n.st = state{}
	if b, err := os.ReadFile(n.statePath()); err == nil {
		if err := json.Unmarshal(b, &n.st); err != nil {
			return fmt.Errorf("%s: %w", n.statePath(), err)
		}
	}
	if n.st.Taken == nil {
		n.st.Taken = map[string]*taken{}
	}
	if n.st.Todo == nil {
		n.st.Todo = map[string]*notice{}
	}
	n.wake = make(chan struct{}, 1)
	return nil
}

// save writes the state. The caller holds n.mu.
func (n *Node) save() {
	b, _ := json.MarshalIndent(n.st, "", "  ")
	if err := atomicfile.Replace(n.statePath(), append(b, '\n'), 0o600); err != nil {
		n.logf("mail: %v", err)
	}
}

func (n *Node) poke() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// Start loads the state; call it before serving IngestPath or Run.
func (n *Node) Start() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.load()
}

// Run handles mail notices until ctx ends, retrying what failed every
// minute.
func (n *Node) Run(ctx context.Context) {
	// Notices are taken alongside; Run returns once that has stopped too,
	// so nothing is written after it.
	notices := make(chan struct{})
	defer func() { <-notices }()
	go func() {
		defer close(notices)
		for ctx.Err() == nil {
			n.mu.Lock()
			after := n.st.After
			n.mu.Unlock()
			got := n.Msgs.Wait(ctx, after, "direct")
			n.mu.Lock()
			for _, s := range got {
				n.st.After = max(n.st.After, s.N)
				n.handle(s)
			}
			n.save()
			n.mu.Unlock()
			n.poke()
		}
	}()
	for {
		n.work(ctx)
		select {
		case <-ctx.Done():
			return
		case <-n.wake:
		case <-time.After(time.Minute):
		}
	}
}

// handle takes one direct message. The caller holds n.mu.
func (n *Node) handle(s msg.Stored) {
	switch s.Type {
	case typeMail:
		if n.Box == "" && n.Apps == "" {
			return
		}
		var no notice
		if json.Unmarshal([]byte(s.Body), &no) != nil || !validID.MatchString(no.ID) {
			n.logf("mail: ignoring a bad notice from %s", s.From)
			return
		}
		if n.collected(no.ID) && n.Box != "" {
			n.st.Todo[no.ID] = &notice{ID: no.ID, From: s.From, Error: "done"} // collected before; just confirm
			return
		}
		no.From, no.Error = s.From, ""
		n.st.Todo[no.ID] = &no
	case typeGot:
		if t := n.st.Taken[s.Body]; t != nil && t.Node == s.From {
			t.Error = "collected" // delete our copy (in work)
		}
	}
}

// refillBatch is how many messages one round of refilling fetches at most.
const refillBatch = 20

func (n *Node) boxPath(id, ext string) string { return filepath.Join(n.Box, id+ext) }

// collected is whether the mailbox has a message: its stub is written
// last, beside it until the mailbox files it, then in .yggstore.
func (n *Node) collected(id string) bool {
	for _, p := range []string{n.boxPath(id, ".ystub"), filepath.Join(n.Box, metaDir, id+".ystub")} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// appFor is the app on this machine a sealed message is for: its folder,
// or "" if it's for none of them.
func (n *Node) appFor(data []byte) string {
	if n.Apps == "" {
		return ""
	}
	dirs, _ := os.ReadDir(n.Apps)
	for _, d := range dirs {
		dir := filepath.Join(n.Apps, d.Name())
		id, err := share.Load(filepath.Join(dir, "sharing.key"))
		if err != nil {
			continue
		}
		if _, err := Open(id, data); err == nil {
			return dir
		}
	}
	return ""
}

// keepForApp puts a message in an app's inbox, still sealed, for the app to
// take in (and delete).
func keepForApp(dir string, no notice, data []byte) error {
	inbox := filepath.Join(dir, "inbox")
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		return err
	}
	meta, _ := json.Marshal(Meta{Received: no.Received, InGroup: no.InGroup})
	if err := atomicfile.Replace(filepath.Join(inbox, no.ID+".json"), meta, 0o600); err != nil {
		return err
	}
	return atomicfile.Replace(filepath.Join(inbox, no.ID+".sealed"), data, 0o600)
}

// work collects pending messages and deletes collected ones.
func (n *Node) work(ctx context.Context) {
	n.mu.Lock()
	var todo []notice
	for _, no := range n.st.Todo {
		todo = append(todo, *no)
	}
	n.mu.Unlock()

	for _, no := range todo {
		err := error(nil)
		if no.Error != "done" {
			err = n.collect(ctx, no)
		}
		if err == nil {
			err = n.confirm(ctx, no)
		}
		n.mu.Lock()
		if err != nil {
			if cur := n.st.Todo[no.ID]; cur != nil && cur.Error != err.Error() {
				cur.Error = err.Error()
				n.logf("mail: collecting %s: %v (will retry)", no.ID, err)
			}
		} else {
			delete(n.st.Todo, no.ID)
			n.logf("mail: collected %s", no.ID)
		}
		n.save()
		n.mu.Unlock()
	}
	// Messages the mailbox has only a stub for (after recovery) are
	// fetched from the group: only while the machine is idle, and a few
	// at a time, so a big gap never floods the machine or the network.
	if n.Box != "" && n.cpu.Idle() {
		box := &Box{Dir: n.Box}
		if got, err := box.RefillAtMost(ctx, n.Client, refillBatch); err != nil {
			if msg := err.Error(); msg != n.refillErr {
				n.refillErr = msg
				n.logf("mail: fetching messages back from the group: %v (will retry)", err)
			}
		} else if got > 0 {
			n.refillErr = ""
			n.logf("mail: fetched %d messages back from the group", got)
		}
	}
	// Collected copies go after collecting, so a message this node both
	// took and collected is cleaned up in the same pass.
	n.mu.Lock()
	var done []string
	for id, t := range n.st.Taken {
		if t.Error == "collected" {
			done = append(done, id)
		}
	}
	n.mu.Unlock()
	for _, id := range done {
		n.mu.Lock()
		t := n.st.Taken[id]
		n.mu.Unlock()
		if t == nil {
			continue
		}
		if res := files.Delete(ctx, n.Client, t.Stub); res.Err() != nil {
			n.logf("mail: deleting the web node's copy of %s: %v (will retry)", id, res.Err())
			continue
		}
		n.mu.Lock()
		delete(n.st.Taken, id)
		n.save()
		n.mu.Unlock()
	}
}

// confirm tells the web node it may delete its copy.
func (n *Node) confirm(ctx context.Context, no notice) error {
	if no.From == n.Self {
		n.mu.Lock()
		if t := n.st.Taken[no.ID]; t != nil {
			t.Error = "collected"
		}
		n.mu.Unlock()
		return nil
	}
	_, err := n.Msgs.Send(no.From, typeGot, no.ID)
	return err
}

// collect fetches a message, keeps it in the mailbox and stores a copy of
// its own in the group.
func (n *Node) collect(ctx context.Context, no notice) error {
	m, err := manifest.Unmarshal(no.Stub)
	if err != nil {
		return fmt.Errorf("bad stub: %w", err)
	}
	if m.PlaintextSize > MaxSize || !n.atMembers(m) {
		return errors.New("stub is too large or points outside the group")
	}
	sealed := n.boxPath(no.ID, ".sealed")
	data, err := os.ReadFile(sealed)
	if err != nil || n.Box == "" {
		var buf bytes.Buffer
		if err := files.Get(ctx, n.Client, m, &buf, func(string, ...any) {}); err != nil {
			return err
		}
		data = buf.Bytes()
		if !IsSealed(data) {
			return errors.New("not a sealed message")
		}
		// An app's mail goes to the app, and its row is the record.
		if app := n.appFor(data); app != "" {
			return keepForApp(app, no, data)
		}
		if n.Box == "" {
			return errors.New("it isn't for any app here, and this node keeps no mailbox")
		}
		if err := os.MkdirAll(n.Box, 0o700); err != nil {
			return err
		}
		meta, _ := json.Marshal(Meta{Received: no.Received, InGroup: no.InGroup})
		if err := atomicfile.Replace(n.boxPath(no.ID, ".json"), meta, 0o600); err != nil {
			return err
		}
		if err := atomicfile.Replace(sealed, data, 0o600); err != nil {
			return err
		}
	}
	online := n.online(ctx)
	own, _, _, err := files.PutReader(ctx, n.Client, bytes.NewReader(data), "mail-"+no.ID, online, files.PutOptions{})
	if err != nil {
		return fmt.Errorf("storing a copy: %w", err)
	}
	return files.WriteJSON(n.boxPath(no.ID, ".ystub"), own)
}

// Meta is what the mailbox keeps beside a message.
type Meta struct {
	Received int64    `json:"received"` // unix ms
	Sent     bool     `json:"sent,omitempty"`
	Folder   string   `json:"folder,omitempty"`   // "" is the Inbox (or Sent, if Sent)
	Flags    []string `json:"flags,omitempty"`    // IMAP flags: \Seen, \Flagged, ...
	UID      uint32   `json:"uid,omitempty"`      // its number in its folder
	InGroup  string   `json:"in_group,omitempty"` // a member sent it, through the group's mail
}

func (n *Node) atMembers(m manifest.Manifest) bool {
	known := map[string]bool{}
	for _, p := range n.Peers() {
		known[p.Addr] = true
	}
	for _, ch := range m.Chunks {
		for _, ref := range ch.Shards {
			if !peers.IsOverlay(ref.Peer) && !known[ref.Peer] {
				return false
			}
		}
	}
	return true
}

func (n *Node) online(ctx context.Context) []peers.Peer { return online(ctx, n.Client, n.Peers()) }

// online is the members (not gateways) that answer, to store mail on.
// Raspberry Pis (those that say they are Small) are left out: mail is
// never stored on them.
func online(ctx context.Context, c client.Client, all []peers.Peer) []peers.Peer {
	var list []peers.Peer
	for _, p := range all {
		if !p.Gateway {
			list = append(list, p)
		}
	}
	return peers.Online(ctx, list, func(ctx context.Context, p peers.Peer) error {
		info, err := c.Info(ctx, p.Addr)
		if err == nil && info.Small {
			return errSmall
		}
		return err
	})
}

var errSmall = errors.New("a Raspberry Pi: no mail on it")

// ServeHTTP answers the Worker, which sends the token. POST IngestPath?node=ID
// takes a sealed message; it answers only once the message is stored in the
// group and the recipient's notice is queued, so the Worker can tell the
// sender to retry if anything fails. GET MailboxPath?to=ADDRESS says whose
// an address is (see lookup).
func (n *Node) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if n.Token == "" {
		http.NotFound(w, r)
		return
	}
	got, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(got), []byte(n.Token)) != 1 {
		http.Error(w, "bad token", http.StatusForbidden)
		return
	}
	if r.URL.Path == MailboxPath {
		n.lookup(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	node, code := r.URL.Query().Get("node"), r.URL.Query().Get("code")
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxSize))
	if err != nil {
		http.Error(w, "message too large", http.StatusRequestEntityTooLarge)
		return
	}
	id, err := n.take(r.Context(), node, code, data, "")
	var bad badRequest
	switch {
	case errors.As(err, &bad):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"id": id})
}

type badRequest struct{ error }

func (n *Node) noteRefused(now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refused = append(n.pruneRefused(now), now)
}

func (n *Node) pruneRefused(now time.Time) []time.Time {
	return slices.DeleteFunc(n.refused, func(t time.Time) bool { return now.Sub(t) > 24*time.Hour })
}

// RefusedToday is how many addresses this web node said are no one's in
// the last day: mail the sender gets back as bounced.
func (n *Node) RefusedToday() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refused = n.pruneRefused(time.Now())
	return len(n.refused)
}

// lookup answers which node an address's mail goes to, and the sharing code
// to seal it for, from the names the admin gave in the group's list: 404 if
// the address is no one's.
func (n *Node) lookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "use GET", http.StatusMethodNotAllowed)
		return
	}
	to := r.URL.Query().Get("to")
	p, holder, ok := peers.MailHolder(n.Peers(), to)
	if !ok || p.Gateway {
		n.logf("mail: refused %q: no such mailbox in the group's names", to)
		n.noteRefused(time.Now())
		http.Error(w, "no such mailbox", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"node": p.IP(), "code": holder.Code})
}

// Take stores a sealed message in the group for a member's node and tells
// that node, which collects it into its owner's mailbox. It returns once
// both are done, so a caller told of an error can have the sender retry.
func (n *Node) Take(ctx context.Context, node string, data []byte) (string, error) {
	return n.take(ctx, node, "", data, "")
}

// take is Take, with the sharing code the message is sealed for, if known
// (for the mailbox's log), and the sender's address when a member sent it
// through the group's own mail (so not from the Worker, which anyone can
// write to).
func (n *Node) take(ctx context.Context, node, code string, data []byte, inGroup string) (string, error) {
	member := false
	for _, p := range n.Peers() {
		if p.IP() == node && !p.Gateway {
			member = true
		}
	}
	if !member {
		return "", badRequest{errors.New("no member node " + node)}
	}
	if len(data) > MaxSize || !IsSealed(data) {
		return "", badRequest{errors.New("not a sealed message")}
	}
	if node == n.Self && n.Box == "" {
		return "", errors.New("that node collects no mail")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	m, _, _, err := files.PutReader(ctx, n.Client, bytes.NewReader(data), "mail", n.online(ctx), files.PutOptions{})
	if err != nil {
		n.logf("mail: storing a message for %s: %v", node, err)
		return "", errors.New("can't store the message now")
	}
	stub, _ := manifest.Marshal(m)
	no := notice{ID: m.FileID, Received: time.Now().UnixMilli(), Stub: stub, InGroup: inGroup}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.Taken[no.ID] = &taken{Node: node, Time: no.Received, Stub: m}
	if node == n.Self {
		no.From = n.Self
		n.st.Todo[no.ID] = &no
	} else {
		body, _ := json.Marshal(no)
		if _, err := n.Msgs.Send(node, typeMail, string(body)); err != nil {
			delete(n.st.Taken, no.ID)
			files.Delete(ctx, n.Client, m)
			n.logf("mail: telling %s: %v", node, err)
			return "", errors.New("can't reach the recipient's node now")
		}
	}
	n.save()
	n.logf("mail: took %s for %s (%d bytes)", no.ID, node, len(data))
	n.poke()
	if code != "" && n.Record != nil {
		// In the mailbox's log too. The notice above is how the owner's
		// node collects it; this is how any of their devices finds it.
		go func() {
			change, err := SealChange(code, Change{Op: "add", ID: no.ID, Stub: stub, Received: no.Received, InGroup: inGroup})
			if err == nil {
				err = n.Record(context.WithoutCancel(ctx), maillog.BoxID(code), change)
			}
			if err != nil {
				n.logf("mail: adding %s to its mailbox's log: %v", no.ID, err)
			}
		}()
	}
	return no.ID, nil
}
