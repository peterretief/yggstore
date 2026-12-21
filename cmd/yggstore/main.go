// yggstore: proof-of-concept sharded file storage over Yggdrasil.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/dashboard"
	"github.com/peterretief/yggstore/internal/devices"
	"github.com/peterretief/yggstore/internal/files"
	"github.com/peterretief/yggstore/internal/groupca"
	"github.com/peterretief/yggstore/internal/invite"
	"github.com/peterretief/yggstore/internal/light"
	"github.com/peterretief/yggstore/internal/localstore"
	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/mailbridge"
	"github.com/peterretief/yggstore/internal/maillog"
	"github.com/peterretief/yggstore/internal/member"
	"github.com/peterretief/yggstore/internal/mesh"
	"github.com/peterretief/yggstore/internal/msg"
	"github.com/peterretief/yggstore/internal/outbox"
	"github.com/peterretief/yggstore/internal/peers"
	"github.com/peterretief/yggstore/internal/repair"
	"github.com/peterretief/yggstore/internal/server"
	"github.com/peterretief/yggstore/internal/share"
	"github.com/peterretief/yggstore/internal/site"
	"github.com/peterretief/yggstore/internal/transport"
	"github.com/peterretief/yggstore/internal/workhere"
	"github.com/peterretief/yggstore/internal/yggnet"
)

const usage = `yggstore: sharded, encrypted file storage over Yggdrasil

  yggstore join    [-name NODE] [-me NAME] [-quota GB] [-service] INVITE
                                                           join a group with an invite from its dashboard
  yggstore id      [-transport ygg|loopback] [-port 7400]   print this node's ID and peers.json entry
  yggstore serve   -peers peers.json [-data DIR] [-port 7400] [-name NAME] [-quota GB] [-transport ygg|builtin]
  yggstore status  -peers peers.json                       show which peers answer
  yggstore screen  [-peers peers.json] [-once]              the box's status on its own screen, with restart and shut down
  sudo yggstore admin                                       the box's admin on its own screen, after logging in on it
  yggstore put     -peers peers.json FILE                  shard FILE, write FILE.ystub
  yggstore get     [-o OUT] FILE.ystub                     rebuild the file from its stub
  yggstore verify  FILE.ystub                              challenge every shard holder
  yggstore rm      FILE.ystub                              delete the item from all nodes, then its stub
  yggstore history FILE.ystub | -folder PATH -at DATE      older versions; restore one, or a folder as it was
  yggstore dashboard -peers peers.json [-stubs DIR | -outfiles DIR [-keep]] [-listen 127.0.0.1:7480]
                   [-test-peers FILE -test-stubs DIR]   also show a test cluster, separately
                   [-remote]                            also open it to your devices (see devices)
                                                           live status page; with -outfiles it also
                                                           runs the outbox watcher (see watch)
  yggstore devices [add ADDR NAME | remove ADDR|NAME]      devices that may open your dashboard (see docs/remote-dashboard.md)
  yggstore login invite | keys | forget ID                a passkey for the group login at my. (docs/login.md)
  yggstore mcp                                            read-only tools for an AI assistant, over stdin and stdout
  yggstore hub     [-listen :7490] [-users DIR] [-service] | off|on|pause|resume|users|remove NAME
                                                           LAN devices sync files with this box through
                                                           Syncthing, which stores them (see docs/hub.md)
  yggstore msg     send|pub|sub|unsub|read|status ...      message other nodes (see docs/messaging.md)
  yggstore site    publish|list|versions|rollback|announce|remove|status ...
                                                           host static websites on the group (see docs/sites.md)
  yggstore mail    address|token|list|read|send ...        the group's email (see docs/mail.md)
  yggstore repair  [-after 24h] [-outfiles DIR]            rebuild shards of nodes down that long (see docs/repair.md)
  yggstore leases  [-days 90]                              on a node: how long since its shards were last wanted (see docs/leases.md)
  yggstore mesh    [set NODE URI... | public URI...]       Yggdrasil links between members (see docs/mesh.md)
  yggstore gateway serve|customer|report ...               S3 service for paying customers (see docs/gateway.md)
  yggstore watch   -peers peers.json -dir DIR [-keep]      shard anything put in DIR/files/ (replacing it
                                                           with a .ystub); restore stubs dropped into
                                                           DIR/restore/ into DIR/restored/
  yggstore version                                         which version this is
`

// version is set by release builds (-ldflags "-X main.version=v1.2.3").
var version = "dev"

// localAppsPath is where a machine keeps where its sites' local paths go.
func localAppsPath() string { return filepath.Join(yggstoreHome(), "local-apps.json") }

// versionString is the release, or for other builds the commit they were
// built from, if Go recorded it.
func versionString() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		rev, dirty := "", false
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if len(rev) >= 12 {
			rev = rev[:12]
			if dirty {
				rev += "+changes"
			}
			return "dev (" + rev + ")"
		}
	}
	return version
}

// defaultYggPeers are public Yggdrasil peers put in invites, so a newcomer
// has somewhere to connect.
const defaultYggPeers = "tls://91.98.161.68:9001?key=0e638944bfd6b277fa5e0dddbeb4444778eea8bece63a9862c661797022a8f05,tls://37.205.14.171:993?key=0009e16b9e3afe7b13c3612560410434d3dfc70c8a8a0a63e51e0470cb8124f6,tls://5.252.118.13:443"

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

const peersHelp = " (default: $YGGSTORE_PEERS, else ./peers.json, else ~/.yggstore/peers.json as join makes it, else /etc/yggstore/peers.json)"

// defaultPeers finds the peer list when -peers is not given, so commands
// work from any directory: the one join made, or a system-wide copy.
func defaultPeers() string {
	if p := os.Getenv("YGGSTORE_PEERS"); p != "" {
		return p
	}
	for _, p := range []string{"peers.json", filepath.Join(yggstoreHome(), "peers.json"), "/etc/yggstore/peers.json"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "peers.json"
}

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	startProfiling()
	// Requests to other nodes go over whichever Yggdrasil this machine has.
	yggnet.Install()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "id":
		err = cmdID(args)
	case "serve":
		err = cmdServe(ctx, args)
	case "status":
		err = cmdStatus(ctx, args)
	case "put":
		err = cmdPut(ctx, args)
	case "get":
		err = cmdGet(ctx, args)
	case "verify":
		err = cmdVerify(ctx, args)
	case "rm":
		err = cmdRm(ctx, args)
	case "dashboard":
		err = cmdDashboard(ctx, args)
	case "watch":
		err = cmdWatch(ctx, args)
	case "join":
		err = cmdJoin(ctx, args)
	case "gateway":
		err = cmdGateway(ctx, args)
	case "msg":
		err = cmdMsg(ctx, args)
	case "site":
		err = cmdSite(ctx, args)
	case "mesh":
		err = cmdMesh(ctx, args)
	case "devices":
		err = cmdDevices(args)
	case "login":
		err = cmdLogin(ctx, args)
	case "mcp":
		err = cmdMCP(ctx, args)
	case "hub":
		err = cmdHub(ctx, args)
	case "mail":
		err = cmdMail(ctx, args)
	case "ca":
		err = cmdCA(args)
	case "app":
		err = cmdApp(args)
	case "repair":
		err = cmdRepair(ctx, args)
	case "leases":
		err = cmdLeases(ctx, args)
	case "history":
		err = cmdHistory(ctx, args)
	case "screen":
		err = cmdScreen(ctx, args)
	case "admin":
		err = cmdAdmin(ctx, args)
	case "version", "-version", "--version":
		fmt.Println("yggstore", versionString())
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatalf("yggstore %s: %v", cmd, err)
	}
}

func cmdID(args []string) error {
	fs := flag.NewFlagSet("id", flag.ExitOnError)
	tname := fs.String("transport", "ygg", "ygg or loopback")
	port := fs.Int("port", 7400, "shard server port")
	name := fs.String("name", hostname(), "node name")
	fs.Parse(args)
	t, err := transport.ByName(*tname)
	if err != nil {
		return err
	}
	ip, err := t.LocalIP()
	if err != nil {
		return err
	}
	fmt.Printf("node ID: %s\n", ip)
	fmt.Printf("peers.json entry: {\"name\": %q, \"addr\": %q}\n", *name, net.JoinHostPort(ip.String(), strconv.Itoa(*port)))
	return nil
}

func cmdServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	tname := fs.String("transport", "ygg", "ygg (the Yggdrasil daemon), builtin (Yggdrasil inside yggstore: no daemon, TUN or root; see docs/builtin.md), or loopback")
	port := fs.Int("port", 7400, "shard server port")
	dataDir := fs.String("data", defaultDataDir(), "where this node keeps other peers' shards")
	peersPath := fs.String("peers", defaultPeers(), "allow-list of peers"+peersHelp)
	name := fs.String("name", hostname(), "node name")
	quotaGB := fs.Float64("quota", 10, "storage quota in GB (0 = unlimited)")
	invites := fs.String("invites", filepath.Join(yggstoreHome(), "invites.json"), "invites made on this machine's dashboard (admin nodes only)")
	contactsPath := fs.String("contacts", filepath.Join(yggstoreHome(), "contacts.json"), "where people who join are added as contacts")
	keyPath := fs.String("sharing-key", filepath.Join(yggstoreHome(), "sharing.key"), "your sharing key")
	msgAPI := fs.String("msg-api", "127.0.0.1:7401", `local messaging API for programs on this machine ("" for none)`)
	msgToken := fs.String("msg-token", filepath.Join(yggstoreHome(), "msg.token"), "token file for the local messaging API")
	customers := fs.Bool("customers", false, "also hold paying customers' files, stored through the group's gateway (it earns you credit)")
	webAddr := fs.String("web", "", `serve the group's websites on this address, e.g. 127.0.0.1:8480 ("" for none; see docs/sites.md)`)
	webTunnel := fs.String("web-tunnel", "", "a Cloudflare Tunnel token file: run its connector while this web node serves (see docs/sites.md)")
	cloudflared := fs.String("cloudflared", "cloudflared", "the cloudflared program, for -web-tunnel")
	mailIn := fs.String("mail-in", "", "take the group's email from the mail Worker; the file holds its token (needs -web; see docs/mail.md)")
	mailbox := fs.String("mailbox", filepath.Join(yggstoreHome(), "mail"), `where your email is collected ("" for none; see docs/mail.md)`)
	appsDir := fs.String("apps", filepath.Join(yggstoreHome(), "apps"), `apps on this machine with an address of their own (see yggstore app; "" for none)`)
	mailOut := fs.String("mail-out", "", "send members' email through the SMTP relay in this file (see docs/mail.md)")
	yggAdmin := fs.String("ygg-admin", "auto", `Yggdrasil's admin socket, for linking to other members ("none" to leave Yggdrasil's links alone)`)
	noPublic := fs.Bool("no-public-peers", false, "don't link to the group's public Yggdrasil peers (ygg_peers): for a node that reaches the group through other members, so it doesn't carry the public network's traffic")
	yggKey := fs.String("ygg-key", filepath.Join(yggstoreHome(), "ygg.key"), "builtin: the node's Yggdrasil key, made if missing (a yggdrasil.conf works too, keeping that machine's address)")
	yggPeers := fs.String("ygg-peers", defaultYggPeers, "builtin: comma-separated Yggdrasil peers to link to")
	yggListen := fs.String("ygg-listen", "", "builtin: comma-separated URIs to take Yggdrasil links on, e.g. tls://0.0.0.0:9001")
	yggLAN := fs.Bool("ygg-lan", true, "builtin: find and link to Yggdrasil nodes on the local network")
	yggProxy := fs.String("ygg-proxy", yggnet.ProxyAddr(), `builtin: where the dashboard and commands on this machine reach other nodes through this one ("" for none)`)
	fs.Parse(args)

	t, err := transport.ByName(*tname)
	if err != nil {
		return err
	}
	builtin := *tname == "builtin" || *tname == "embedded"
	var ip net.IP
	var node *yggnet.Node
	if builtin {
		if node, err = startBuiltin(*yggKey, *yggPeers, *yggListen, *yggLAN, *port); err != nil {
			return err
		}
		defer node.Close()
		ip = node.Addr()
		if *yggProxy != "" {
			proxy := &http.Server{Addr: *yggProxy, Handler: node.Proxy(), ReadHeaderTimeout: 10 * time.Second}
			go func() {
				<-ctx.Done()
				proxy.Close()
			}()
			go func() {
				if err := proxy.ListenAndServe(); err != nil && err != http.ErrServerClosed {
					log.Printf("the dashboard and commands on this machine can't reach the group: %v", err)
				}
			}()
		}
	} else if ip, err = t.LocalIP(); err != nil {
		return err
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	// An admin node can push a newer list; it is kept next to the shards.
	// One pushed before this node's yggstore copied pushes over the list it
	// starts with is copied now, where the node may write that file.
	pushed := filepath.Join(*dataDir, "peers.pushed.json")
	peers.Follow(*peersPath, pushed)
	live, err := peers.NewLive(*peersPath, pushed, ip.String())
	if err != nil {
		return err
	}
	go live.Watch(ctx, 10*time.Second, log.Printf)

	engine, err := msg.Open(filepath.Join(*dataDir, "msg"), ip.String(), live.List, msg.NewClient(), log.Printf)
	if err != nil {
		return fmt.Errorf("messaging: %w", err)
	}
	go engine.Run(ctx)
	// The local API is only for programs on this machine; a node without a
	// home folder (a service user on a storage box) still serves without it.
	token := ""
	if *msgAPI != "" {
		if token, err = msg.LoadOrCreateToken(*msgToken); err != nil {
			log.Printf("local messaging API not started: no token file (%v); give -msg-token a writable path to use it", err)
		}
	}
	if token != "" {
		local := &http.Server{Addr: *msgAPI, Handler: engine.LocalHandler(token), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			local.Close()
		}()
		go func() {
			if err := local.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("local messaging API not available on %s: %v", *msgAPI, err)
			}
		}()
	}

	var meshStatus func() mesh.Status
	var ygg mesh.Yggdrasil
	switch {
	case builtin:
		ygg = mesh.Builtin{Node: node}
	case *yggAdmin != "none" && *tname == "ygg":
		ygg = mesh.Find(*yggAdmin)
	}
	if ygg != nil {
		m := mesh.New(ygg, ip.String(), live.List, filepath.Join(*dataDir, "mesh.json"), log.Printf)
		m.NoPublic = *noPublic
		go m.Run(ctx, time.Minute)
		meshStatus = m.Status
	}

	mailNode := &mail.Node{Dir: filepath.Join(*dataDir, "mail"), Self: ip.String(), Msgs: engine, Peers: live.List, Client: client.New(), Log: log.Printf}
	if *mailbox != "" {
		if err := os.MkdirAll(*mailbox, 0o700); err != nil {
			log.Printf("mail: not collecting email: %v", err)
		} else {
			mailNode.Box = *mailbox
		}
	}
	mailNode.Apps = *appsDir
	if *mailIn != "" {
		if *webAddr == "" {
			return errors.New("-mail-in needs -web")
		}
		b, err := os.ReadFile(*mailIn)
		if err != nil {
			return fmt.Errorf("-mail-in: %w", err)
		}
		if mailNode.Token = strings.TrimSpace(string(b)); len(mailNode.Token) < 32 {
			return errors.New("-mail-in: the token is too short (make one with: yggstore mail token FILE)")
		}
	}
	if err := mailNode.Start(); err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	go mailNode.Run(ctx)

	var relay *mail.Relay
	if *mailOut != "" {
		// A mistake here stops only sending, not the node.
		if relay, err = mail.LoadRelay(*mailOut); err != nil {
			log.Printf("mail: not sending members' email: -mail-out: %v", err)
			relay = nil
		} else {
			relay.Log, relay.Peers = log.Printf, live.List
			relay.InHouse, relay.Local = mailNode.DeliverInHouse, mailNode.IsLocal
			log.Printf("mail: sending members' email through %s", relay.SMTP)
		}
	}

	var webStatus func() json.RawMessage
	var work *workhere.Store
	var signin *light.Store
	var siteWeb *site.Web
	var mailLog *maillog.Store
	if *webAddr != "" {
		work = &workhere.Store{Dir: filepath.Join(*dataDir, "work"), Client: &http.Client{Timeout: 5 * time.Minute}, Log: log.Printf,
			Shards: client.New(), Online: func(ctx context.Context) ([]peers.Peer, error) { return onlinePeers(ctx, *peersPath) },
			Others: func(ctx context.Context) []string { return webNodes(ctx, client.New(), *peersPath) }}
		// Boxes have no address to send from: the group sends their
		// people's links and sign-ups, from yggstore@ its domain.
		var groupEmail func(ctx context.Context, to, subject, text string) error
		if relay != nil {
			groupEmail = func(ctx context.Context, to, subject, text string) error {
				domain := peers.GroupDomain(live.List())
				if domain == "" {
					return errors.New("the group has no domain to send from (\"domain\" on the admin's entry)")
				}
				return relay.SendOwn(ctx, mail.Draft{From: "yggstore@" + domain, Name: "yggstore", To: to, Subject: subject, Text: text})
			}
			work.Email = groupEmail
		}
		signin = &light.Store{Dir: filepath.Join(*dataDir, "light"), Peers: live.List, Client: &http.Client{Timeout: 30 * time.Second}, Log: log.Printf,
			Others: func(ctx context.Context) []string { return webNodes(ctx, client.New(), *peersPath) }, Email: groupEmail}
		mailNode.LocalCode = signin.LocalCode // box people's local addresses
		login := &light.Relay{Peers: live.List, Signin: signin, Log: log.Printf, Email: groupEmail}
		if groupEmail == nil {
			// This web node sends no mail: others send its sign-up links.
			login.Mailers = func(ctx context.Context) []string { return mailNodes(ctx, client.New(), *peersPath) }
		}
		web := &site.Web{Dir: filepath.Join(*dataDir, "web"), Msgs: engine, Peers: live.List, Client: client.New(), Log: log.Printf, Work: work,
			Light: login, Who: login.Who,
			// Sites' data: entries shared with the other web nodes.
			Self: *name, DataClient: &http.Client{Timeout: 30 * time.Second},
			Others: func(ctx context.Context) []string { return webNodes(ctx, client.New(), *peersPath) }}
		siteWeb = web
		// Mailboxes' logs, kept on every web node (package maillog).
		mailLog = &maillog.Store{Dir: filepath.Join(*dataDir, "mail-log"), Self: ip.String(),
			Others: func(ctx context.Context) []string { return webNodes(ctx, client.New(), *peersPath) },
			Member: func(ip string) bool {
				for _, p := range live.List() {
					if p.IP() == ip {
						return true
					}
				}
				return false
			},
			Client: &http.Client{Timeout: 30 * time.Second}, Logf: log.Printf}
		go mailLog.Run(ctx)
		mailNode.Record = func(ctx context.Context, box string, data []byte) error {
			_, err := mailLog.Record(ctx, box, maillog.ByWeb, data)
			return err
		}
		if mailNode.Token != "" {
			web.Mail = mailNode
		}
		web.Deliver = mailNode.Take
		// Applications to join go to the group's admins (site.ApplyPath).
		web.Apply = func(ctx context.Context, body string) error {
			sent := 0
			var last error
			for _, p := range live.List() {
				if p.Admin {
					if last = engine.Note(p.IP(), site.TypeApplication, body); last == nil {
						sent++
					}
				}
			}
			if sent == 0 {
				return fmt.Errorf("no admin took it: %v", last)
			}
			return nil
		}
		go func() {
			if err := web.Run(ctx); err != nil {
				log.Printf("web: %v", err)
			}
		}()
		ws := &http.Server{Addr: *webAddr, Handler: web, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			ws.Close()
		}()
		go func() {
			log.Printf("serving the group's websites on http://%s", *webAddr)
			if err := ws.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("web: %v", err)
			}
		}()
		if *webTunnel != "" && web.Mail == nil {
			log.Printf("WARNING: this web node has the tunnel but no -mail-in: mail the tunnel brings here is delayed until it reaches a node that takes it. Add -mail-in, as on the other web nodes (docs/mail.md).")
		}
		var tun *site.Tunnel
		if *webTunnel != "" {
			tun = &site.Tunnel{Bin: *cloudflared, TokenFile: *webTunnel, Dir: filepath.Join(*dataDir, "web"), WebAddr: *webAddr, Log: log.Printf}
			if err := tun.Check(); err != nil {
				log.Printf("tunnel: not started: %v", err)
				tun = nil
			} else {
				go tun.Run(ctx)
			}
		}
		webStatus = func() json.RawMessage {
			st := site.NodeStatus{Sites: web.Status(), MailRefused: mailNode.RefusedToday(), MailMissed: web.MailMissed()}
			if tun != nil {
				st.Tunnel = tun.State()
				st.MailOff = web.Mail == nil
			}
			b, _ := json.Marshal(st)
			return b
		}
	} else if *webTunnel != "" {
		return errors.New("-web-tunnel needs -web")
	}

	store := localstore.WithQuota(*dataDir, int64(*quotaGB*(1<<30)))
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(*port))
	// A node that publishes sites with code but isn't a web node keeps a
	// copy of their data, so it outlives the web nodes (site.Keeper).
	var siteData interface {
		Serve(http.ResponseWriter, *http.Request, string) bool
	}
	if siteWeb != nil {
		siteData = siteWeb
	} else if site.SameAddr(site.KeeperAddr(live.List(), ip.String()), addr) {
		keeper := &site.Keeper{Dir: filepath.Join(*dataDir, "site-data"), Client: &http.Client{Timeout: 30 * time.Second}, Log: log.Printf,
			WebNodes: func(ctx context.Context) []string { return webNodes(ctx, client.New(), *peersPath) }}
		go keeper.Run(ctx)
		siteData = keeper
	}
	knownWeb := newKnownWebNodes(filepath.Join(yggstoreHome(), "web-nodes.json"), *peersPath)
	// The member's side of the group login (docs/login.md, step 2).
	memberLogin := &member.Login{Path: filepath.Join(yggstoreHome(), "member-login.json"), Self: ip.String(), Peers: live.List,
		Client: client.New().HTTP, Log: log.Printf,
		WebNodes:  func(ctx context.Context) []string { return webNodes(ctx, client.New(), *peersPath) },
		IsWebNode: knownWeb.Is}
	go memberLogin.Run(ctx)
	handler := server.Handler(store, server.Options{
		Name: *name, NodeID: ip.String(), Transport: t, Peers: live, Customers: *customers, Messages: engine, Mesh: meshStatus, Web: webStatus,
		MailOut: mailOutHandler(relay), Work: workOpt(work), Light: lightOpt(signin), SiteData: siteData, Version: versionString(), Member: memberLogin,
		MailLog: mailLogOpt(mailLog),
		CA: &groupca.Service{CA: &groupca.CA{Dir: filepath.Join(yggstoreHome(), "ca")}, Peers: live.List, Logf: log.Printf,
			Public: &groupca.Public{Dir: filepath.Join(yggstoreHome(), "ca"), Logf: log.Printf,
				DNS: cloudflareDNS{filepath.Join(yggstoreHome(), "cloudflare-api.token")}}},
		LocalApp: &site.LocalRelay{Apps: site.LocalApps{Path: localAppsPath()}, Self: ip.String(), Log: log.Printf,
			IsWebNode: knownWeb.Is},
		Join: func(caller string, req invite.Request) (invite.Response, error) {
			own := ""
			if id, err := share.Load(*keyPath); err == nil {
				own = id.Code()
			}
			acc := invite.Acceptor{InvitesPath: *invites, PeersPath: *peersPath, ContactsPath: *contactsPath, OwnCode: own,
				Refresh: func() { live.Refresh() }}
			resp, err := acc.Accept(caller, req)
			if err == nil {
				log.Printf("%s joined as %s (%s)", req.Person, resp.Node, req.Addr)
			}
			return resp, err
		}})
	if builtin {
		log.Printf("%s serving shards from %s on %s (built-in Yggdrasil, %d peers in list %s, yggstore %s)", *name, *dataDir, addr, len(live.List()), live.Hash(), versionString())
		return node.Serve(ctx, handler)
	}
	if *tname == "ygg" {
		// HTTP/3 on UDP too, for members with the built-in Yggdrasil.
		go func() {
			if err := yggnet.ServeSystem(ctx, ip, *port, handler); err != nil {
				log.Printf("not answering HTTP/3 (members with the built-in Yggdrasil can't reach this node): %v", err)
			}
		}()
	}
	srv := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("%s serving shards from %s on %s (%s, %d peers in list %s, yggstore %s)", *name, *dataDir, addr, t.Name(), len(live.List()), live.Hash(), versionString())
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func cmdStatus(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	peersPath := fs.String("peers", defaultPeers(), "peer list"+peersHelp)
	fs.Parse(args)
	list, err := peers.Load(*peersPath)
	if err != nil {
		return err
	}
	c := client.New()
	for _, p := range list {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		start := time.Now()
		info, err := c.Info(pctx, p.Addr)
		cancel()
		if err != nil {
			fmt.Printf("DOWN  %-12s %s  (%v)\n", p.Name, p.Addr, err)
			continue
		}
		fmt.Printf("UP    %-12s %s  %4dms  used %s / quota %s\n", p.Name, p.Addr,
			time.Since(start).Milliseconds(), size(info.UsedBytes), size(info.QuotaBytes))
	}
	return nil
}

func cmdPut(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("put", flag.ExitOnError)
	peersPath := fs.String("peers", defaultPeers(), "peer list"+peersHelp)
	chunkMB := fs.Int("chunk", 4, "chunk size in MiB")
	nChal := fs.Int("challenges", 20, "precomputed challenges per shard")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("need exactly one FILE")
	}
	path := fs.Arg(0)
	stub := path + files.StubExt
	if _, err := os.Stat(stub); err == nil {
		return fmt.Errorf("%s already exists", stub)
	}
	list, err := peers.Load(*peersPath)
	if err != nil {
		return err
	}
	c := client.New()
	online := peers.Online(ctx, list, func(ctx context.Context, p peers.Peer) error {
		_, err := c.Info(ctx, p.Addr)
		return err
	})
	log.Printf("%d of %d peers online", len(online), len(list))
	m, chal, err := files.Put(ctx, c, path, online, files.PutOptions{
		ChunkSize: *chunkMB << 20, Challenges: *nChal, Log: log.Printf})
	if err != nil {
		return err
	}
	if err := files.WriteJSON(stub, m); err != nil {
		return err
	}
	if err := files.WriteJSON(files.ChallengesPath(stub), chal); err != nil {
		return err
	}
	log.Printf("stored %s (%s, %d chunks) -> %s", filepath.Base(path), size(int64(m.PlaintextSize)), len(m.Chunks), stub)
	log.Printf("the stub contains the decryption key: anyone with it and peer access can read the file")
	return nil
}

func cmdGet(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("get", flag.ExitOnError)
	out := fs.String("o", "", "output path for a file, or parent directory for a folder (default: current dir)")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("need exactly one FILE.ystub")
	}
	m, err := files.ReadStub(fs.Arg(0))
	if err != nil {
		return err
	}
	if m.Kind == files.KindFolder {
		parent := *out
		if parent == "" {
			parent = "."
		}
		target, err := files.Restore(ctx, client.New(), m, parent, log.Printf)
		if err != nil {
			return err
		}
		if abs, err := filepath.Abs(target); err == nil {
			target = abs
		}
		log.Printf("restored folder %s (%d files)", target, m.FileCount)
		return nil
	}
	dest := *out
	if dest == "" {
		dest = m.FileName
	}
	f, err := os.OpenFile(dest+".partial", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if err := files.Get(ctx, client.New(), m, f, log.Printf); err != nil {
		f.Close()
		os.Remove(dest + ".partial")
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(dest+".partial", dest); err != nil {
		return err
	}
	if abs, err := filepath.Abs(dest); err == nil {
		dest = abs
	}
	log.Printf("restored %s (%s)", dest, size(int64(m.PlaintextSize)))
	return nil
}

func cmdVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("need exactly one FILE.ystub")
	}
	stub := fs.Arg(0)
	m, err := files.ReadStub(stub)
	if err != nil {
		return err
	}
	chal, err := files.ReadChallenges(files.ChallengesPath(stub))
	if err != nil {
		return fmt.Errorf("challenges file (only the uploader has it): %w", err)
	}
	results := files.Verify(ctx, client.New(), m, &chal)
	if err := files.WriteJSON(files.ChallengesPath(stub), chal); err != nil {
		return err
	}
	failed := 0
	for _, r := range results {
		status := "ok  "
		detail := ""
		if r.Err != nil {
			status, detail = "FAIL", "  "+r.Err.Error()
			failed++
		}
		fmt.Printf("%s chunk %d shard %d  %s  %s%s\n", status, r.Chunk, r.Index, r.Peer, r.Hash[:12], detail)
	}
	fmt.Printf("%d/%d shards passed\n", len(results)-failed, len(results))
	if failed > 0 {
		os.Exit(1)
	}
	return nil
}

func cmdRm(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("rm", flag.ExitOnError)
	fs.Parse(args)
	if fs.NArg() != 1 {
		return fmt.Errorf("need exactly one FILE.ystub")
	}
	if dir := outboxOf(fs.Arg(0)); dir != "" {
		// In an outbox, older versions go too.
		w := outbox.New(outbox.Config{Dir: dir, Client: client.New(), Event: printEvent})
		return w.DeleteStub(ctx, fs.Arg(0))
	}
	m, res, err := files.DeleteStub(ctx, client.New(), fs.Arg(0))
	if err != nil {
		if res.Deleted+len(res.Failed) > 0 {
			return fmt.Errorf("%w\nthe stub is kept; run rm again when those nodes are back", err)
		}
		return err
	}
	log.Printf("deleted %s: %d shards, stub and challenges removed", m.FileName, res.Deleted)
	return nil
}

func cmdDashboard(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dashboard", flag.ExitOnError)
	peersPath := fs.String("peers", defaultPeers(), "peer list"+peersHelp)
	stubDir := fs.String("stubs", ".", "directory searched for .ystub files")
	outfiles := fs.String("outfiles", "", "outbox folder to watch (also used as -stubs)")
	keep := fs.Bool("keep", false, "with -outfiles: keep originals after a verified upload")
	listen := fs.String("listen", "127.0.0.1:7480", "address for the dashboard page")
	remote := fs.Bool("remote", false, "also open the dashboard to your own devices over Yggdrasil (see yggstore devices), and send the LAN there")
	sitePort := fs.Int("site-port", 8480, "show this box's own website on its Yggdrasil address at this port (0 for none)")
	hubStatePath := fs.String("hub-state", hubState(), "on a box: its hub's state file, to manage the people on it")
	hubPeople := fs.String("hub-dir", hubDir(), "on a box: where the hub keeps people's folders (DIR/users)")
	devicesPath := fs.String("devices", filepath.Join(yggstoreHome(), "devices.json"), "with -remote: the devices allowed in")
	tname := fs.String("transport", "ygg", "ygg or loopback (only used to show this node's ID)")
	interval := fs.Duration("interval", 3*time.Second, "how often to poll peers and files")
	testPeers := fs.String("test-peers", "", "optional test cluster peer list, shown separately")
	testStubs := fs.String("test-stubs", "", "optional folder of test cluster stubs")
	keyPath := fs.String("sharing-key", filepath.Join(yggstoreHome(), "sharing.key"), "your private sharing key (created if missing)")
	contactsPath := fs.String("contacts", filepath.Join(yggstoreHome(), "contacts.json"), "people you share with")
	me := fs.String("me", userName(), "your name, as people you share with see it")
	group := fs.String("group", userName()+"'s group", "the group's name, shown in invites")
	invites := fs.String("invites", filepath.Join(yggstoreHome(), "invites.json"), "invites you make (admins only)")
	yggPeers := fs.String("ygg-peers", defaultYggPeers, "comma-separated Yggdrasil peers newcomers can connect through")
	msgAPI := fs.String("msg-api", "127.0.0.1:7401", "this machine's node's local messaging API")
	msgToken := fs.String("msg-token", filepath.Join(yggstoreHome(), "msg.token"), "the node's messaging token file")
	mailbox := fs.String("mailbox", filepath.Join(yggstoreHome(), "mail"), "where this machine's node collects your email")
	repairAfter := fs.Duration("repair-after", repair.DefaultGrace, "rebuild shards held by a node down this long on nodes that are up (0 = never)")
	pushed := fs.String("pushed", "", "the member list the admin pushed to this machine's node, taken over -peers when newer (default: shards/peers.pushed.json next to -peers)")
	imapAddr := fs.String("imap", mailbridge.DefaultIMAP, `mail bridge: IMAP for your mail program, on this machine ("" for none; see docs/mail.md)`)
	smtpAddr := fs.String("smtp", mailbridge.DefaultSMTP, `mail bridge: SMTP for your mail program ("" for none)`)
	approveNames := fs.Bool("approve-names", true, "admin dashboards: give a free name someone asks for at once, and report it in your mailbox, instead of waiting under Names")
	bridgePw := fs.String("mail-bridge-password", filepath.Join(yggstoreHome(), "mail-bridge.password"), "the mail bridge's password file (made if missing)")
	awayIMAP := fs.String("mail-away-imap", "", `your mailbox for your phone, through the relay: IMAP over TLS on this machine's Yggdrasil address, such as [200:…]:1993 ("" for none; docs/mail.md)`)
	awaySMTPS := fs.String("mail-away-smtps", "", `and SMTP over TLS for sending from it ("" for none)`)
	awayRelay := fs.String("mail-relay", "", "the relay's Yggdrasil addresses (comma-separated), which pass on your phone's connections with a PROXY line")
	awayPw := fs.String("mail-away-password", filepath.Join(yggstoreHome(), "mail-away.password"), "the password your phone signs in with (made if missing)")
	fs.Parse(args)

	id, err := share.LoadOrCreate(*keyPath)
	if err != nil {
		return fmt.Errorf("sharing key: %w", err)
	}

	selfID := ""
	if t, err := transport.ByName(*tname); err == nil {
		// At boot the dashboard can start before Yggdrasil's tun device has
		// its address; with -remote, wait a while for it rather than staying
		// on 127.0.0.1 until the next restart.
		wait := time.Duration(0)
		if *remote {
			wait = time.Minute
		}
		for deadline := time.Now().Add(wait); ; time.Sleep(2 * time.Second) {
			if ip, err := t.LocalIP(); err == nil {
				selfID = ip.String()
				break
			}
			if time.Now().After(deadline) {
				break
			}
		}
	}
	if *outfiles != "" {
		*stubDir = *outfiles
	}
	absStubs, err := filepath.Abs(*stubDir)
	if err != nil {
		return err
	}
	c := client.New()
	c.HTTP.Timeout = 10 * time.Second
	cfg := dashboard.Config{HubState: *hubStatePath, HubPeople: filepath.Join(*hubPeople, "users"), PeersPath: *peersPath, StubDir: absStubs, SelfID: selfID, Interval: *interval, Client: c,
		TestPeersPath: *testPeers, Identity: id, ContactsPath: *contactsPath, Name: *me, Listen: *listen,
		InvitesPath: *invites, Group: *group, YggPeers: splitList(*yggPeers), MsgAPI: *msgAPI, MsgTokenPath: *msgToken,
		MailDir: *mailbox, NamesPath: filepath.Join(yggstoreHome(), "names.json"), ApproveNames: *approveNames, WalletDir: filepath.Join(yggstoreHome(), "ygg"),
		SitesDir: filepath.Join(yggstoreHome(), "sites"), Home: yggstoreHome(), MePath: filepath.Join(yggstoreHome(), "me.name"), Version: versionString(),
		CloudflareToken: filepath.Join(yggstoreHome(), "cloudflare-api.token"), TunnelToken: filepath.Join(yggstoreHome(), "group-sites.token"),
		MailOut: filepath.Join(yggstoreHome(), "mail-out.json"), LocalApps: localAppsPath()}
	serveAddr := *listen
	if *remote {
		_, port, err := net.SplitHostPort(*listen)
		switch {
		case err != nil:
			return fmt.Errorf("-listen %s: %w", *listen, err)
		case selfID == "":
			log.Printf("dashboard: -remote needs this machine's Yggdrasil (tun) address, and found none; answering on %s only", *listen)
		default:
			cfg.YggAddr, cfg.Devices = selfID, devices.NewWatch(*devicesPath)
			serveAddr = net.JoinHostPort("", port)
		}
	}
	if *testStubs != "" {
		if cfg.TestStubDir, err = filepath.Abs(*testStubs); err != nil {
			return err
		}
	}
	var w *outbox.Watcher
	if *outfiles != "" {
		// Uploads and restores move whole files, so they get a longer timeout.
		wc := client.New()
		wc.HTTP.Timeout = 2 * time.Minute
		w = outbox.New(outbox.Config{Dir: absStubs, PeersPath: *peersPath, Client: wc, Keep: *keep, Identity: id})
		cfg.Outbox = w
	}
	var own *site.Own
	if selfID != "" && *sitePort > 0 {
		own = &site.Own{Pub: &site.Publisher{Dir: cfg.SitesDir, Client: c}, Client: c, Dir: filepath.Join(yggstoreHome(), "own-sites")}
		cfg.OwnSites, cfg.SiteURL = own, "http://"+net.JoinHostPort(selfID, strconv.Itoa(*sitePort))+"/"
	}
	d := dashboard.New(cfg)
	go d.Run(ctx)
	// runs lists what this process does besides the page, so the log says
	// what stopping it stops (it's easy to take for "just the admin page").
	runs := []string{"repairs and lease renewals for the group's pieces"}
	if own != nil {
		own.Default = d.DefaultSite
		ssrv := &http.Server{Addr: net.JoinHostPort(selfID, strconv.Itoa(*sitePort)), Handler: own, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			ssrv.Close()
		}()
		go func() {
			log.Printf("this box's website on %s", cfg.SiteURL)
			if err := ssrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("website on Yggdrasil: %v", err)
			}
		}()
	}
	if w != nil {
		runs = append(runs, "uploads and restores for "+absStubs)
		w.SetEvent(d.Event)
		w.SetHold(d.Holding)
		go func() {
			if err := w.Run(ctx); err != nil {
				log.Printf("outbox: %v", err)
			}
		}()
	}
	if *imapAddr != "" || *smtpAddr != "" {
		startMailBridge(ctx, d, *peersPath, *bridgePw, *imapAddr, *smtpAddr, awayOpts{*awayIMAP, *awaySMTPS, *awayRelay, *awayPw})
		var on []string
		if *imapAddr != "" {
			on = append(on, "IMAP "+*imapAddr)
		}
		if *smtpAddr != "" {
			on = append(on, "SMTP "+*smtpAddr)
		}
		runs = append(runs, "the mail bridge for your mail program ("+strings.Join(on, ", ")+")")
	}
	startMailSync(ctx, d, *peersPath)
	if own != nil {
		runs = append(runs, "this box's website on "+cfg.SiteURL)
	}
	{
		history := ""
		if w != nil {
			history = w.HistoryDir()
		}
		r := newRepairer(*peersPath, *repairAfter, absStubs, history, *mailbox, dashboard.RecoveryDir(yggstoreHome()))
		r.RenewOnly = *repairAfter <= 0 // leases are renewed either way
		r.Log = d.Event
		r.Hold = d.Holding
		d.SetRepair(r.Kick, r.NoRoom, r.DownSince)
		go r.Run(ctx, 30*time.Minute)
		if *pushed == "" {
			*pushed = filepath.Join(filepath.Dir(*peersPath), "shards", "peers.pushed.json")
		}
		go followPushed(ctx, *peersPath, *pushed, d.Event, r.Kick)
	}

	srv := &http.Server{Addr: serveAddr, Handler: d.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	log.Printf("dashboard on http://%s (peers %s, stubs %s)", *listen, *peersPath, absStubs)
	if cfg.YggAddr != "" {
		_, port, _ := net.SplitHostPort(*listen)
		log.Printf("dashboard also on http://%s for the devices in %s, and http://%s.local:%s on the LAN",
			net.JoinHostPort(cfg.YggAddr, port), *devicesPath, hostname(), port)
	}
	log.Printf("this dashboard also runs: %s. Stopping it stops these too.", strings.Join(runs, "; "))
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// followPushed keeps the dashboard's member list up with the one the admin
// pushed to this machine's node (see peers.Follow), and starts a repair
// pass when it changes: a node may have been marked leaving.
func followPushed(ctx context.Context, base, pushed string, event func(kind, msg string), kick func()) {
	last := ""
	for {
		ok, err := peers.Follow(base, pushed)
		if err != nil && err.Error() != last {
			event("warn", "the member list the admin sent can't be used: "+err.Error())
		}
		if last = ""; err != nil {
			last = err.Error()
		} else if ok {
			event("info", "using the newer member list the admin sent")
			kick()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func cmdWatch(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	peersPath := fs.String("peers", defaultPeers(), "peer list"+peersHelp)
	dir := fs.String("dir", "outfiles", "outbox folder")
	keep := fs.Bool("keep", false, "keep originals after a verified upload")
	fs.Parse(args)
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	c := client.New()
	c.HTTP.Timeout = 2 * time.Minute
	w := outbox.New(outbox.Config{Dir: abs, PeersPath: *peersPath, Client: c, Keep: *keep,
		Event: func(kind, msg string) { log.Printf("[%s] %s", kind, msg) }})
	return w.Run(ctx)
}

func hostname() string {
	h, _ := os.Hostname()
	return h
}

func defaultDataDir() string { return filepath.Join(yggstoreHome(), "shards") }

// yggstoreHome is ~/.yggstore, where a user's own yggstore files live.
func yggstoreHome() string {
	if d, err := os.UserHomeDir(); err == nil {
		return filepath.Join(d, ".yggstore")
	}
	return ".yggstore"
}

func userName() string {
	if u, err := user.Current(); err == nil {
		if u.Name != "" {
			return strings.Split(u.Name, ",")[0]
		}
		return u.Username
	}
	return hostname()
}

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// startBuiltin brings up the node's built-in Yggdrasil and sends this
// process's requests to other nodes through it.
func startBuiltin(keyPath, peerList, listen string, lan bool, port int) (*yggnet.Node, error) {
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return nil, err
	}
	key, err := yggnet.LoadKey(keyPath, true)
	if err != nil {
		return nil, fmt.Errorf("Yggdrasil key: %w", err)
	}
	node, err := yggnet.Start(yggnet.Config{Key: key, Peers: splitList(peerList), Listen: splitList(listen), Multicast: lan, Port: port, Logf: log.Printf})
	if err != nil {
		return nil, err
	}
	yggnet.Default.UseNode(node)
	return node, nil
}

// mailOutHandler keeps a nil relay a nil interface.
func mailOutHandler(r *mail.Relay) interface {
	Serve(http.ResponseWriter, *http.Request, string) bool
} {
	if r == nil {
		return nil
	}
	return r
}

// workOpt is the node's recovery records, if it is a web node: a nil
// *workhere.Store would be a non-nil interface.
func mailLogOpt(s *maillog.Store) interface {
	Serve(http.ResponseWriter, *http.Request, string) bool
} {
	if s == nil {
		return nil
	}
	return s
}

func lightOpt(s *light.Store) interface {
	Serve(http.ResponseWriter, *http.Request, string) bool
} {
	if s == nil {
		return nil
	}
	return s
}

func workOpt(w *workhere.Store) interface {
	Serve(http.ResponseWriter, *http.Request, string) bool
} {
	if w == nil {
		return nil
	}
	return w
}
