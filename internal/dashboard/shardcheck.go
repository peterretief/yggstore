package dashboard

import (
	"strings"
	"sync"
	"time"
)

// How long the answer to "does this node hold this shard?" is trusted.
// The dashboard polls every few seconds; asking every node about every
// shard of every file each time is thousands of requests a poll, enough to
// keep a small box (a Pi) busy all day and answering everyone "busy".
// A shard that was there is asked about again after shardKeepFor; one that
// was missing sooner, so a finished repair shows quickly. A node that comes
// back up is asked again at once.
const (
	shardKeepFor    = 5 * time.Minute
	shardMissingFor = 30 * time.Second
	shardRetryAfter = 30 * time.Second // after a busy node or a timeout
)

type shardCheck struct {
	present bool
	known   bool      // a node answered yes or no at least once
	next    time.Time // when to ask again
}

// shardChecks remembers the last answer per node and shard.
type shardChecks struct {
	mu sync.Mutex
	m  map[string]shardCheck
}

func shardKey(peer, hash string) string { return peer + " " + hash }

// cached says what is known about a shard, and whether it is fresh enough
// to use without asking the node again.
func (s *shardChecks) cached(peer, hash string, now time.Time) (present, fresh bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.m[shardKey(peer, hash)]
	if !ok {
		return false, false
	}
	return c.present, c.known && now.Before(c.next)
}

// record keeps a node's answer. An error (busy, timed out) is no answer:
// the last known one stays, and the node is asked again a little later.
func (s *shardChecks) record(peer, hash string, present bool, err error, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]shardCheck{}
	}
	k := shardKey(peer, hash)
	if err != nil {
		c := s.m[k]
		c.next = now.Add(shardRetryAfter)
		s.m[k] = c
		return c.present
	}
	wait := shardKeepFor
	if !present {
		wait = shardMissingFor
	}
	s.m[k] = shardCheck{present: present, known: true, next: now.Add(wait)}
	return present
}

// forget drops what is known about a node's shards, as when it comes back
// up after being down.
func (s *shardChecks) forget(peer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.m {
		if strings.HasPrefix(k, peer+" ") {
			delete(s.m, k)
		}
	}
}

// isBusy says whether a node's error means it is up but has too many
// requests at once (its server answers 503 "busy").
func isBusy(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "503 ")
}
