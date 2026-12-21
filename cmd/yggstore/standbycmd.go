package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/hub"
	"github.com/peterretief/yggstore/internal/mailstandby"
	"github.com/peterretief/yggstore/internal/peers"
)

// runMailStandby keeps copies of other machines' mailboxes here and serves
// them through the relay (docs/mail-standby.md). Its certificate is for
// the public names given to this machine as a standby (yggstore ca public
// also NAME THIS-MACHINE).
func runMailStandby(ctx context.Context, configPath, peersPath string) error {
	cfg, err := mailstandby.Load(configPath)
	if err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(firstNonEmpty(cfg.IMAP, cfg.SMTPS))
	if err != nil || net.ParseIP(host) == nil {
		return errors.New("imap/smtps: give this machine's Yggdrasil address and a port, such as [200:…]:1993")
	}
	certs := &hub.TLS{Dir: filepath.Join(filepath.Dir(configPath), "mail-standby-tls"), PeersPath: peersPath, Self: host,
		Client: &http.Client{Timeout: 7 * time.Minute}, Logf: log.Printf}
	go certs.Keep(ctx)
	c := client.New()
	c.HTTP.Timeout = 2 * time.Minute
	s := &mailstandby.Standby{Cfg: cfg, Client: c, Logf: log.Printf,
		Peers: func() []peers.Peer {
			l, _ := peers.Load(peersPath)
			return l
		},
		WebNodes: func(ctx context.Context) []string { return webNodes(ctx, client.New(), peersPath) },
		TLS:      &tls.Config{GetCertificate: certs.GetCertificate, MinVersion: tls.VersionTLS12}}
	log.Printf("mail standby: keeping %d mailbox(es) from %s", len(cfg.Mailboxes), configPath)
	return s.Run(ctx)
}
