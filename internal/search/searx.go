// Package search talks to the private searxng instance, the only service poof reaches on a private address.
package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct {
	base string
	c    *http.Client
}

type Result struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	Published string `json:"publishedDate"`
	Thumbnail string `json:"thumbnail"`     // some engines (news) give one; used when the page has no og:image
	ImgSrc    string `json:"img_src"`       // image search results: the full image
	ThumbSrc  string `json:"thumbnail_src"` // image search results: a small copy
}

type Query struct {
	Q          string
	Categories string
	TimeRange  string
}

func New(base string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), c: &http.Client{Timeout: 6 * time.Second}}
}

// Search returns http(s) results in rank order, without duplicate pages.
func (s *Client) Search(ctx context.Context, q Query) ([]Result, error) {
	v := url.Values{"q": {q.Q}, "format": {"json"}, "safesearch": {"1"}}
	if q.Categories != "" {
		v.Set("categories", q.Categories)
	}
	if q.TimeRange != "" {
		v.Set("time_range", q.TimeRange)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/search?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err := s.c.Do(req)
	if err != nil {
		// *url.Error carries the request url, which holds the question. drop it so it can never reach a log.
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return nil, fmt.Errorf("searxng unreachable: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("searxng status %d (is the json format enabled in settings.yml?)", res.StatusCode)
	}
	var out struct {
		Results []Result `json:"results"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&out); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var keep []Result
	for _, r := range out.Results {
		u, err := url.Parse(r.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			continue
		}
		key := u.Host + u.Path
		if seen[key] {
			continue
		}
		seen[key] = true
		keep = append(keep, r)
	}
	return keep, nil
}
