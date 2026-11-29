package answer

import (
	"context"
	"errors"
	"strings"
	"testing"

	"poof/internal/fetch"
	"poof/internal/modes"
	"poof/internal/search"
)

// fakeSite is a fake web: url → page. missing urls are 404s.
type fakeSite map[string]fetch.Page

func (s fakeSite) Page(_ context.Context, u string, _ int) (fetch.Page, error) {
	if p, ok := s[u]; ok {
		return p, nil
	}
	return fetch.Page{}, errors.New("status 404")
}

type searchFor []search.Result

func (r searchFor) Search(context.Context, search.Query) ([]search.Result, error) { return r, nil }

var profile = fakeSite{
	"https://github.com/ru-dr": {Title: "ru-dr", Text: "Cloud, infra. Pinned: plip-logger, mycelium.", Links: []fetch.Link{
		{URL: "https://github.com/ru-dr/plip", Text: "plip"},
		{URL: "https://github.com/ru-dr/mycelium", Text: "mycelium"},
		{URL: "https://github.com/features/plip-ish", Text: "plip features"}, // site menu, outside the profile
	}},
	"https://github.com/ru-dr/plip": {Title: "ru-dr/plip", Text: "Plip: a zero-config logger.", Links: []fetch.Link{
		{URL: "https://github.com/ru-dr/plip/blob/main/src/transport.ts", Text: "transport.ts"},
	}},
	"https://github.com/ru-dr/plip/blob/main/src/transport.ts": {Text: "export function transport() {}"},
}

func urls(src []Source) string {
	var u []string
	for _, s := range src {
		u = append(u, s.URL)
	}
	return strings.Join(u, " ")
}

func TestReadFollowsTheProfilesOwnLinks(t *testing.T) {
	m, _ := modes.Get("read")
	src, failed, note := Gather(context.Background(), nil, profile, m, "https://github.com/ru-dr what is plip, give me the link", func(string) {})
	if failed || note != "" || urls(src) != "https://github.com/ru-dr https://github.com/ru-dr/plip" {
		t.Errorf("got %s", urls(src))
	}
	src, _, _ = Gather(context.Background(), nil, profile, m, "https://github.com/ru-dr how does plip transport work", func(string) {})
	if !strings.Contains(urls(src), "transport.ts") {
		t.Errorf("second hop not followed: %s", urls(src))
	}
}

func TestDeadLinkSearchesInstead(t *testing.T) {
	m, _ := modes.Get("read")
	s := searchFor{{URL: "https://github.com/ru-dr/plip", Title: "ru-dr/plip logger", Content: "plip is a modern zero-config logger for javascript and typescript, on the server and in the browser."}}
	src, failed, note := Gather(context.Background(), s, profile, m, "https://github.com/ru-dr/plip-logger read it", func(string) {})
	if failed || !strings.Contains(note, "could not be opened (status 404)") || !strings.Contains(urls(src), "github.com/ru-dr/plip") {
		t.Errorf("failed=%v note=%q src=%s", failed, note, urls(src))
	}
}

func TestReadIntentReadsTheTopHit(t *testing.T) {
	q, _ := modes.Get("quick")
	mm := *q
	mm.OpenTop = true // set per question when the classifier (or, without it, the word rules) says "read this"
	m := &mm
	s := searchFor{{URL: "https://github.com/ru-dr", Title: "ru-dr github", Content: "ru-dr on github: cloud, infra and distributed systems. pinned projects include plip and mycelium."}}
	src, _, _ := Gather(context.Background(), s, profile, m, "could you read the github user ru-dr and its plip project", func(string) {})
	if !strings.Contains(urls(src), "https://github.com/ru-dr/plip") {
		t.Errorf("got %s", urls(src))
	}
}

func TestSection(t *testing.T) {
	for p, want := range map[string]string{"": "/", "/": "/", "/ru-dr": "/ru-dr/", "/golang/go": "/golang/", "/docs/guide/intro": "/docs/guide/"} {
		if got := section(p); got != want {
			t.Errorf("section(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestReadIntentGuessesTheNamedPage(t *testing.T) {
	q, _ := modes.Get("quick")
	mm := *q
	mm.OpenTop = true
	m := &mm
	// the search engine only knows a different user; github.com/ru-dr is tried because the request names github
	s := searchFor{{URL: "https://github.com/rudrprasad05", Title: "rudrprasad05", Content: "rudrprasad05 on github: software engineer, full stack developer and homelab enthusiast."}}
	src, _, _ := Gather(context.Background(), s, profile, m, "could you read the github user ru-dr", func(string) {})
	if len(src) == 0 || src[0].URL != "https://github.com/ru-dr" {
		t.Errorf("got %s", urls(src))
	}
}

func TestReadItsFilesOpensFileLinks(t *testing.T) {
	repo := fakeSite{
		"https://github.com/ru-dr/plip": {Title: "ru-dr/plip", Text: "Plip logger.", Links: []fetch.Link{
			{URL: "https://github.com/ru-dr/plip/pulls", Text: "Pull requests"},
			{URL: "https://github.com/ru-dr/plip/blob/main/README.md", Text: "README.md"},
			{URL: "https://github.com/ru-dr/plip/blob/main/package.json", Text: "package.json"},
		}},
		"https://github.com/ru-dr/plip/blob/main/README.md":    {Text: "# plip"},
		"https://github.com/ru-dr/plip/blob/main/package.json": {Text: `{"name": "@ru-dr/plip"}`},
	}
	m, _ := modes.Get("read")
	src, _, _ := Gather(context.Background(), nil, repo, m, "https://github.com/ru-dr/plip read it and its files", func(string) {})
	if got := urls(src); strings.Contains(got, "pulls") || !strings.Contains(got, "README.md") || !strings.Contains(got, "package.json") {
		t.Errorf("got %s", got)
	}
}

func TestShortWordsMatchWholeWords(t *testing.T) {
	keys := keywords("github user ru-dr")
	if r := relevance(keys, "rudrprasad05 on github: software engineer"); r >= 0.5 {
		t.Errorf("ru and dr matched inside another name: %.2f", r)
	}
	if r := relevance(keys, "ru-dr (Rudra Patel) on GitHub, user profile"); r < 0.99 {
		t.Errorf("the real profile: %.2f", r)
	}
	if r := relevance([]string{"go"}, "Google Chrome release notes"); r != 0 {
		t.Errorf("go matched inside google: %.2f", r)
	}
}
