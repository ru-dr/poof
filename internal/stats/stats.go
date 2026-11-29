// Package stats counts how questions get routed, so the router's accuracy can be judged from real traffic.
// it keeps integers only: no question text, no ip addresses, no timestamps per request. counts reset on restart.
package stats

import (
	"context"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Counter struct {
	mu    sync.Mutex
	n     map[string]int64
	sum   map[string]float64 // running totals for Observe, so averages need no per-request history
	since time.Time
}

func New() *Counter {
	return &Counter{n: map[string]int64{}, sum: map[string]float64{}, since: time.Now()}
}

// Observe adds v to a running total and counts it, for averages such as answer time.
func (c *Counter) Observe(key string, v float64) {
	c.mu.Lock()
	c.sum[key] += v
	c.n[key+".n"]++
	c.mu.Unlock()
}

// Averages returns the mean of each observed key.
func (c *Counter) Averages() map[string]float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]float64{}
	for k, v := range c.sum {
		if n := c.n[k+".n"]; n > 0 {
			out[k] = v / float64(n)
		}
	}
	return out
}

// Add increments each key by one.
func (c *Counter) Add(keys ...string) {
	c.mu.Lock()
	for _, k := range keys {
		c.n[k]++
	}
	c.mu.Unlock()
}

// Snapshot returns a copy of every count, plus how long they have been collected.
func (c *Counter) Snapshot() (map[string]int64, time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.n), time.Since(c.since).Round(time.Second)
}

// Line is a one-line summary, sorted by key.
func (c *Counter) Line() string {
	n, up := c.Snapshot()
	var b strings.Builder
	b.WriteString("stats over " + up.String() + ":")
	for _, k := range slices.Sorted(maps.Keys(n)) {
		b.WriteString(" " + k + "=" + strconv.FormatInt(n[k], 10))
	}
	return b.String()
}

// LogEvery writes the summary to the log on a timer until ctx ends.
func (c *Counter) LogEvery(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			log.Print(c.Line())
		}
	}
}
