package hub

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/peterretief/yggstore/internal/localdns"
	"github.com/peterretief/yggstore/internal/peers"
)

// The box's own nameserver (docs/local-names.md): on its own network, it
// answers for the group's internal names and passes every other question
// on, so a device that uses it loses nothing.
//
//   - BOX.GROUP.internal (localbox-004.withcare.internal) is a box of the
//     group: its overlay address, and for this box its address on this
//     network too.
//   - local.N, a box's short local mail domain (peers.LocalDomain), is the
//     same box.
//
// Any other name under the group's .internal domain, or under local., is
// answered as not existing: it is never asked of the internet.

// GroupNames answers for the group's internal names, from list. self is
// this box's overlay address, lan its addresses on its own network.
func GroupNames(list []peers.Peer, self string, lan []netip.Addr) localdns.Answer {
	internal := peers.InternalDomain(list)
	return func(name string) ([]netip.Addr, bool) {
		name = strings.ToLower(strings.TrimSuffix(name, "."))
		box, underInternal := "", false
		switch {
		case internal != "" && name == internal:
			return nil, true
		case internal != "" && strings.HasSuffix(name, "."+internal):
			box, underInternal = strings.TrimSuffix(name, "."+internal), true
		case strings.HasPrefix(name, "local.") && !strings.Contains(strings.TrimPrefix(name, "local."), "."):
		default:
			return nil, false
		}
		for _, p := range list {
			if p.Gateway {
				continue
			}
			if (underInternal && strings.EqualFold(p.Name, box)) || (!underInternal && name == peers.LocalDomain(p.Name)) {
				var out []netip.Addr
				if p.IP() == self {
					out = append(out, lan...)
				}
				if a, err := netip.ParseAddr(p.IP()); err == nil {
					out = append(out, a)
				}
				return out, true
			}
		}
		return nil, true
	}
}

// KeepLocalDNS answers on port on the box's address on its own network
// until ctx ends, moving when that address changes. peersPath is read
// again every half minute, so new boxes are known without a restart.
func KeepLocalDNS(ctx context.Context, peersPath, self, port string, logf func(string, ...any)) {
	var mu sync.Mutex
	var list []peers.Peer
	var listed time.Time
	current := func() []peers.Peer {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(listed) > 30*time.Second {
			if l, err := peers.Load(peersPath); err == nil {
				list = l
			}
			listed = time.Now()
		}
		return list
	}
	var lanNow []netip.Addr
	srv := &localdns.Server{Upstream: localdns.SystemUpstream, Logf: logf,
		Answer: func(name string) ([]netip.Addr, bool) {
			mu.Lock()
			lan := lanNow
			mu.Unlock()
			return GroupNames(current(), self, lan)(name)
		}}
	var stop context.CancelFunc
	bound := ""
	for {
		addr := lanAddress()
		if addr != bound {
			if stop != nil {
				stop()
				stop = nil
			}
			bound = addr
			if addr != "" {
				a, _ := netip.ParseAddr(addr)
				mu.Lock()
				lanNow = []netip.Addr{a}
				mu.Unlock()
				sctx, cancel := context.WithCancel(ctx)
				stop = cancel
				listen := net.JoinHostPort(addr, port)
				go func() {
					logf("hub: names for this network (the group's .internal and local. names) at %s", listen)
					if err := srv.ListenAndServe(sctx, listen); err != nil && sctx.Err() == nil {
						logf("hub: names for this network at %s: %v", listen, err)
					}
				}()
			}
		}
		select {
		case <-ctx.Done():
			if stop != nil {
				stop()
			}
			return
		case <-time.After(30 * time.Second):
		}
	}
}
