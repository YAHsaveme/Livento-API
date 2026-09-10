package consumer

import "sync"

const defaultDedupeWindow = 4096

type dedupeCache struct {
	mu     sync.Mutex
	limit  int
	seen   map[string]struct{}
	order  []string
	cursor int
}

func newDedupeCache(limit int) *dedupeCache {
	if limit <= 0 {
		limit = defaultDedupeWindow
	}
	return &dedupeCache{
		limit: limit,
		seen:  make(map[string]struct{}, limit),
		order: make([]string, 0, limit),
	}
}

func (c *dedupeCache) Seen(key string) bool {
	if key == "" {
		return false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.seen[key]; ok {
		return true
	}

	if len(c.order) < c.limit {
		c.order = append(c.order, key)
	} else {
		evicted := c.order[c.cursor]
		delete(c.seen, evicted)
		c.order[c.cursor] = key
		c.cursor = (c.cursor + 1) % c.limit
	}
	c.seen[key] = struct{}{}
	return false
}
