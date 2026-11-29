// Package limit gives each visitor a budget per minute. visitors are keyed by an hmac of their ip with a key
// that only exists in memory and changes on restart, so raw addresses are never kept, not even in ram.
package limit

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

type Limiter struct {
	mu      sync.Mutex
	perMin  int
	salt    []byte
	clients map[string]*client
}

type client struct {
	lim  *rate.Limiter
	seen time.Time
}

func New(perMin int) *Limiter {
	salt := make([]byte, 32)
	_, _ = rand.Read(salt)
	return &Limiter{perMin: max(1, perMin), salt: salt, clients: map[string]*client{}}
}

// Take spends weight units. it returns how long to wait when the budget is gone, or 0 when allowed.
func (l *Limiter) Take(ip string, weight int) time.Duration {
	mac := hmac.New(sha256.New, l.salt)
	mac.Write([]byte(ip))
	key := string(mac.Sum(nil))

	now := time.Now()
	l.mu.Lock()
	c := l.clients[key]
	if c == nil {
		c = &client{lim: rate.NewLimiter(rate.Limit(float64(l.perMin)/60), l.perMin)}
		l.clients[key] = c
	}
	c.seen = now
	l.mu.Unlock()

	res := c.lim.ReserveN(now, weight)
	if !res.OK() {
		return time.Minute
	}
	if d := res.DelayFrom(now); d > 0 {
		res.CancelAt(now)
		return d
	}
	return 0
}

// Sweep forgets visitors idle for ten minutes, until ctx ends.
func (l *Limiter) Sweep(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cut := time.Now().Add(-10 * time.Minute)
			l.mu.Lock()
			for k, c := range l.clients {
				if c.seen.Before(cut) {
					delete(l.clients, k)
				}
			}
			l.mu.Unlock()
		}
	}
}

// ClientIP reads CF-Connecting-IP only when poof sits behind a cloudflare tunnel and nothing else can reach it.
func ClientIP(r *http.Request, trustCF bool) string {
	if trustCF {
		if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Daily caps the answers the whole site generates per utc day, so a traffic spike cannot run the free model
// quotas (or a card, if one is ever added) past what the community funds. 0 or less means no cap.
type Daily struct {
	mu    sync.Mutex
	max   int
	day   string
	count int
	now   func() time.Time
}

func NewDaily(max int) *Daily { return &Daily{max: max, now: time.Now} }

// Take counts one answer. it reports false once today's cap is spent.
func (d *Daily) Take() bool {
	if d == nil || d.max <= 0 {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if day := d.now().UTC().Format(time.DateOnly); day != d.day {
		d.day, d.count = day, 0
	}
	if d.count >= d.max {
		return false
	}
	d.count++
	return true
}

// Used returns today's count and the cap.
func (d *Daily) Used() (int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.now().UTC().Format(time.DateOnly) != d.day {
		return 0, d.max
	}
	return d.count, d.max
}
