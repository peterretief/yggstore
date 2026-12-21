package hub

import (
	"context"
	"net/http"
	"time"

	"github.com/peterretief/yggstore/internal/mail"
)

// SyncMail keeps each of the box's people's mailboxes in step with its log
// on the web nodes (docs/mail-anywhere.md, step 2; docs/mail-standby.md):
// what they do here (read, move, delete, send, in Outlook or webmail) goes
// to the log, and what was done elsewhere, such as on a standby while the
// box was down, comes back from it. Shared mailboxes stay on the box.
func (ps *PeopleSites) SyncMail(ctx context.Context, webNodes func(context.Context) []string, hc *http.Client, every time.Duration) {
	var nodes []string
	var found time.Time
	for {
		if found.IsZero() || time.Since(found) > 5*time.Minute || len(nodes) == 0 {
			if n := webNodes(ctx); len(n) > 0 {
				nodes, found = n, time.Now()
			}
		}
		ps.syncMailOnce(ctx, nodes, hc)
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (ps *PeopleSites) syncMailOnce(ctx context.Context, nodes []string, hc *http.Client) {
	st, err := Load(ps.cfg.StatePath)
	if err != nil {
		return
	}
	for _, p := range st.People {
		if !p.Active() || p.Shared {
			continue
		}
		box, err := ps.Mailbox(p)
		if err != nil {
			continue // logged by Step
		}
		s := &mail.Sync{Box: box, HTTP: hc, Client: ps.cfg.Client, Logf: ps.cfg.Logf,
			WebNodes: func(context.Context) []string { return append([]string(nil), nodes...) }}
		if n, err := s.Once(ctx); err != nil {
			ps.logOnce(p.Name+" (mail log)", "their mailbox's log: %v", err)
		} else {
			ps.logOnce(p.Name+" (mail log)", "")
			if n > 0 {
				ps.cfg.Logf("%s: %d change(s) to their mailbox from its log", p.Name, n)
			}
		}
		if ctx.Err() != nil {
			return
		}
	}
}
