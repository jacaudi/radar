package cache

import (
	"container/list"
	"errors"
	"sync"

	"github.com/jacaudi/radar/internal/scan"
)

// Entry is a cached render: the payload and the envelope a cache hit returns
// alongside it.
//
// Payload (and Metadata.BBox) are shared between the cache and every caller of
// Get: the cache does not copy them, and callers must not modify them. Only
// len(Payload) counts toward the byte budget.
type Entry struct {
	Payload   []byte
	Metadata  scan.Metadata
	MediaType string
	// Spans360 is the Spans360 of the sweep the payload was rendered from.
	Spans360 bool
}

type item struct {
	key   string
	entry Entry
}

// Cache is an LRU bounded by the total payload bytes and by the entry count.
// All methods are safe for concurrent use.
type Cache struct {
	maxBytes   int64
	maxEntries int

	mu        sync.Mutex
	order     *list.List // front = most recently used; values are *item
	items     map[string]*list.Element
	bytes     int64
	evictions int64
}

// New returns an empty cache. Both bounds must be at least 1.
func New(maxBytes int64, maxEntries int) (*Cache, error) {
	if maxBytes < 1 {
		return nil, errors.New("cache: maxBytes must be >= 1")
	}
	if maxEntries < 1 {
		return nil, errors.New("cache: maxEntries must be >= 1")
	}
	return &Cache{
		maxBytes:   maxBytes,
		maxEntries: maxEntries,
		order:      list.New(),
		items:      make(map[string]*list.Element),
	}, nil
}

// Get returns the entry for key and marks it most recently used.
func (c *Cache) Get(key string) (Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return Entry{}, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*item).entry, true //nolint:forcetypeassert // only *item is ever stored
}

// Set stores e under key as the most recently used entry, replacing any
// existing one, then evicts least recently used entries until both bounds hold.
// A payload larger than the whole byte budget is refused: Set does nothing, and
// an existing entry under key is left as it was.
func (c *Cache) Set(key string, e Entry) {
	size := int64(len(e.Payload))
	c.mu.Lock()
	defer c.mu.Unlock()
	if size > c.maxBytes {
		return
	}
	if el, ok := c.items[key]; ok {
		c.removeElement(el)
	}
	c.items[key] = c.order.PushFront(&item{key: key, entry: e})
	c.bytes += size

	for c.bytes > c.maxBytes || c.order.Len() > c.maxEntries {
		c.removeElement(c.order.Back())
		c.evictions++
	}
}

// Clear removes every entry. It does not count as evictions.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	clear(c.items)
	c.bytes = 0
}

// Bytes is the total payload bytes currently stored.
func (c *Cache) Bytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

// Len is the number of entries currently stored.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// Evictions is the number of entries removed to stay within the bounds since
// the cache was created. Replacing a key and Clear do not count.
func (c *Cache) Evictions() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.evictions
}

// removeElement unlinks el and its accounting. The caller holds c.mu.
func (c *Cache) removeElement(el *list.Element) {
	it := c.order.Remove(el).(*item) //nolint:forcetypeassert // only *item is ever stored
	delete(c.items, it.key)
	c.bytes -= int64(len(it.entry.Payload))
}
