// Package dashboard serves a local status page: which nodes are up, how full
// they are, and whether every stored file still has enough shards.
package dashboard

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/contacts"
	"github.com/peterretief/yggstore/internal/devices"
	"github.com/peterretief/yggstore/internal/files"
	"github.com/peterretief/yggstore/internal/invite"
	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/manifest"
	"github.com/peterretief/yggstore/internal/outbox"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/recovery"
	"github.com/peterretief/yggstore/internal/server"
	"github.com/peterretief/yggstore/internal/share"
	"github.com/peterretief/yggstore/internal/site"
	"github.com/peterretief/yggstore/internal/sitemove"
	"github.com/peterretief/yggstore/internal/websites"
	"github.com/peterretief/yggstore/internal/workcopy"
	"github.com/peterretief/yggstore/internal/ygg"
)

//go:embed index.html
var indexHTML []byte

const (
	historyLen = 60
	maxEvents  = 200
)

type Config struct {
	PeersPath string
	StubDir   string
	SelfID    string
	Interval  time.Duration
	Client    client.Client
	Outbox    *outbox.Watcher // optional: enables the Restore button
	// Optional test cluster, shown in its own section and left out of the
	// totals: extra nodes to probe, and a folder of test stubs.
	TestPeersPath string
	TestStubDir   string
	// Sharing: your identity, the people you send to, and the name they see.
	Identity     *share.Identity
	ContactsPath string
	Name         string
	// Listen is the dashboard's own address; requests naming another host
	// are refused (see guard).
	Listen string
	// YggAddr, if set, is this machine's Yggdrasil address, which the
	// dashboard also answers on, but only to the Devices allowed in. Requests
	// from the LAN are sent there (see guard).
	YggAddr string
	Devices *devices.Watch
	// Invites (admin dashboards): where they are kept, the group's name, and
	// Yggdrasil peers a newcomer can connect through.
	InvitesPath string
	Group       string
	YggPeers    []string
	// Messaging goes through this machine's node: its local API address
	// and token file.
	MsgAPI       string
	MsgTokenPath string
	// MailDir is the mailbox this machine's node collects email into.
	MailDir string
	// NamesPath keeps name requests: those made here, and on an admin
	// dashboard those members sent (see names.go).
	NamesPath string
	// ApproveNames gives a name asked for at once when it's free and not
	// kept for the group, on an admin dashboard, and reports it to the
	// admin's mailbox; otherwise it waits under Names.
	ApproveNames bool
	// WalletDir keeps the wallet (see wallet.go): what the ledger's keeper
	// last said about this account, and on the keeper, the ledger itself.
	// "" for no wallet.
	WalletDir string
	// WalletLimit is how far below 0 a balance may go before the wallet
	// warns, in yggs (DefaultWalletLimit if 0).
	WalletLimit int64
	// StorageRate is what holding others' files earns, in yggs per
	// GB-month (DefaultStorageRate if 0; see usage.go).
	StorageRate int64
	// OwnSites, if set, serves the sites published here at SiteURL (this
	// box's Yggdrasil address), and gives their files for download.
	OwnSites *site.Own
	SiteURL  string
	// MePath keeps the name the person set on the dashboard (see me.go),
	// which takes the place of Name.
	MePath string
	// SitesDir keeps the websites published from this machine (site.Publisher).
	SitesDir string
	// Home is the yggstore home (~/.yggstore): what of it is the person's
	// own goes into the recovery copy, which is kept in Home/recovery.
	Home string
	// CloudflareToken and TunnelToken are files holding a Cloudflare API
	// token and the web nodes' tunnel token: with both, a new site in the
	// outbox's websites/ folder gets its route added. SiteService is where
	// the web nodes serve, as the tunnel reaches them.
	CloudflareToken, TunnelToken, SiteService string
	// MailOut is the web node's mail relay settings (-mail-out), whose
	// token sets a domain up for sending (domains.go).
	MailOut string
	// LocalApps is where this machine keeps where its sites' local paths
	// go (site.LocalApps).
	LocalApps string
	// Version is this yggstore's, shown under My box.
	Version string
	// HubState, on a box, is its hub's state file, and HubPeople where the
	// hub keeps people's folders: the dashboard manages the box's people
	// (see people.go).
	HubState, HubPeople string
	// LogPath keeps the activity log on disk (default: in the outbox's
	// .yggstore folder), so it survives restarts and can be looked at later.
	LogPath string
}

type PeerState struct {
	Name     string       `json:"name"`
	Addr     string       `json:"addr"`
	Up       bool         `json:"up"`
	RTTms    float64      `json:"rtt_ms"`
	Error    string       `json:"error,omitempty"`
	Info     *server.Info `json:"info,omitempty"`
	History  []float64    `json:"history"` // RTT per poll, -1 = down
	LastSeen int64        `json:"last_seen,omitempty"`
	Test     bool         `json:"test,omitempty"`
	List     string       `json:"list,omitempty"` // node's peer list: current, outdated, or old software
	// Leaving: the admin marked it as about to go down. Mine counts the
	// shards of this dashboard's own files still on it, and NoRoom those
	// repair found nowhere safe to move.
	Leaving bool `json:"leaving,omitempty"`
	Mine    int  `json:"mine,omitempty"`
	NoRoom  int  `json:"no_room,omitempty"`
}

type ShardState struct {
	Peer    string `json:"peer"` // peer name, or address if unknown
	Present bool   `json:"present"`
	machine string // its node's machine (see peers.Peer.Machine)
}

type ChunkState struct {
	Reachable int          `json:"reachable"`
	Shards    []ShardState `json:"shards"`
}

type FileState struct {
	Stub        string       `json:"stub"`
	Name        string       `json:"name"`
	Kind        string       `json:"kind"` // file or folder
	FileCount   int          `json:"file_count,omitempty"`
	Size        int          `json:"size"`
	DataShards  int          `json:"data_shards"`
	TotalShards int          `json:"total_shards"`
	Chunks      []ChunkState `json:"chunks"`
	Status      string       `json:"status"` // healthy, degraded, lost
	// Margin is how many more machines can go down before the item can't
	// be rebuilt, for its weakest chunk (see files.Margin); -1 when it
	// can't be now. Safety sorts it: full (every shard there), spares
	// (some missing, a machine or more to spare), edge (one more machine
	// down loses it) or lost.
	Margin         int              `json:"margin"`
	Safety         string           `json:"safety"`
	ChallengesLeft int              `json:"challenges_left"` // -1 = no challenges file
	Error          string           `json:"error,omitempty"`
	Test           bool             `json:"test,omitempty"`
	SharedBy       *manifest.Sender `json:"shared_by,omitempty"` // set if someone sent you this
	Versions       int              `json:"versions,omitempty"`  // older versions kept
	StoredAt       int64            `json:"stored_at,omitempty"`
}

type Event struct {
	Time int64  `json:"time"`
	Kind string `json:"kind"` // up, down, ok, warn, bad, info
	Msg  string `json:"msg"`
}

type State struct {
	GeneratedAt int64            `json:"generated_at"`
	SelfID      string           `json:"self_id"`
	StubDir     string           `json:"stub_dir"`
	Outbox      bool             `json:"outbox"`
	PeersError  string           `json:"peers_error,omitempty"`
	TestError   string           `json:"test_error,omitempty"`
	Peers       []PeerState      `json:"peers"`
	Files       []FileState      `json:"files"`
	Events      []Event          `json:"events"`
	Activity    *outbox.Activity `json:"activity,omitempty"` // upload, read-back or restore in progress
	Restore     *RestoreState    `json:"restore,omitempty"`  // where restores go, and the latest ones
	Recovery    *recovery.Status `json:"recovery,omitempty"` // the recovery copy
	WorkCopy    *workcopy.State  `json:"workcopy,omitempty"` // where the working copy is
	// This node's own peers.json entry, for a new node's first list; empty
	// unless this node is an admin and so can add nodes.
	AdminEntry string `json:"admin_entry,omitempty"`
	// SharingCode is what you give people who want to send you things.
	SharingCode string           `json:"sharing_code,omitempty"`
	Me          string           `json:"me,omitempty"`
	Contacts    []Contact        `json:"contacts"`
	Accounts    []Account        `json:"accounts"`
	Invites     []invite.Pending `json:"invites"`
	Box         *BoxState        `json:"box,omitempty"`
	// Pages are the pages the device looking may open (see pages.go).
	Pages []string `json:"pages"`
}

// Account is one person's share of the network, from what the nodes report.
// It is accounting only: nothing is enforced yet.
type Account struct {
	Owner     string `json:"owner"`
	Me        bool   `json:"me,omitempty"`
	Uses      int64  `json:"uses"`       // bytes their uploads take up across all nodes
	Holds     int64  `json:"holds"`      // bytes stored on their nodes
	ForOthers int64  `json:"for_others"` // of Holds, bytes other people uploaded
	Offered   int64  `json:"offered"`    // quota of their nodes that are up
	Nodes     int    `json:"nodes"`
	// ForCustomers is the part of ForOthers stored for paying customers
	// through the gateway, which earns credit.
	ForCustomers int64 `json:"for_customers,omitempty"`
	// Customers marks the row for the gateway's paying customers.
	Customers bool `json:"customers,omitempty"`
}

// CustomersOwner is the account paying customers' storage is counted under.
const CustomersOwner = "Paying customers"

// Contact is someone you can share with.
type Contact = contacts.Contact

type Dashboard struct {
	addDomainFn     func(ctx context.Context, domain string) ([]string, error) // tests stand in for Cloudflare
	takeMailFn      func(ctx context.Context, domain string) error
	enableSendingFn func(ctx context.Context, domain string) error
	dmarcReportsFn  func(ctx context.Context, domain string) error
	mailOffTold     map[string]bool // web nodes the admin was told take no mail
	cfg             Config
	mu              sync.Mutex
	websites        *websites.Watcher // the outbox's websites/ folder, once started
	recovery        *recovery.Keeper  // the recovery copy, once started
	workcopy        *workcopy.Tracker // where the working copy is, once started
	recoveryKick    chan struct{}     // asks keepRecords to run now
	boxList         []BoxChoice       // members running a hub, found at boxesAt
	boxesAt         time.Time
	box             *mail.Box
	spam            spamCache         // contact form spam (contactspam.go)
	fwdErr          map[string]string // the last problem forwarding each site's messages
	state           State
	history         map[string][]float64
	seen            map[string]int64
	shards          shardChecks // last answers about who holds which shard (shardcheck.go)
	events          []Event
	wake            chan struct{}
	pushed          map[string]time.Time // last list push per node, used only by poll
	took            map[string]string    // list hash@start time each node accepted last, used only by poll
	logMu           sync.Mutex           // the activity log file
	namesMu         sync.Mutex           // NamesPath, and the list while names change
	walletMu        sync.Mutex           // the wallet file, and the ledger
	yggLedger       *ygg.Ledger          // the ledger, if this dashboard keeps it
	storage         *usageFile           // the keeper's storage count, under walletMu
	storageSaved    time.Time            // when it was last written, under walletMu
	siteMu          sync.Mutex           // one website publish at a time
	repair          func()               // asks for a repair pass now (see SetRepair)
	noRoom          func() map[string]int
	down            func() map[string]int64
	asks            []deviceAsk // devices asking to be let in
	usage           usageCache  // what the box's people store
	usageOnce       sync.Once   // usageR, the boxes' usage summaries (groupusage.go)
	usageR          *usageReports
	netProbe        netProbe        // the network page's probes
	yggName         string          // this machine's name for its Yggdrasil address (see peers.YggNames), under mu
	yggDNSAt        time.Time       // when the machines' names were last added to DNS, used only by poll
	names           peers.NameCheck // which machines' names are in DNS

	moverOnce sync.Once
	moves     *sitemove.Agent // this machine's part in moving sites (moves.go)
}

func New(cfg Config) *Dashboard {
	if cfg.Interval <= 0 {
		cfg.Interval = 5 * time.Second
	}
	if cfg.LogPath == "" && cfg.Outbox != nil {
		cfg.LogPath = cfg.Outbox.LogPath()
	}
	d := &Dashboard{cfg: cfg, history: map[string][]float64{}, seen: map[string]int64{}, wake: make(chan struct{}, 1),
		pushed: map[string]time.Time{}, took: map[string]string{}}
	d.events = readLog(cfg.LogPath, maxEvents)
	return d
}

// SetRepair gives the dashboard a way to start a repair pass now, as when
// a node is marked leaving, and to learn which leaving nodes' shards it
// found nowhere safe to move (per node address), and since when nodes that
// are down have been (unix seconds, per node address).
func (d *Dashboard) SetRepair(kick func(), noRoom func() map[string]int, downSince func() map[string]int64) {
	d.mu.Lock()
	d.repair, d.noRoom, d.down = kick, noRoom, downSince
	d.mu.Unlock()
}

// Run polls until ctx ends.
func (d *Dashboard) Run(ctx context.Context) {
	d.event("info", "dashboard started, watching "+d.cfg.StubDir)
	go d.runWebsites(ctx)
	go d.runRecovery(ctx)
	go d.runForwards(ctx)
	go d.runMoves(ctx)
	t := time.NewTicker(d.cfg.Interval)
	defer t.Stop()
	for {
		d.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.wake:
		}
	}
}

func (d *Dashboard) Handler() http.Handler {
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	}
	mux.HandleFunc("GET /{$}", page)
	for path := range PagePaths {
		mux.HandleFunc("GET "+path, page)
	}
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		st := d.state
		st.Events = append([]Event{}, d.events...)
		d.mu.Unlock()
		if st.Peers == nil {
			st.Peers = []PeerState{}
		}
		if st.Files == nil {
			st.Files = []FileState{}
		}
		if d.cfg.Outbox != nil {
			st.Activity = d.cfg.Outbox.Activity()
			st.Restore = d.restoreState()
			st.Recovery = d.recoveryStatus()
			st.WorkCopy = d.workcopyState()
		}
		// Each part goes only to a device let in to its page.
		st.Pages = d.viewerPages(r)
		if !slices.Contains(st.Pages, "files") {
			st.Files, st.Activity, st.Restore, st.Recovery, st.WorkCopy = []FileState{}, nil, nil, nil, nil
			st.SharingCode, st.Contacts, st.StubDir = "", []Contact{}, ""
		}
		if !slices.Contains(st.Pages, "admin") {
			st.Events, st.AdminEntry, st.Invites, st.Accounts = []Event{}, "", []invite.Pending{}, []Account{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("POST /api/verify", d.handleVerify)
	mux.HandleFunc("POST /api/restore", d.handleRestore)
	mux.HandleFunc("POST /api/repair", d.handleRepairNow)
	mux.HandleFunc("POST /api/restore-to", d.handleRestoreTo)
	mux.HandleFunc("POST /api/recovery", d.handleRecovery)
	mux.HandleFunc("GET /api/recovery/boxes", d.handleBoxes)
	mux.HandleFunc("GET /api/versions", d.handleVersions)
	mux.HandleFunc("POST /api/restore-folder", d.handleRestoreFolder)
	mux.HandleFunc("POST /api/open-folder", d.handleOpenFolder)
	mux.HandleFunc("POST /api/delete", d.handleDelete)
	mux.HandleFunc("POST /api/nodes", d.handleAddNode)
	mux.HandleFunc("POST /api/nodes/leaving", d.handleLeaving)
	mux.HandleFunc("POST /api/nodes/remove", d.handleRemoveNode)
	mux.HandleFunc("POST /api/nodes/owner", d.handleOwner)
	mux.HandleFunc("POST /api/share", d.handleShare)
	mux.HandleFunc("POST /api/contacts", d.handleAddContact)
	mux.HandleFunc("POST /api/invites", d.handleInvite)
	mux.HandleFunc("POST /api/contacts/remove", d.handleRemoveContact)
	mux.HandleFunc("GET /api/msg", d.handleMsgState)
	mux.HandleFunc("POST /api/msg/send", d.handleMsgSend)
	mux.HandleFunc("POST /api/msg/subscribe", d.handleMsgSub)
	mux.HandleFunc("POST /api/msg/unsubscribe", d.handleMsgSub)
	mux.HandleFunc("GET /api/mail", d.handleMailList)
	mux.HandleFunc("GET /api/mail/message", d.handleMailRead)
	mux.HandleFunc("GET /api/mail/raw", d.handleMailRaw)
	mux.HandleFunc("GET /api/mail/attachment", d.handleMailAttachment)
	mux.HandleFunc("POST /api/mail/delete", d.handleMailDelete)
	mux.HandleFunc("POST /api/mail/send", d.handleMailSend)
	mux.HandleFunc("GET /api/names", d.handleNames)
	mux.HandleFunc("POST /api/names/claim", d.handleClaim)
	mux.HandleFunc("POST /api/names/app", d.handleAppName)
	mux.HandleFunc("POST /api/names/decide", d.handleDecide)
	mux.HandleFunc("POST /api/names/remove", d.handleRemoveName)
	mux.HandleFunc("POST /api/me", d.handleSetMe)
	mux.HandleFunc("GET /api/sites", d.handleSites)
	mux.HandleFunc("POST /api/sites/publish", d.handleSitePublish)
	mux.HandleFunc("GET /api/sites/download", d.handleSiteDownload)
	mux.HandleFunc("GET /api/sites/files", d.handleSiteFiles)
	mux.HandleFunc("POST /api/sites/{action}", d.handleSiteAction)
	mux.HandleFunc("GET /api/wallet", d.handleWallet)
	mux.HandleFunc("POST /api/wallet/pay", d.handleWalletPay)
	mux.HandleFunc("GET /ygg", d.handleYggPage)
	mux.HandleFunc("GET /api/ygg", d.handleYggTo)
	mux.HandleFunc("GET /api/devices", d.handleDevices)
	mux.HandleFunc("POST /api/devices/{action}", d.handleDeviceAction)
	mux.HandleFunc("GET /network", d.handleNetworkPage)
	mux.HandleFunc("GET /api/applications", d.handleApplications)
	mux.HandleFunc("POST /api/applications/decide", d.handleApplicationDecide)
	mux.HandleFunc("GET /usage", d.handleUsagePage)
	mux.HandleFunc("GET /api/usage", d.handleUsage)
	mux.HandleFunc("GET /group-mail", d.handleGroupMailPage)
	mux.HandleFunc("GET /api/group-mail", d.handleGroupMail)
	mux.HandleFunc("GET /sites", d.handleSitesPage)
	mux.HandleFunc("GET /api/moves", d.handleMoves)
	mux.HandleFunc("POST /api/moves", d.handleMoveStart)
	mux.HandleFunc("GET /api/network", d.handleNetwork)
	mux.HandleFunc("GET /api/box/people", d.handlePeople)
	mux.HandleFunc("GET /api/box/domain-live", d.handleDomainLive)
	mux.HandleFunc("POST /api/names/take-mail", d.handleTakeMail)
	mux.HandleFunc("POST /api/box/people/{action}", d.handlePeopleAction)
	mux.Handle(FilesPage, d.filesPage())
	return d.guard(mux)
}

// guard keeps other web pages out. The dashboard listens on localhost, but
// any page open in your browser can send requests there. Actions need a
// header such pages cannot add without the dashboard's consent (it never
// gives it), and the Host header must name the dashboard itself, which stops
// DNS rebinding.
//
// With YggAddr set it also listens on every address. Over Yggdrasil only the
// allowed devices get in: a Yggdrasil address can't be used without its
// private key, so it identifies the device. From anywhere else (the LAN, by
// IP or a .local name) a page is only sent on to the Yggdrasil address, so
// nothing is served without that check.
func (d *Dashboard) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if local := localIP(r); local != nil && !local.IsLoopback() {
			if d.cfg.YggAddr == "" {
				http.Error(w, "the dashboard only answers on this machine", http.StatusForbidden)
				return
			}
			if local.String() != d.cfg.YggAddr {
				if r.Method != http.MethodGet {
					http.Error(w, "open the dashboard at its Yggdrasil address", http.StatusForbidden)
					return
				}
				http.Redirect(w, r, d.yggURL()+r.URL.RequestURI(), http.StatusFound)
				return
			}
			remote := remoteIP(r)
			if remote != d.cfg.YggAddr && (d.cfg.Devices == nil || !d.cfg.Devices.Allowed(remote)) {
				if r.Method == http.MethodPost && r.URL.Path == "/ask" {
					d.ask(w, r, remote)
					return
				}
				d.notAllowed(w, remote)
				return
			}
			if r.Method == http.MethodPost && r.URL.Path == "/ask" {
				// Let in already (the asked page reloaded, which sends the
				// ask again): on to the files, or what it may open.
				to := "/"
				if d.canOpen(r, "files") {
					to = "/files"
				}
				http.Redirect(w, r, to, http.StatusSeeOther)
				return
			}
			if page := pageOf(r.URL.Path); !d.canOpen(r, page) {
				pageRefused(w, r, page)
				return
			}
		}
		host := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		listenHost, _, _ := net.SplitHostPort(d.cfg.Listen)
		d.mu.Lock()
		yggName := d.yggName
		d.mu.Unlock()
		ownName := host == "localhost" || (host != "" && host == listenHost) || net.ParseIP(host).IsLoopback() ||
			(d.cfg.YggAddr != "" && net.ParseIP(host).Equal(net.ParseIP(d.cfg.YggAddr))) ||
			(yggName != "" && strings.EqualFold(strings.TrimSuffix(host, "."), yggName))
		if !ownName {
			http.Error(w, "the dashboard only answers to its own address", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-Yggstore") != "1" {
			http.Error(w, "missing X-Yggstore header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// localIP is the address the request came in on, or nil if unknown (as in
// tests, where it's treated as localhost).
func localIP(r *http.Request) net.IP {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return nil
	}
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return nil
	}
	return net.ParseIP(host)
}

// fromThisMachine is whether r came from this machine itself, not over
// Yggdrasil or the LAN (unknown, as in tests, counts as this machine).
func fromThisMachine(r *http.Request) bool {
	local := localIP(r)
	if local == nil {
		return true
	}
	remote := net.ParseIP(remoteIP(r))
	return local.IsLoopback() && remote != nil && remote.IsLoopback()
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// yggURL is the dashboard's address on Yggdrasil: by its name, once DNS
// has it, as a bare address in [brackets] doesn't survive email and chat.
func (d *Dashboard) yggURL() string {
	_, port, _ := net.SplitHostPort(d.cfg.Listen)
	return peers.HostURL(d.yggHost(d.cfg.YggAddr), port)
}

// yggHost is this machine's name, if it is in DNS pointing at ip, or else
// ip.
func (d *Dashboard) yggHost(ip string) string {
	d.mu.Lock()
	name := d.yggName
	d.mu.Unlock()
	if d.names.Points(name, ip) {
		return name
	}
	return ip
}

// notAllowed tells a device that isn't on the list how to be added.
func (d *Dashboard) notAllowed(w http.ResponseWriter, remote string) {
	file := ""
	if d.cfg.Devices != nil {
		file = " -file " + d.cfg.Devices.Path()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Not one of your devices</title>
<body style="font-family:system-ui,sans-serif;max-width:40em;margin:3em auto;padding:0 1em;line-height:1.5">
<h1>This opens only on its owner's devices</h1>
<p>This device's Yggdrasil address is <code>%s</code>.</p>
<p>If it's yours, ask to let it in, then press <b>Allow</b> under <b>Your devices</b> on your computer's dashboard:</p>
<form method="post" action="/ask"><input name="name" placeholder="Name this device, e.g. my phone" maxlength="60"
 style="padding:.5em;width:16em"> <button style="padding:.5em 1em">Ask to let it in</button></form>
<p style="color:#666">Or run this on the machine the dashboard runs on, then reload this page:</p>
<pre style="background:#eee;padding:.8em;white-space:pre-wrap">yggstore devices%s add %s "my laptop"</pre>
</body>`, html.EscapeString(remote), html.EscapeString(file), html.EscapeString(remote))
}

func (d *Dashboard) handleVerify(w http.ResponseWriter, r *http.Request) {
	// Only stubs the dashboard itself found may be verified.
	stub := r.URL.Query().Get("stub")
	d.mu.Lock()
	known := false
	for _, f := range d.state.Files {
		if f.Stub == stub {
			known = true
		}
	}
	d.mu.Unlock()
	if !known {
		http.Error(w, "unknown stub", http.StatusNotFound)
		return
	}
	m, err := files.ReadStub(stub)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	chal, err := files.ReadChallenges(files.ChallengesPath(stub))
	if err != nil {
		http.Error(w, "no challenges file for this stub", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	results := files.Verify(ctx, d.cfg.Client, m, &chal)
	if err := files.WriteJSON(files.ChallengesPath(stub), chal); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	names := d.peerNames()
	type row struct {
		Chunk int    `json:"chunk"`
		Index int    `json:"index"`
		Peer  string `json:"peer"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	out := struct {
		Passed int   `json:"passed"`
		Total  int   `json:"total"`
		Rows   []row `json:"rows"`
	}{Total: len(results)}
	for _, res := range results {
		rw := row{Chunk: res.Chunk, Index: res.Index, Peer: nameFor(names, res.Peer), OK: res.Err == nil}
		if res.Err != nil {
			rw.Error = shortErr(res.Err)
		} else {
			out.Passed++
		}
		out.Rows = append(out.Rows, rw)
	}
	kind := "ok"
	if out.Passed < out.Total {
		kind = "bad"
	}
	d.event(kind, fmt.Sprintf("verify %s: %d/%d shards proved storage", m.FileName, out.Passed, out.Total))
	select {
	case d.wake <- struct{}{}:
	default:
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// handleRestore rebuilds a listed stub into the outbox's restored/ folder in
// the background; progress shows up in the activity log.
func (d *Dashboard) handleRestore(w http.ResponseWriter, r *http.Request) {
	if d.cfg.Outbox == nil {
		http.Error(w, "dashboard was started without -outfiles", http.StatusBadRequest)
		return
	}
	stub := r.URL.Query().Get("stub")
	if !d.knownStub(stub) {
		http.Error(w, "unknown stub", http.StatusNotFound)
		return
	}
	// An older version, if asked for.
	path, err := d.cfg.Outbox.VersionStub(stub, r.URL.Query().Get("version"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	what := filepath.Base(stub)
	if path != stub {
		what += " (an older version)"
	}
	d.Event("info", "restoring "+what+"…")
	go d.cfg.Outbox.RestoreStub(context.Background(), path)
	w.WriteHeader(http.StatusAccepted)
}

// knownStub reports whether stub is one of the listed real items.
func (d *Dashboard) knownStub(stub string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, f := range d.state.Files {
		if f.Stub == stub && !f.Test {
			return true
		}
	}
	return false
}

// handleDelete removes a listed item from all nodes in the background, then its
// stub; the outcome shows up in the activity log. Real files go through the
// outbox so a delete never overlaps an upload or restore.
func (d *Dashboard) handleDelete(w http.ResponseWriter, r *http.Request) {
	stub := r.URL.Query().Get("stub")
	d.mu.Lock()
	var f *FileState
	for i := range d.state.Files {
		if d.state.Files[i].Stub == stub {
			f = &d.state.Files[i]
		}
	}
	test := f != nil && f.Test
	var item FileState
	if f != nil {
		item = *f
	}
	d.mu.Unlock()
	if f == nil {
		http.Error(w, "unknown stub", http.StatusNotFound)
		return
	}
	f = &item
	d.Event("info", "deleting "+filepath.Base(stub)+"…")
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if d.cfg.Outbox != nil && !test {
			d.cfg.Outbox.DeleteStub(ctx, stub)
		} else if f.SharedBy != nil {
			// The shards are the sender's; only our record of them goes.
			if err := os.Remove(stub); err != nil {
				d.Event("warn", "could not remove "+filepath.Base(stub)+": "+err.Error())
			} else {
				d.Event("ok", fmt.Sprintf("removed %s (shared by %s) from your list", f.Name, f.SharedBy.Name))
			}
		} else {
			m, res, err := files.DeleteStub(ctx, d.cfg.Client, stub)
			if err != nil {
				d.Event("warn", fmt.Sprintf("delete %s: %d shards deleted, %d not; stub kept: %s", filepath.Base(stub), res.Deleted, len(res.Failed), shortErr(err)))
			} else {
				d.Event("ok", fmt.Sprintf("deleted %s from all nodes: %d shards", m.FileName, res.Deleted))
			}
		}
		select {
		case d.wake <- struct{}{}:
		default:
		}
	}()
	w.WriteHeader(http.StatusAccepted)
}

func (d *Dashboard) poll(ctx context.Context) {
	st := State{GeneratedAt: time.Now().Unix(), SelfID: d.cfg.SelfID, StubDir: d.cfg.StubDir, Outbox: d.cfg.Outbox != nil, Box: d.boxState()}
	list, err := peers.Load(d.cfg.PeersPath)
	if err != nil {
		st.PeersError = err.Error()
	}
	mainList := list
	if err == nil {
		name := peers.YggName(mainList, d.cfg.SelfID)
		d.mu.Lock()
		d.yggName = name
		d.mu.Unlock()
	}
	if d.cfg.Identity != nil {
		st.SharingCode, st.Me = d.cfg.Identity.Code(), d.me()
	}
	st.Contacts = d.contacts()
	if d.cfg.InvitesPath != "" {
		st.Invites = invite.List(d.cfg.InvitesPath)
	}
	for _, p := range mainList {
		if p.Admin && p.IP() == d.cfg.SelfID {
			b, _ := json.Marshal(p)
			st.AdminEntry = string(b)
		}
	}
	test := map[string]bool{}
	if d.cfg.TestPeersPath != "" {
		inMain := map[string]bool{}
		for _, p := range list {
			inMain[p.Addr] = true
		}
		tlist, err := peers.Load(d.cfg.TestPeersPath)
		if err != nil {
			st.TestError = err.Error()
		}
		for _, p := range tlist {
			if !inMain[p.Addr] {
				test[p.Addr] = true
				list = append(list, p)
			}
		}
	}
	st.Peers = d.probePeers(ctx, list)
	for i := range st.Peers {
		st.Peers[i].Test = test[st.Peers[i].Addr]
	}
	if st.PeersError == "" {
		d.syncLists(ctx, mainList, st.Peers, st.AdminEntry != "")
		d.syncNames(ctx, mainList)
		d.approveNames(ctx, mainList)
		d.askTrialNames(ctx)
		d.warnMailOff(mainList)
		d.sendUsage(ctx, mainList)
		d.syncWallet(ctx, mainList)
		if st.AdminEntry != "" && time.Since(d.yggDNSAt) > 30*time.Minute {
			d.yggDNSAt = time.Now()
			go d.addYggNames(ctx, mainList)
		}
	}
	st.Accounts = accounts(mainList, d.leftNodes(), st.Peers, d.cfg.SelfID)
	if k, ok := keeperOf(mainList); ok && st.PeersError == "" && k.IP() == d.cfg.SelfID {
		d.countUsage(ctx, mainList, st.Peers, time.Now())
	}

	up := map[string]bool{}
	names := map[string]string{}
	machines := map[string]string{}
	for _, p := range list {
		machines[p.Addr] = p.Machine()
	}
	d.mu.Lock()
	wasUp := map[string]bool{}
	for _, p := range d.state.Peers {
		wasUp[p.Addr] = p.Up
	}
	d.mu.Unlock()
	for _, p := range st.Peers {
		up[p.Addr] = p.Up
		names[p.Addr] = p.Name
		if p.Up && !wasUp[p.Addr] {
			d.shards.forget(p.Addr)
		}
	}
	st.Files = d.scanFiles(ctx, d.cfg.StubDir, up, names, machines)
	d.mu.Lock()
	noRoom := d.noRoom
	d.mu.Unlock()
	var stuck map[string]int
	if noRoom != nil {
		stuck = noRoom()
	}
	markLeaving(st.Peers, mainList, st.Files, stuck)
	if st.AdminEntry != "" && st.PeersError == "" {
		d.dropLeft(st.Peers)
	}
	if d.cfg.TestStubDir != "" {
		for _, f := range d.scanFiles(ctx, d.cfg.TestStubDir, up, names, machines) {
			f.Test = true
			st.Files = append(st.Files, f)
		}
	}

	d.mu.Lock()
	prev := d.state
	d.state = st
	d.mu.Unlock()
	d.diff(prev, st)
}

// accounts totals, per person, the space their uploads use and the space
// their nodes give, from each node's per-uploader counts. Uploads from a
// node that left the group are shown under its name.
func accounts(list []peers.Peer, left map[string]leftNode, states []PeerState, self string) []Account {
	byIP, byAddr := map[string]peers.Peer{}, map[string]peers.Peer{}
	for _, p := range list {
		byIP[p.IP()], byAddr[p.Addr] = p, p
	}
	operator := func(ip string) string {
		if p, ok := byIP[ip]; ok {
			if p.Gateway {
				return CustomersOwner
			}
			return p.Operator()
		}
		if ip == "" {
			return "(unrecorded)"
		}
		if l, ok := left[ip]; ok {
			return l.Name + " (left the group " + time.Unix(l.Left, 0).Format("2 Jan") + ")"
		}
		return "unknown node " + ip
	}
	acc := map[string]*Account{}
	get := func(owner string) *Account {
		if acc[owner] == nil {
			acc[owner] = &Account{Owner: owner}
		}
		return acc[owner]
	}
	for _, ps := range states {
		p, ok := byAddr[ps.Addr]
		if !ok || ps.Test {
			continue
		}
		mine := get(p.Operator())
		mine.Nodes++
		if ps.Info == nil {
			continue
		}
		mine.Offered += ps.Info.QuotaBytes
		for writer, n := range ps.Info.ByWriter {
			who := operator(writer)
			get(who).Uses += n
			mine.Holds += n
			if who != p.Operator() {
				mine.ForOthers += n
			}
			if who == CustomersOwner {
				mine.ForCustomers += n
			}
		}
	}
	me := operator(self)
	out := make([]Account, 0, len(acc))
	for _, a := range acc {
		a.Me = a.Owner == me
		a.Customers = a.Owner == CustomersOwner
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Me != out[j].Me {
			return out[i].Me
		}
		return out[i].Owner < out[j].Owner
	})
	return out
}

// syncLists marks which nodes hold this node's peer list and, if this node is
// an admin, sends it to those that don't, at most once a minute each. So an
// added node, or a hand edit of peers.json, reaches every node by itself.
// Nodes on older software report no list and are left alone. So is a node
// that took the list but still reports another one: its yggstore is older and
// drops fields it doesn't know, so sending it again would never help, until
// it restarts (as an update does).
func (d *Dashboard) syncLists(ctx context.Context, list []peers.Peer, states []PeerState, admin bool) {
	want := peers.Hash(list)
	for i := range states {
		ps := &states[i]
		if ps.Test || ps.Info == nil {
			continue
		}
		took := want + "@" + strconv.FormatInt(ps.Info.StartedAt, 10)
		switch h := ps.Info.PeersHash; {
		case h == "":
			ps.List = "old software"
		case h == want:
			ps.List = "current"
		case d.took[ps.Addr] == took:
			ps.List = "old software"
		default:
			ps.List = "outdated"
			if !admin || time.Since(d.pushed[ps.Addr]) < time.Minute {
				continue
			}
			// The list may have changed since this poll read it (a node
			// added or marked leaving): never push an older one.
			if now, err := peers.Load(d.cfg.PeersPath); err != nil || peers.Hash(now) != want {
				return
			}
			d.pushed[ps.Addr] = time.Now()
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := d.cfg.Client.PushPeers(pctx, ps.Addr, list)
			cancel()
			if err != nil {
				d.event("warn", fmt.Sprintf("could not send the node list to %s: %s", ps.Name, shortErr(err)))
				continue
			}
			ps.List = "current"
			d.took[ps.Addr] = took
			d.event("info", "sent the updated node list to "+ps.Name)
		}
	}
}

// handleInvite makes a one-time invite for someone to join the group.
// inviteYggPeers are the Yggdrasil peers a newcomer connects through: the
// members' own (ygg_listen) first, then the group's public ones (ygg_peers),
// then public.
func inviteYggPeers(peersPath string, public []string) []string {
	var out []string
	seen := map[string]bool{}
	list, _ := peers.Load(peersPath)
	for _, p := range list {
		for _, u := range p.YggListen {
			if !seen[u] {
				out, seen[u] = append(out, u), true
			}
		}
	}
	for _, u := range append(peers.PublicPeers(list), public...) {
		if !seen[u] {
			out, seen[u] = append(out, u), true
		}
	}
	return out
}

func (d *Dashboard) handleInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		For string `json:"for"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	inv, err := d.makeInvite(req.For)
	if errors.Is(err, errNotAdmin) {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	domain := ""
	if list, err := peers.Load(d.cfg.PeersPath); err == nil {
		domain = peers.GroupDomain(list)
	}
	writeJSONResp(w, map[string]any{"invite": inv.Encode(), "expires": inv.Expires, "group": inv.Group, "ygg_peers": inv.YggPeers, "domain": domain})
}

var errNotAdmin = errors.New("only an admin dashboard can invite people")

// makeInvite makes a one-time invite to the group, for someone or some box.
func (d *Dashboard) makeInvite(forWhom string) (invite.Invite, error) {
	d.mu.Lock()
	adminEntry := d.state.AdminEntry
	d.mu.Unlock()
	if adminEntry == "" || d.cfg.InvitesPath == "" {
		return invite.Invite{}, errNotAdmin
	}
	var admin peers.Peer
	json.Unmarshal([]byte(adminEntry), &admin)
	inv, err := invite.Create(d.cfg.InvitesPath, forWhom)
	if err != nil {
		return inv, err
	}
	inv.Group, inv.From, inv.Admin, inv.YggPeers = d.cfg.Group, d.me(), admin, inviteYggPeers(d.cfg.PeersPath, d.cfg.YggPeers)
	if d.cfg.Identity != nil {
		inv.SharingCode = d.cfg.Identity.Code()
	}
	who := strings.TrimSpace(forWhom)
	if who == "" {
		who = "someone"
	}
	d.event("info", fmt.Sprintf("made an invite for %s (valid 7 days, once)", who))
	return inv, nil
}

func writeJSONResp(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// contacts reads the contact list.
func (d *Dashboard) contacts() []Contact {
	if d.cfg.ContactsPath == "" {
		return []Contact{}
	}
	return contacts.Load(d.cfg.ContactsPath)
}

func (d *Dashboard) handleAddContact(w http.ResponseWriter, r *http.Request) {
	var c Contact
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&c); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	own := ""
	if d.cfg.Identity != nil {
		own = d.cfg.Identity.Code()
	}
	if d.cfg.ContactsPath == "" {
		http.Error(w, "no contacts file configured", http.StatusInternalServerError)
		return
	}
	if err := contacts.Add(d.cfg.ContactsPath, c, own); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, contacts.ErrExists) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	d.mu.Lock()
	d.state.Contacts = d.contacts()
	d.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (d *Dashboard) handleRemoveContact(w http.ResponseWriter, r *http.Request) {
	if err := contacts.Remove(d.cfg.ContactsPath, r.URL.Query().Get("code")); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	d.mu.Lock()
	d.state.Contacts = d.contacts()
	d.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// handleShare seals one of your stubs for a contact and returns the .ysend
// file for you to send them. They need a node in this network to download it.
func (d *Dashboard) handleShare(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Stub string `json:"stub"`
		To   string `json:"to"` // the contact's sharing code
		Note string `json:"note"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if d.cfg.Identity == nil {
		http.Error(w, "this dashboard has no sharing identity", http.StatusForbidden)
		return
	}
	d.mu.Lock()
	known := false
	for _, f := range d.state.Files {
		known = known || (f.Stub == req.Stub && !f.Test)
	}
	to := ""
	for _, c := range d.state.Contacts {
		if c.Code == req.To {
			to = c.Name
		}
	}
	d.mu.Unlock()
	if !known {
		http.Error(w, "unknown stub", http.StatusNotFound)
		return
	}
	if to == "" {
		http.Error(w, "add them as a contact first", http.StatusBadRequest)
		return
	}
	m, err := files.ReadStub(req.Stub)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	m.SharedBy = nil // passing on something you were sent: you are the sender now
	stub, err := json.Marshal(m)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	sealed, err := d.cfg.Identity.Seal(req.To, stub, d.me(), strings.TrimSpace(req.Note))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d.event("ok", fmt.Sprintf("sealed %s for %s; send them the .ysend file", m.FileName, to))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.FileName + share.Ext}))
	w.Write(sealed)
}

// handleAddNode adds a node to peers.json from the output of "yggstore id"
// on that machine. syncLists then sends every node the new list.
func (d *Dashboard) handleAddNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text string `json:"text"`
		Host string `json:"host"`
		Slow bool   `json:"slow"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	p, err := parseNodeEntry(req.Text)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p.Host, p.Slow = strings.TrimSpace(req.Host), req.Slow
	d.mu.Lock()
	admin := d.state.AdminEntry != ""
	d.mu.Unlock()
	if !admin {
		http.Error(w, "this node is not marked \"admin\": true in peers.json, so it cannot add nodes", http.StatusForbidden)
		return
	}
	list, err := peers.Load(d.cfg.PeersPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	list = append(list, p)
	if err := peers.Validate(list); err != nil {
		http.Error(w, "a node with that name or address is already in the list", http.StatusConflict)
		return
	}
	if err := peers.Write(d.cfg.PeersPath, list); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	d.event("ok", fmt.Sprintf("added node %s (%s); every node gets the new list as soon as it answers", p.Name, p.Addr))
	select {
	case d.wake <- struct{}{}:
	default:
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleLeaving marks a node as about to go down, or back to staying. The
// list reaches every node, and through them every member's dashboard, whose
// repair then moves its own files' shards off the node while it answers.
func (d *Dashboard) handleLeaving(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		Leaving bool   `json:"leaving"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	admin, kick := d.state.AdminEntry != "", d.repair
	d.mu.Unlock()
	if !admin {
		http.Error(w, "this node is not marked \"admin\": true in peers.json, so it cannot change the list", http.StatusForbidden)
		return
	}
	list, err := peers.Load(d.cfg.PeersPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	i := slices.IndexFunc(list, func(p peers.Peer) bool { return p.Name == req.Name })
	if i < 0 {
		http.Error(w, "no node called "+req.Name, http.StatusNotFound)
		return
	}
	if list[i].Admin && req.Leaving {
		http.Error(w, "an admin node can't be marked leaving: it keeps the list", http.StatusConflict)
		return
	}
	if list[i].Leaving != req.Leaving {
		list[i].Leaving = req.Leaving
		if err := peers.Write(d.cfg.PeersPath, list); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if req.Leaving {
			d.event("info", fmt.Sprintf("%s marked leaving: nothing new goes to it, and its shards are being moved off", req.Name))
		} else {
			d.event("info", fmt.Sprintf("%s is staying: it takes new shards again", req.Name))
		}
	}
	if kick != nil {
		kick()
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRepairNow starts a repair pass now, as the safety panel's Repair
// now button asks: items one machine from being lost are rebuilt in it.
func (d *Dashboard) handleRepairNow(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	kick := d.repair
	d.mu.Unlock()
	if kick == nil {
		http.Error(w, "repair isn't running on this dashboard", http.StatusServiceUnavailable)
		return
	}
	kick()
	d.event("info", "repair: started a pass now, as asked")
	w.WriteHeader(http.StatusNoContent)
}

// handleRemoveNode takes a node off the list for good (admin dashboards),
// for when its disk or drive has gone and it won't be back. A drive pulled
// without warning leaves its node down but still on the list, since a node
// that merely goes down is kept (it may be a knocked drive that comes
// back); this is how an admin says it is gone. The new list reaches every
// node, and repair rebuilds the node's shards on the others at once: a node
// that has left the peer list is rebuilt without the usual day's wait. The
// button for it shows only on a node that is down; the admin node, which
// keeps the list, can't be removed.
func (d *Dashboard) handleRemoveNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	admin, kick := d.state.AdminEntry != "", d.repair
	d.mu.Unlock()
	if !admin {
		http.Error(w, "this node is not marked \"admin\": true in peers.json, so it cannot change the list", http.StatusForbidden)
		return
	}
	list, err := peers.Load(d.cfg.PeersPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	i := slices.IndexFunc(list, func(p peers.Peer) bool { return p.Name == req.Name })
	if i < 0 {
		http.Error(w, "no node called "+req.Name, http.StatusNotFound)
		return
	}
	if list[i].Admin {
		http.Error(w, "the admin node keeps the list and can't be removed from it", http.StatusConflict)
		return
	}
	list = slices.Delete(list, i, i+1)
	if err := peers.Write(d.cfg.PeersPath, list); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	d.event("info", fmt.Sprintf("%s removed from the list; its shards are being rebuilt on the other nodes", req.Name))
	if kick != nil {
		kick()
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleOwner sets who owns a box (admin dashboards). A box has one owner:
// every node at the machine's address gets it, and their storage counts
// towards that person.
func (d *Dashboard) handleOwner(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Owner string `json:"owner"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	owner := strings.TrimSpace(req.Owner)
	if owner == "" || len(owner) > 64 || strings.ContainsAny(owner, "\n\r\t") {
		http.Error(w, "an owner is a person's name, up to 64 characters", http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	admin := d.state.AdminEntry != ""
	d.mu.Unlock()
	if !admin {
		http.Error(w, "this node is not marked \"admin\": true in peers.json, so it cannot change the list", http.StatusForbidden)
		return
	}
	d.namesMu.Lock()
	defer d.namesMu.Unlock()
	list, err := peers.Load(d.cfg.PeersPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	i := slices.IndexFunc(list, func(p peers.Peer) bool { return p.Name == req.Name })
	if i < 0 {
		http.Error(w, "no node called "+req.Name, http.StatusNotFound)
		return
	}
	ip, changed := list[i].IP(), false
	for j := range list {
		if list[j].IP() == ip && list[j].Owner != owner {
			list[j].Owner, changed = owner, true
		}
	}
	if changed {
		if err := peers.Write(d.cfg.PeersPath, list); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		d.event("info", fmt.Sprintf("%s's box belongs to %s now", req.Name, owner))
		d.poke()
	}
	w.WriteHeader(http.StatusNoContent)
}

// leftAfter is how long a node marked leaving has to have been down before
// the admin's dashboard takes it off the list.
const leftAfter = 24 * time.Hour

// dropLeft takes nodes off the list that were marked leaving, have been down
// for leftAfter, and hold none of this dashboard's files (repair has moved
// or rebuilt them all). The new list reaches the other nodes as any change
// does, and their repair treats the node as gone.
func (d *Dashboard) dropLeft(states []PeerState) {
	d.mu.Lock()
	down, kick := d.down, d.repair
	d.mu.Unlock()
	if down == nil {
		return
	}
	since := down()
	gone := map[string]time.Time{}
	for _, ps := range states {
		s := since[ps.Addr]
		if ps.Leaving && !ps.Up && !ps.Test && ps.Mine == 0 && ps.NoRoom == 0 && s != 0 && time.Since(time.Unix(s, 0)) >= leftAfter {
			gone[ps.Addr] = time.Unix(s, 0)
		}
	}
	if len(gone) == 0 {
		return
	}
	list, err := peers.Load(d.cfg.PeersPath)
	if err != nil {
		return
	}
	var keep []peers.Peer
	var left []peers.Peer
	for _, p := range list {
		if _, ok := gone[p.Addr]; ok && p.Leaving && !p.Admin {
			left = append(left, p)
		} else {
			keep = append(keep, p)
		}
	}
	if len(left) == 0 {
		return
	}
	if err := peers.Write(d.cfg.PeersPath, keep); err != nil {
		d.event("warn", "could not take nodes that left off the list: "+err.Error())
		return
	}
	if err := d.recordLeft(left, time.Now()); err != nil {
		d.event("warn", "could not keep the names of nodes that left: "+err.Error())
	}
	for _, p := range left {
		d.event("info", fmt.Sprintf("%s has left the group: it was marked leaving, has been down since %s, and none of your files are on it",
			p.Name, gone[p.Addr].Format("2 Jan 15:04")))
	}
	if kick != nil {
		kick()
	}
}

// markLeaving sets Leaving on the nodes marked so in list, counts the
// shards of this dashboard's own files still on each of them, and says how
// many repair found nowhere safe to move (noRoom, by address).
func markLeaving(states []PeerState, list []peers.Peer, files []FileState, noRoom map[string]int) {
	for i := range states {
		for _, p := range list {
			if p.Addr == states[i].Addr && p.Leaving {
				states[i].Leaving = true
			}
		}
		if !states[i].Leaving {
			continue
		}
		states[i].NoRoom = noRoom[states[i].Addr]
		for _, f := range files {
			if f.SharedBy != nil || f.Test {
				continue
			}
			for _, ch := range f.Chunks {
				for _, sh := range ch.Shards {
					if sh.Peer == states[i].Name {
						states[i].Mine++
					}
				}
			}
		}
	}
}

// parseNodeEntry reads the peers.json entry that "yggstore id" prints.
func parseNodeEntry(text string) (peers.Peer, error) {
	var p peers.Peer
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return p, errors.New(`paste what "yggstore id -name NAME" prints on the new machine`)
	}
	if err := json.Unmarshal([]byte(text[i:j+1]), &p); err != nil {
		return p, fmt.Errorf("could not read the entry: %v", err)
	}
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || strings.ContainsAny(p.Name, " /\\\"<>") {
		return p, errors.New("the node needs a short name without spaces")
	}
	if !peers.IsOverlay(p.Addr) {
		return p, errors.New("the address must be a Yggdrasil address (200::/7) with a port, as yggstore id prints it")
	}
	p.Admin = false // admins are made by editing peers.json, not from a paste
	return p, nil
}

func (d *Dashboard) probePeers(ctx context.Context, list []peers.Peer) []PeerState {
	prev := map[string]*server.Info{} // what each node said last time it answered
	d.mu.Lock()
	for _, p := range d.state.Peers {
		if p.Up && p.Info != nil {
			prev[p.Addr] = p.Info
		}
	}
	d.mu.Unlock()
	out := make([]PeerState, len(list))
	var wg sync.WaitGroup
	for i, p := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ps := PeerState{Name: p.Name, Addr: p.Addr}
			pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			start := time.Now()
			info, err := d.cfg.Client.Info(pctx, p.Addr)
			cancel()
			switch {
			case isBusy(err) && prev[p.Addr] != nil:
				// Up, but with too many requests at once: not down. Keep
				// what it said last time, so a slow box doesn't make every
				// file look degraded and start repairs.
				ps.Up, ps.Error = true, "busy"
				ps.RTTms = float64(time.Since(start).Microseconds()) / 1000
				ps.Info = prev[p.Addr]
			case err != nil:
				ps.Error = shortErr(err)
			default:
				ps.Up = true
				ps.RTTms = float64(time.Since(start).Microseconds()) / 1000
				ps.Info = &info
			}
			out[i] = ps
		}()
	}
	wg.Wait()

	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range out {
		v := -1.0
		if out[i].Up {
			v = out[i].RTTms
			d.seen[out[i].Addr] = time.Now().Unix()
		}
		h := append(d.history[out[i].Addr], v)
		if len(h) > historyLen {
			h = h[len(h)-historyLen:]
		}
		d.history[out[i].Addr] = h
		out[i].History = append([]float64(nil), h...)
		out[i].LastSeen = d.seen[out[i].Addr]
	}
	return out
}

func (d *Dashboard) scanFiles(ctx context.Context, root string, up map[string]bool, names, machines map[string]string) []FileState {
	var stubs []string
	filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		// Stubs waiting in the outbox's restore/ and delete/ folders are not
		// stored items, restored/ holds rebuilt files and websites/ sites.
		inRestore := d.cfg.Outbox != nil && filepath.Dir(path) == root &&
			(e.Name() == outbox.RestoreDir || e.Name() == outbox.DeleteDir || e.Name() == outbox.RestoredDir || e.Name() == outbox.WebsitesDir)
		if e.IsDir() && path != root && (inRestore || strings.HasPrefix(e.Name(), ".") || strings.Count(strings.TrimPrefix(path, root), string(os.PathSeparator)) > 16) {
			return filepath.SkipDir
		}
		if !e.IsDir() && strings.HasSuffix(e.Name(), files.StubExt) {
			stubs = append(stubs, path)
		}
		return nil
	})
	sort.Strings(stubs)

	sem := make(chan struct{}, 16)
	out := make([]FileState, len(stubs))
	var wg sync.WaitGroup
	for i, stub := range stubs {
		fsx := FileState{Stub: stub, Name: filepath.Base(strings.TrimSuffix(stub, files.StubExt)), ChallengesLeft: -1}
		m, err := files.ReadStub(stub)
		if err != nil {
			fsx.Status, fsx.Error = "lost", "unreadable stub: "+shortErr(err)
			fsx.Margin, fsx.Safety = -1, "lost"
			out[i] = fsx
			continue
		}
		fsx.Name, fsx.Size, fsx.Kind, fsx.FileCount = m.FileName, m.PlaintextSize, "file", m.FileCount
		fsx.SharedBy, fsx.StoredAt = m.SharedBy, m.StoredAt
		if d.cfg.Outbox != nil && root == d.cfg.Outbox.Dir() && m.SharedBy == nil {
			fsx.Versions = d.cfg.Outbox.VersionCount(m)
		}
		if m.Kind == files.KindFolder {
			fsx.Kind = "folder"
		}
		fsx.DataShards, fsx.TotalShards = m.DataShards, m.DataShards+m.ParityShards
		if chal, err := files.ReadChallenges(files.ChallengesPath(stub)); err == nil {
			left := 0
			for _, list := range chal.Shards {
				for _, c := range list {
					if !c.Used {
						left++
					}
				}
			}
			fsx.ChallengesLeft = left
		}
		fsx.Chunks = make([]ChunkState, len(m.Chunks))
		for ci, ch := range m.Chunks {
			fsx.Chunks[ci].Shards = make([]ShardState, len(ch.Shards))
			for si, ref := range ch.Shards {
				shard := &fsx.Chunks[ci].Shards[si] // backing arrays are fixed before any goroutine starts
				shard.Peer = nameFor(names, ref.Peer)
				shard.machine = machines[ref.Peer]
				if shard.machine == "" {
					shard.machine = ref.Peer
				}
				if !up[ref.Peer] {
					continue
				}
				if present, fresh := d.shards.cached(ref.Peer, ref.Hash, time.Now()); fresh {
					shard.Present = present
					continue
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					hctx, cancel := context.WithTimeout(ctx, 4*time.Second)
					ok, err := d.cfg.Client.Has(hctx, ref.Peer, ref.Hash)
					cancel()
					shard.Present = d.shards.record(ref.Peer, ref.Hash, ok, err, time.Now())
				}()
			}
		}
		out[i] = fsx
	}
	wg.Wait()

	for i := range out {
		if out[i].Error != "" {
			continue
		}
		status := "healthy"
		margin := -2 // no chunks yet
		for ci := range out[i].Chunks {
			var present []string
			for _, s := range out[i].Chunks[ci].Shards {
				if s.Present {
					present = append(present, s.machine)
				}
			}
			n := len(present)
			out[i].Chunks[ci].Reachable = n
			switch {
			case n < out[i].DataShards:
				status = "lost"
			case n < out[i].TotalShards && status == "healthy":
				status = "degraded"
			}
			if m := files.Margin(out[i].DataShards, present); margin == -2 || m < margin {
				margin = m
			}
		}
		if margin == -2 {
			margin = 0
		}
		out[i].Status, out[i].Margin = status, margin
		out[i].Safety = safety(status, margin)
	}
	return out
}

// diff turns state changes into events.
func (d *Dashboard) diff(prev, cur State) {
	if prev.GeneratedAt == 0 {
		for _, p := range cur.Peers {
			if p.Up {
				d.event("up", fmt.Sprintf("%s is up (%.0f ms)", p.Name, p.RTTms))
			} else {
				d.event("down", fmt.Sprintf("%s is down: %s", p.Name, p.Error))
			}
		}
		for _, f := range cur.Files {
			if f.Status != "healthy" {
				d.event(statusKind(f.Status), fmt.Sprintf("%s is %s", f.Name, f.Status))
			}
			if f.Safety == "edge" && f.SharedBy == nil {
				d.event("warn", fmt.Sprintf("%s is one machine from being lost; repair rebuilds it at its next pass", f.Name))
			}
		}
		return
	}
	was := map[string]PeerState{}
	for _, p := range prev.Peers {
		was[p.Addr] = p
	}
	for _, p := range cur.Peers {
		old, ok := was[p.Addr]
		switch {
		case !ok:
			d.event("info", fmt.Sprintf("%s added to peers.json", p.Name))
		case old.Up && !p.Up:
			d.event("down", fmt.Sprintf("%s went down: %s", p.Name, p.Error))
		case !old.Up && p.Up:
			d.event("up", fmt.Sprintf("%s came up (%.0f ms)", p.Name, p.RTTms))
		case p.Up && old.Info != nil && p.Info != nil && p.Info.ShardCount != old.Info.ShardCount:
			d.event("info", fmt.Sprintf("%s now holds %d shards (%+d)", p.Name, p.Info.ShardCount, p.Info.ShardCount-old.Info.ShardCount))
		}
	}
	wasFile, wasSafety := map[string]string{}, map[string]string{}
	for _, f := range prev.Files {
		wasFile[f.Stub] = f.Status
		wasSafety[f.Stub] = f.Safety
	}
	for _, f := range cur.Files {
		old, ok := wasFile[f.Stub]
		if !ok {
			d.event("info", fmt.Sprintf("new file %s (%d chunks)", f.Name, len(f.Chunks)))
			if f.Status != "healthy" {
				d.event(statusKind(f.Status), fmt.Sprintf("%s is %s", f.Name, f.Status))
			}
		} else if old != f.Status {
			d.event(statusKind(f.Status), fmt.Sprintf("%s: %s → %s", f.Name, old, f.Status))
		}
		if was := wasSafety[f.Stub]; f.SharedBy == nil && was != f.Safety {
			switch {
			case f.Safety == "edge":
				d.event("warn", fmt.Sprintf("%s is one machine from being lost; repair rebuilds it at its next pass", f.Name))
			case was == "edge" && f.Safety != "lost":
				d.event("ok", fmt.Sprintf("%s is no longer one machine from being lost", f.Name))
			}
		}
	}
}

// Event adds an entry to the activity log.
func (d *Dashboard) Event(kind, msg string) { d.event(kind, msg) }

func (d *Dashboard) event(kind, msg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ev := Event{Time: time.Now().Unix(), Kind: kind, Msg: msg}
	d.events = append(d.events, ev)
	if len(d.events) > maxEvents {
		d.events = d.events[len(d.events)-maxEvents:]
	}
	d.writeLog(ev)
}

func (d *Dashboard) peerNames() map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	names := map[string]string{}
	for _, p := range d.state.Peers {
		names[p.Addr] = p.Name
	}
	return names
}

func nameFor(names map[string]string, addr string) string {
	if n, ok := names[addr]; ok {
		return n
	}
	return addr
}

// safety sorts an item by how close it is to being lost (see
// FileState.Safety).
func safety(status string, margin int) string {
	switch {
	case status == "lost" || margin < 0:
		return "lost"
	case margin == 0 && status != "healthy":
		return "edge"
	case status == "healthy":
		return "full"
	}
	return "spares"
}

func statusKind(status string) string {
	switch status {
	case "healthy":
		return "ok"
	case "degraded":
		return "warn"
	}
	return "bad"
}

// shortErr trims Go's long URL-prefixed network errors to the useful tail.
func shortErr(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "deadline exceeded") || strings.Contains(s, "Client.Timeout"):
		return "no response (timed out): node offline, overlay not connected, or firewall"
	case strings.Contains(s, "connection refused"):
		return "connection refused: yggstore not running on that port"
	case strings.Contains(s, "network is unreachable") || strings.Contains(s, "no route to host"):
		return "no route: Yggdrasil not running here, or address wrong"
	case strings.Contains(s, "403"):
		return "refused: this node is not in their peers.json"
	}
	if i := strings.LastIndex(s, ": "); i >= 0 {
		return s[i+2:]
	}
	return s
}
