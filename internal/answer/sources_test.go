package answer

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"poof/internal/fetch"
	"poof/internal/modes"
	"poof/internal/search"
)

type stubSearch struct {
	mu    sync.Mutex
	calls []search.Query
}

func (s *stubSearch) Search(_ context.Context, q search.Query) ([]search.Result, error) {
	s.mu.Lock()
	s.calls = append(s.calls, q)
	s.mu.Unlock()
	if q.Categories == "news" {
		return nil, nil // news engines down
	}
	return []search.Result{{URL: "https://a.example/x", Title: "A", Content: "NASA Artemis snippet that is long enough to be used as source text when needed."}}, nil
}

type noPages struct{}

func (noPages) Page(context.Context, string, int) (fetch.Page, error) {
	return fetch.Page{}, context.Canceled
}

func TestEmptyCategoryWidensToGeneral(t *testing.T) {
	m, _ := modes.Get("news")
	s := &stubSearch{}
	src, failed, _ := Gather(context.Background(), s, noPages{}, m, "nasa artemis", func(string) {})
	// news runs the news category plus a week-limited web search together; the web search fills the gap
	wide := false
	for _, c := range s.calls {
		wide = wide || (c.Categories == "general" && c.TimeRange == "week")
	}
	if failed || len(src) != 1 || len(s.calls) != 2 || !wide {
		t.Fatalf("sources=%v failed=%v calls=%+v", src, failed, s.calls)
	}
}

func TestRelevanceDropsOffTopicPages(t *testing.T) {
	keys := keywords("how to slice a string in go")
	if len(keys) != 3 { // slice, string, go
		t.Fatalf("keywords %v", keys)
	}
	if r := relevance(keys, "Go by Example: Slices. Slicing strings in Go uses s[i:j] on bytes."); r < 0.5 {
		t.Errorf("on-topic page scored %.2f", r)
	}
	if r := relevance(keys, "String theory explained for beginners"); r >= 0.5 {
		t.Errorf("off-topic page scored %.2f", r)
	}
}

func TestFreshestSortsAndDropsStale(t *testing.T) {
	now := time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	mk := func(u string, daysAgo int) Source {
		if daysAgo < 0 {
			return Source{URL: u}
		}
		return withDate(Source{URL: u}, now.AddDate(0, 0, -daysAgo))
	}
	got := freshest([]Source{mk("old", 200), mk("undated", -1), mk("b", 3), mk("a", 1), mk("c", 10)}, now)
	var order []string
	for _, s := range got {
		order = append(order, s.URL)
	}
	if strings.Join(order, ",") != "a,b,c,undated" {
		t.Fatalf("order %v", order)
	}
	// with only one fresh story, older ones stay so there is still something to read, but not ancient ones
	if n := len(freshest([]Source{mk("old", 200), mk("a", 1), mk("ancient", 700)}, now)); n != 2 {
		t.Fatalf("kept %d, want 2", n)
	}
}

func TestOnePerSiteSpreadsOutlets(t *testing.T) {
	rs := []search.Result{{URL: "https://a.com/1"}, {URL: "https://www.a.com/2"}, {URL: "https://b.com/1"}, {URL: "https://c.com/1"}}
	got := onePerSite(rs)
	if got[0].URL != "https://a.com/1" || got[1].URL != "https://b.com/1" || got[2].URL != "https://c.com/1" || got[3].URL != "https://www.a.com/2" {
		t.Fatalf("%v", got)
	}
}

func TestDropNonNews(t *testing.T) {
	rs := []search.Result{{URL: "https://x.com/nasa/1"}, {URL: "https://m.facebook.com/p"}, {URL: "https://www.reuters.com/a"}, {URL: "https://news.google.com/r"}}
	got := dropNonNews(rs)
	if len(got) != 1 || got[0].URL != "https://www.reuters.com/a" {
		t.Fatalf("%v", got)
	}
	if len(dropNonNews(rs[:1])) != 1 {
		t.Fatal("with nothing else, keep what there is")
	}
}

func TestFollowupSearchKeepsTopic(t *testing.T) {
	got := SearchText("can you give me real figures", &Followup{Q: "is indian gdp growing at the real rate", A: "..."})
	if !strings.Contains(got, "indian gdp") || !strings.HasPrefix(got, "can you give me real figures") {
		t.Fatalf("%q", got)
	}
	if SearchText("plain", nil) != "plain" {
		t.Fatal("no follow-up must search the question as is")
	}
}

func TestFreeToRead(t *testing.T) {
	for u, want := range map[string]bool{
		"https://standardebooks.org/ebooks/mary-shelley/frankenstein": true,
		"https://archive.org/details/prideprejudice00aust":            true,
		"https://archive.org/search?query=x":                          false,
		"https://www.gutenberg.org/ebooks/1342":                       true,
		"https://openlibrary.org/works/OL66554W":                      false,
		"https://notarchive.org/details/x":                            false,
	} {
		if got := FreeToRead(u); got != want {
			t.Errorf("%s: %v, want %v", u, got, want)
		}
	}
}
