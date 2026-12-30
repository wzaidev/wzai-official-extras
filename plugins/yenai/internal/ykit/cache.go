package ykit

import (
	"sync"
	"time"
)

type cacheItem struct {
	value     any
	expiresAt time.Time
	createdAt time.Time
}

// Cache is a small concurrency-safe TTL cache with a maximum entry count.
// Expired entries are removed lazily on Get/Set; when full the oldest entry
// is evicted first.
type Cache struct {
	mu    sync.Mutex
	items map[string]cacheItem
	max   int
}

// NewCache creates a TTL cache. max <= 0 defaults to 128 entries.
func NewCache(max int) *Cache {
	if max <= 0 {
		max = 128
	}
	return &Cache{items: map[string]cacheItem{}, max: max}
}

// Get returns the value for key when present and not expired.
func (c *Cache) Get(key string) (any, bool) {
	if c == nil {
		return nil, false
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	it, ok := c.items[key]
	if !ok {
		return nil, false
	}
	if now.After(it.expiresAt) {
		delete(c.items, key)
		return nil, false
	}
	return it.value, true
}

// Set stores value under key for ttl. ttl <= 0 deletes the entry.
func (c *Cache) Set(key string, value any, ttl time.Duration) {
	if c == nil || key == "" {
		return
	}
	if ttl <= 0 {
		c.Delete(key)
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.items[key]; !exists && len(c.items) >= c.max {
		c.evictLocked(now)
	}
	c.items[key] = cacheItem{value: value, expiresAt: now.Add(ttl), createdAt: now}
}

// Delete removes key.
func (c *Cache) Delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}

// Clear removes all entries.
func (c *Cache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.items = map[string]cacheItem{}
	c.mu.Unlock()
}

// Len returns the number of stored entries (including not-yet-swept expired
// ones).
func (c *Cache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

func (c *Cache) evictLocked(now time.Time) {
	// First sweep expired entries.
	for k, it := range c.items {
		if now.After(it.expiresAt) {
			delete(c.items, k)
		}
	}
	if len(c.items) < c.max {
		return
	}
	var oldestKey string
	var oldest time.Time
	first := true
	for k, it := range c.items {
		if first || it.createdAt.Before(oldest) {
			oldest = it.createdAt
			oldestKey = k
			first = false
		}
	}
	if oldestKey != "" {
		delete(c.items, oldestKey)
	}
}
