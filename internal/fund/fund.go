// Package fund tracks the monthly goal meter. the raised amount is POOF_FUND_RAISED, or this month's income
// from open collective when POOF_OC_SLUG is set (refreshed every 30 minutes; the env value stays as fallback).
package fund

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

const ocAPI = "https://api.opencollective.com/graphql/v2"

type Fund struct {
	mu     sync.RWMutex
	goal   float64
	raised float64
	slug   string
	c      *http.Client
}

func New(goal, raised float64, slug string) *Fund {
	return &Fund{goal: goal, raised: raised, slug: slug, c: &http.Client{Timeout: 10 * time.Second}}
}

func (f *Fund) Get() (raised, goal float64) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.raised, f.goal
}

// Refresh polls open collective until ctx ends. it does nothing without a slug.
func (f *Fund) Refresh(ctx context.Context) {
	if f.slug == "" {
		return
	}
	tick := time.NewTicker(30 * time.Minute)
	defer tick.Stop()
	for {
		if v, err := f.fetchMonth(ctx); err != nil {
			log.Printf("open collective refresh failed: %v", err)
		} else {
			f.mu.Lock()
			f.raised = v
			f.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// fetchMonth asks the open collective graphql api for money received since the 1st of this month (utc).
func (f *Fund) fetchMonth(ctx context.Context) (float64, error) {
	now := time.Now().UTC()
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	body, _ := json.Marshal(map[string]any{
		"query":     `query($slug: String, $from: DateTime) { account(slug: $slug) { stats { totalAmountReceived(dateFrom: $from) { valueInCents } } } }`,
		"variables": map[string]any{"slug": f.slug, "from": from.Format(time.RFC3339)},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ocAPI, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := f.c.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	var out struct {
		Data struct {
			Account *struct {
				Stats struct {
					TotalAmountReceived struct {
						ValueInCents float64 `json:"valueInCents"`
					} `json:"totalAmountReceived"`
				} `json:"stats"`
			} `json:"account"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return 0, err
	}
	if len(out.Errors) > 0 {
		return 0, fmt.Errorf("%s", out.Errors[0].Message)
	}
	if out.Data.Account == nil {
		return 0, fmt.Errorf("collective %q not found", f.slug)
	}
	return out.Data.Account.Stats.TotalAmountReceived.ValueInCents / 100, nil
}
