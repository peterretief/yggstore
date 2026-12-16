package localstore

import (
	"sync"
	"time"
)

// sizeTTL is how long a count of the store's shards is reused. Counting walks
// every shard file: on a Pi 3 holding ~57,000 shards that is most of a CPU,
// and other nodes ask for /v1/info, and send shards, many times a minute.
const sizeTTL = 30 * time.Second

// sizeCache keeps the last count of shards and bytes. Puts in this process
// add to it; a delete forgets it, so the next caller counts again. Another
// process writing the same folder is seen within sizeTTL.
type sizeCache struct {
	mu    sync.Mutex
	at    time.Time
	count int
	bytes int64
}

// get returns the cached count, or calls walk when it is older than sizeTTL.
func (c *sizeCache) get(walk func() (int, int64, error)) (int, int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && time.Since(c.at) < sizeTTL {
		return c.count, c.bytes, nil
	}
	count, bytes, err := walk()
	if err != nil {
		return 0, 0, err
	}
	c.count, c.bytes, c.at = count, bytes, time.Now()
	return count, bytes, nil
}

// add records a shard just written.
func (c *sizeCache) add(size int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() {
		c.count++
		c.bytes += size
	}
}

// forget drops the count, so the next caller walks the folder.
func (c *sizeCache) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = time.Time{}
}
