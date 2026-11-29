// Package cache keeps recent answers in memory only, keyed by a hash of mode + normalized question,
// so repeat questions cost nothing. entries expire after the ttl and vanish on restart.
package cache

import (
	"context"
	"crypto/sha256"
	"strings"
	"sync"
	"time"
)

type Cache[V any] struct {
	mu  sync.Mutex
	ttl time.Duration
	max int
	m   map[[32]byte]entry[V]
}

type entry[V any] struct {
	v  V
	at time.Time
}

func New[V any](ttl time.Duration, max int) *Cache[V] {
	return &Cache[V]{ttl: ttl, max: max, m: map[[32]byte]entry[V]{}}
}

// Key normalizes case and whitespace so trivially different questions share an entry.
func Key(mode, q string) string {
	return mode + "\x00" + strings.Join(strings.Fields(strings.ToLower(q)), " ")
}

func (c *Cache[V]) Get(key string) (V, bool) {
	var zero V
	if c.ttl <= 0 {
		return zero, false
	}
	h := sha256.Sum256([]byte(key))
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[h]
	if !ok || time.Since(e.at) > c.ttl {
		delete(c.m, h)
		return zero, false
	}
	return e.v, true
}

func (c *Cache[V]) Put(key string, v V) {
	if c.ttl <= 0 || c.max <= 0 {
		return
	}
	h := sha256.Sum256([]byte(key))
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.m[h]; !exists && len(c.m) >= c.max { // full: drop the oldest entry
		var oldK [32]byte
		var oldT time.Time
		for k, e := range c.m {
			if oldT.IsZero() || e.at.Before(oldT) {
				oldK, oldT = k, e.at
			}
		}
		delete(c.m, oldK)
	}
	c.m[h] = entry[V]{v: v, at: time.Now()}
}

func (c *Cache[V]) Len() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.m) }

// Sweep drops expired entries every minute, until ctx ends.
func (c *Cache[V]) Sweep(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.mu.Lock()
			for k, e := range c.m {
				if time.Since(e.at) > c.ttl {
					delete(c.m, k)
				}
			}
			c.mu.Unlock()
		}
	}
}
