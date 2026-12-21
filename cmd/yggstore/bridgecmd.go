package main

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/client"
	"github.com/peterretief/yggstore/internal/dashboard"
	"github.com/peterretief/yggstore/internal/mail"
	"github.com/peterretief/yggstore/internal/mailbridge"
	"github.com/peterretief/yggstore/internal/msg"
	"github.com/peterretief/yggstore/internal/peers"
)

// awayOpts are the dashboard's -mail-away flags (see mailaway.go).
type awayOpts struct{ imap, smtps, relay, pwPath string }

// startMailBridge serves the dashboard's mailbox to mail programs on this
// machine (see package mailbridge).
func startMailBridge(ctx context.Context, d *dashboard.Dashboard, peersPath, pwPath, imapAddr, smtpAddr string, away awayOpts) {
	box, err := d.MailBox()
	if err != nil {
		log.Printf("mail bridge: not started: %v", err)
		return
	}
	pw, err := msg.LoadOrCreateToken(pwPath)
	if err != nil {
		log.Printf("mail bridge: not started: password file: %v", err)
		return
	}
	c := client.New()
	c.HTTP.Timeout = 2 * time.Minute
	list := func() []peers.Peer {
		l, _ := peers.Load(peersPath)
		return l
	}
	newBridge := func() *mailbridge.Bridge {
		return &mailbridge.Bridge{Box: box, Log: log.Printf,
			Keep: func(ctx context.Context, raw []byte, folder string, flags []string, date time.Time) error {
				id, err := box.Keep(ctx, c, list(), raw, folder, flags, date)
				if err != nil && id != "" {
					log.Printf("mail bridge: %s: %v (will be kept here only)", id, err)
					return nil
				}
				return err
			},
			Delete: func(ctx context.Context, id string) error { return box.Delete(ctx, c, id) },
			Send: func(ctx context.Context, raw []byte, rcpts []string) error {
				return mail.Send(ctx, c, list(), raw, rcpts)
			},
		}
	}
	br := newBridge()
	br.Password = pw
	if away.imap != "" || away.smtps != "" {
		if err := startMailAway(ctx, newBridge, peersPath, away.pwPath, away.imap, away.smtps, away.relay); err != nil {
			log.Printf("mail away: not started: %v", err)
		}
	}
	for _, s := range []struct {
		addr  string
		serve func(context.Context, string) error
		what  string
	}{{imapAddr, br.ServeIMAP, "IMAP"}, {smtpAddr, br.ServeSMTP, "SMTP"}} {
		if s.addr == "" {
			continue
		}
		go func() {
			log.Printf("mail bridge: %s for mail programs on %s", s.what, s.addr)
			if err := s.serve(ctx, s.addr); err != nil {
				log.Printf("mail bridge: %s: %v", s.what, err)
			}
		}()
	}
}

// startMailSync keeps the dashboard's mailbox in step with its log on the
// web nodes (docs/mail-anywhere.md, step 2): changes made here go to the
// log, and mail the web nodes took, or changes made on the owner's other
// devices, come from it.
func startMailSync(ctx context.Context, d *dashboard.Dashboard, peersPath string) {
	box, err := d.MailBox()
	if err != nil || box.ID == nil {
		return
	}
	var mu sync.Mutex
	var nodes []string
	var at time.Time
	s := &mail.Sync{Box: box, HTTP: &http.Client{Timeout: time.Minute}, Client: client.New(), Logf: log.Printf,
		WebNodes: func(ctx context.Context) []string {
			mu.Lock()
			defer mu.Unlock()
			if at.IsZero() || time.Since(at) > 5*time.Minute {
				if found := webNodes(ctx, client.New(), peersPath); len(found) > 0 {
					nodes, at = found, time.Now()
				}
			}
			return append([]string(nil), nodes...)
		}}
	log.Printf("mail: keeping the mailbox in step with its log on the web nodes")
	go s.Run(ctx, 30*time.Second)
}
