package answer

import (
	"context"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"poof/internal/fetch"
	"poof/internal/search"
	"poof/internal/text"
)

// how far read mode goes into a site on its own: pages opened past the one pasted, and link hops from it
const (
	maxFollow  = 4
	followHops = 2
	perHop     = 3
)

// links that never hold content worth reading
var noFollowExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".svg": true,
	".ico": true, ".zip": true, ".gz": true, ".tgz": true, ".tar": true, ".7z": true, ".exe": true, ".dmg": true,
	".pdf": true, ".mp4": true, ".mp3": true, ".woff": true, ".woff2": true}

// follow opens the pages a pasted page links to on the same site that look most relevant to the question (a file
// in a repository, a section of the docs), then the same again one level deeper. nothing is site-specific: links
// are scored by how many of the question's words appear in their address and text.
//
// a site-scoped web search runs alongside ("site:github.com golang go http server timeout"), so a file several
// folders down is found without walking every folder.
func follow(ctx context.Context, s Searcher, f PageFetcher, start fetch.Page, startURL, q string, maxChars int) []Source {
	su, err := url.Parse(startURL)
	if err != nil {
		return nil
	}
	keys := followKeys(q, startURL)
	wantFiles := reWantFiles.MatchString(q)
	if len(keys) == 0 && !wantFiles {
		return nil // "summarize this": the pasted page is the answer
	}
	prefix := section(su.Path)
	seen := map[string]bool{pageKey(startURL): true}
	found := make(chan []fetch.Link, 1)
	go func() { found <- siteSearch(ctx, s, su, prefix, keys) }()
	var out []Source
	pages, from := []fetch.Page{start}, []string{startURL}
	open := func(picks []fetch.Link) {
		got := make([]fetch.Page, len(picks))
		var wg sync.WaitGroup
		for i, l := range picks {
			seen[pageKey(l.URL)] = true
			wg.Go(func() {
				if p, err := f.Page(ctx, l.URL, maxChars); err == nil && strings.TrimSpace(p.Text) != "" {
					got[i] = p
				}
			})
		}
		wg.Wait()
		pages, from = pages[:0], from[:0]
		for i, p := range got {
			if p.Text == "" {
				continue
			}
			pages, from = append(pages, p), append(from, picks[i].URL)
			out = append(out, withDate(Source{URL: picks[i].URL, Title: text.Clip(text.FirstNonEmpty(p.Title, picks[i].Text, picks[i].URL), 160), Text: p.Text}, p.Published))
		}
	}
	for hop := 0; hop < followHops && len(out) < maxFollow; hop++ {
		var picks []fetch.Link
		for i, p := range pages {
			// words already in this page's own address match every link under it ("plip" on the plip repo), so they
			// no longer tell links apart
			hk := without(keys, from[i])
			if len(hk) > 0 {
				picks = append(picks, pickLinks(p.Links, su, section(mustPath(from[i])), hk, seen)...)
			} else if wantFiles { // "read it and its files": the files listed on the page
				picks = append(picks, fileLinks(p.Links, su, mustPath(from[i]), seen)...)
			}
		}
		if hop == 0 { // the search's best hits compete with the page's own links
			picks = append(picks, unseen(<-found, seen)...)
		}
		picks = best(picks, keys, min(perHop, maxFollow-len(out)))
		if len(picks) == 0 {
			break
		}
		open(picks)
	}
	return out
}

var reWantFiles = regexp.MustCompile(`(?i)\b(files?|source|contents?|everything|all of it|the code)\b`)

func without(keys []string, addr string) []string {
	addr = strings.ToLower(addr)
	var out []string
	for _, k := range keys {
		if !strings.Contains(addr, stemOf(k)) {
			out = append(out, k)
		}
	}
	return out
}

func mustPath(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Path
	}
	return "/"
}

// fileLinks are links below the page whose last part looks like a file name (README.md, main.go), in page order.
func fileLinks(links []fetch.Link, site *url.URL, under string, seen map[string]bool) []fetch.Link {
	host := strings.TrimPrefix(site.Hostname(), "www.")
	under = strings.TrimSuffix(under, "/") + "/"
	var out []fetch.Link
	dup := map[string]bool{}
	for _, l := range links {
		u, err := url.Parse(l.URL)
		base := strings.ToLower(path.Base(u.Path))
		if err != nil || !inSection(u, host, under) || path.Ext(base) == "" || strings.HasPrefix(base, ".") || strings.Contains(base, "lock") {
			continue // dotfiles and lockfiles say nothing about the project
		}
		if k := pageKey(l.URL); !seen[k] && !dup[k] {
			dup[k] = true
			out = append(out, fetch.Link{URL: l.URL, Text: l.Text + " " + path.Base(u.Path)})
		}
	}
	return out
}

// best orders links by score (ties: the shorter address, usually the more central page) and keeps n, each once.
func best(links []fetch.Link, keys []string, n int) []fetch.Link {
	sort.SliceStable(links, func(i, j int) bool {
		a, b := linkScore(links[i], keys), linkScore(links[j], keys)
		if a != b {
			return a > b
		}
		return len(links[i].URL) < len(links[j].URL)
	})
	dup := map[string]bool{}
	var out []fetch.Link
	for _, l := range links {
		if k := pageKey(l.URL); !dup[k] && len(out) < n {
			dup[k] = true
			out = append(out, l)
		}
	}
	return out
}

func unseen(links []fetch.Link, seen map[string]bool) []fetch.Link {
	var out []fetch.Link
	for _, l := range links {
		if !seen[pageKey(l.URL)] {
			out = append(out, l)
		}
	}
	return out
}

// section is the part of a site a pasted page belongs to: its parent folder ("/golang/go" → "/golang/",
// "/docs/guide/intro" → "/docs/guide/"). links outside it are the site's own menus, not the page's subject.
// a top-level page ("/ru-dr", "/docs") is its own section: its children, not the whole site.
func section(p string) string {
	p = strings.TrimSuffix(p, "/")
	switch strings.Count(p, "/") {
	case 0:
		return "/"
	case 1:
		return p + "/"
	}
	return path.Dir(p) + "/"
}

func inSection(u *url.URL, host, prefix string) bool {
	return strings.TrimPrefix(u.Hostname(), "www.") == host && strings.HasPrefix(u.Path, prefix) &&
		!noFollowExt[strings.ToLower(path.Ext(u.Path))]
}

// siteSearch asks the search engine for pages in the pasted page's section that match the question.
func siteSearch(ctx context.Context, s Searcher, su *url.URL, prefix string, keys []string) []fetch.Link {
	if s == nil {
		return nil
	}
	host := strings.TrimPrefix(su.Hostname(), "www.")
	terms := strings.Fields(strings.NewReplacer("/", " ", "-", " ", "_", " ").Replace(strings.Trim(su.Path, "/")))
	sctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	res, err := s.Search(sctx, search.Query{Q: "site:" + host + " " + strings.Join(append(terms, keys...), " "), Categories: "general"})
	if err != nil {
		return nil
	}
	var out []fetch.Link
	for _, r := range res {
		if u, err := url.Parse(r.URL); err == nil && inSection(u, host, prefix) {
			out = append(out, fetch.Link{URL: r.URL, Text: r.Title})
		}
	}
	return out
}

// followKeys are the question's words minus the ones already in the pasted address (a repo's own name is in
// every one of its links, so it says nothing about which to open).
func followKeys(q, startURL string) []string {
	in := strings.ToLower(startURL)
	var out []string
	for _, k := range keywords(modesURLStrip(q)) {
		if !strings.Contains(in, k) && !followStop[k] {
			out = append(out, k)
		}
	}
	return out
}

// words that ask about a page without naming a part of it
var followStop = map[string]bool{"page": true, "site": true, "repo": true, "repository": true, "summarize": true, "summary": true,
	"explain": true, "tell": true, "link": true, "url": true, "file": true, "files": true, "code": true, "work": true, "works": true,
	"does": true, "doing": true, "show": true, "find": true, "look": true, "read": true, "open": true, "please": true,
	"give": true, "want": true, "need": true, "get": true, "links": true, "could": true, "would": true,
	"through": true, "check": true, "its": true, "github": true, "user": true, "profile": true}

func modesURLStrip(q string) string {
	var b []string
	for _, w := range strings.Fields(q) {
		if !strings.HasPrefix(w, "http://") && !strings.HasPrefix(w, "https://") {
			b = append(b, w)
		}
	}
	return strings.Join(b, " ")
}

// pickLinks keeps same-site links not opened yet that match at least one question word, each once.
func pickLinks(links []fetch.Link, site *url.URL, prefix string, keys []string, seen map[string]bool) []fetch.Link {
	host := strings.TrimPrefix(site.Hostname(), "www.")
	dup := map[string]bool{}
	var out []fetch.Link
	for _, l := range links {
		u, err := url.Parse(l.URL)
		if err != nil || !inSection(u, host, prefix) {
			continue
		}
		k := pageKey(l.URL)
		if seen[k] || dup[k] || linkScore(l, keys) == 0 {
			continue
		}
		dup[k] = true
		out = append(out, l)
	}
	return out
}

// linkScore counts question words in the link's last path parts (worth double) and its text. tests and generated
// files lose a point unless the question is about them: they repeat the real code's words without explaining it.
func linkScore(l fetch.Link, keys []string) int {
	u, err := url.Parse(l.URL)
	if err != nil {
		return 0
	}
	parts := strings.Split(strings.Trim(strings.ToLower(u.Path), "/"), "/")
	tail := strings.Join(parts[max(0, len(parts)-2):], " ")
	txt := strings.ToLower(l.Text)
	if len(txt) > 60 { // long link text is a sentence about something else (a commit message, a teaser), not a name
		txt = ""
	}
	score := 0
	if aside := reAside.FindString(tail); aside != "" && !slices.ContainsFunc(keys, func(k string) bool { return strings.Contains(aside, stemOf(k)) }) {
		score -= 2
	}
	for _, k := range keys {
		stem := stemOf(k)
		switch {
		case strings.Contains(tail, stem):
			score += 2
		case strings.Contains(txt, stem):
			score++
		}
	}
	return score
}

var reAside = regexp.MustCompile(`test|spec|mock|fixture|gen_|_gen|generated|vendor|example`)

// stemOf trims a plural or -ing so "graphemes" finds grapheme.go and "parsing" finds parser.go.
func stemOf(k string) string {
	for _, suf := range []string{"ing", "es", "s"} {
		if s := strings.TrimSuffix(k, suf); s != k && len(s) >= 4 {
			return s
		}
	}
	return k
}
