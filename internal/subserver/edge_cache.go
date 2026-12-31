package subserver

// This file holds the cache of an edge node: the last valid response per token and format.

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"net/http"
	"sync"
	"time"

	"github.com/NeciMNK/orbita/internal/protocol"
)

// Defaults of NewEdgeCache.
const (
	DefaultEdgeEntries = 20_000
	DefaultEdgeBytes   = 256 << 20
	// DefaultEdgeTTL limits how long a user who was disabled in the meantime can still get an
	// old configuration. A day covers most outages.
	DefaultEdgeTTL = 24 * time.Hour
)

// EdgeResponse is a successful subscription response. Neither field may be modified after it
// was stored or returned.
type EdgeResponse struct {
	Header   http.Header
	Body     []byte
	StoredAt time.Time // set by Put
}

// size estimates the memory that the response occupies.
func (r EdgeResponse) size() int { return len(r.Body) + headerSize(r.Header) }

// edgeKey contains the hash of the token, as a memory dump of an edge node must not reveal
// credentials that open subscriptions elsewhere.
type edgeKey struct {
	token  [sha256.Size]byte
	format protocol.SubFormat
}

type edgeItem struct {
	key      edgeKey
	response EdgeResponse
}

// EdgeCache stores responses with a lifetime. It is bounded by the number of entries and
// their size; the least recently used ones go first. It is safe for concurrent use.
type EdgeCache struct {
	maxEntries, maxBytes int
	ttl                  time.Duration
	now                  func() time.Time

	mu    sync.Mutex // guards the fields below
	bytes int
	order *list.List // of *edgeItem, most recently used first
	items map[edgeKey]*list.Element
}

// NewEdgeCache returns an empty cache. Limits below 1 select the defaults.
func NewEdgeCache(maxEntries, maxBytes int, ttl time.Duration) *EdgeCache {
	if maxEntries < 1 {
		maxEntries = DefaultEdgeEntries
	}
	if maxBytes < 1 {
		maxBytes = DefaultEdgeBytes
	}
	if ttl <= 0 {
		ttl = DefaultEdgeTTL
	}
	return &EdgeCache{
		maxEntries: maxEntries, maxBytes: maxBytes, ttl: ttl, now: time.Now,
		order: list.New(), items: make(map[edgeKey]*list.Element),
	}
}

// Put stores a copy of the response and replaces an earlier one. A response larger than the
// whole cache is ignored.
func (c *EdgeCache) Put(token string, format protocol.SubFormat, r EdgeResponse) {
	r.Header, r.Body, r.StoredAt = r.Header.Clone(), bytes.Clone(r.Body), c.now()
	if r.size() > c.maxBytes {
		return
	}
	key := edgeKey{sha256.Sum256([]byte(token)), format}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(key)
	c.items[key] = c.order.PushFront(&edgeItem{key, r})
	c.bytes += r.size()
	for len(c.items) > c.maxEntries || c.bytes > c.maxBytes {
		c.remove(c.order.Back().Value.(*edgeItem).key)
	}
}

// Get returns the stored response unless its lifetime is over.
func (c *EdgeCache) Get(token string, format protocol.SubFormat) (EdgeResponse, bool) {
	key := edgeKey{sha256.Sum256([]byte(token)), format}
	c.mu.Lock()
	defer c.mu.Unlock()
	element, ok := c.items[key]
	if !ok {
		return EdgeResponse{}, false
	}
	r := element.Value.(*edgeItem).response
	if c.now().Sub(r.StoredAt) >= c.ttl {
		c.remove(key)
		return EdgeResponse{}, false
	}
	c.order.MoveToFront(element)
	return r, true
}

// Forget removes all formats of a token, after a master has refused it.
func (c *EdgeCache) Forget(token string) {
	hash := sha256.Sum256([]byte(token))
	c.mu.Lock()
	defer c.mu.Unlock()
	for format := range contentTypes {
		c.remove(edgeKey{hash, format})
	}
}

// remove requires c.mu to be held. Unknown keys are ignored.
func (c *EdgeCache) remove(key edgeKey) {
	element, ok := c.items[key]
	if !ok {
		return
	}
	c.bytes -= element.Value.(*edgeItem).response.size()
	c.order.Remove(element)
	delete(c.items, key)
}
