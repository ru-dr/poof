// Package answer finds and reads the pages behind an answer and builds the prompt.
package answer

import (
	"context"
	"log"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"poof/internal/config"
	"poof/internal/fetch"
	"poof/internal/modes"
	"poof/internal/search"
	"poof/internal/text"
)

type Source struct {
	URL   string    `json:"url"`
	Title string    `json:"title"`
	Date  string    `json:"date,omitempty"` // yyyy-mm-dd when known
	Text  string    `json:"-"`
	Image string    `json:"-"`               // preview image url on the source's site; the server proxies it
	Thumb string    `json:"thumb,omitempty"` // proxied, signed path the page may load (set by the server)
	Free  bool      `json:"free,omitempty"`  // a full text anyone can read there, legally and without an account
	when  time.Time // parsed Date, for sorting
}

type Searcher interface {
	Search(ctx context.Context, q search.Query) ([]search.Result, error)
}

type PageFetcher interface {
	Page(ctx context.Context, url string, maxChars int) (fetch.Page, error)
}

// stale news is dropped once enough fresh stories exist; anything over a year old goes whenever there is anything else
const (
	staleAfter = 45 * 24 * time.Hour
	ancient    = 365 * 24 * time.Hour
	minFresh   = 2
)

// Gather returns the sources for a question. status is called with progress lines for the user.
// searchFailed means the search service itself broke (as opposed to finding nothing). note, when set, tells the
// model something it must say (a pasted page that could not be opened).
func Gather(ctx context.Context, s Searcher, f PageFetcher, m *modes.Mode, q string, status func(string)) (sources []Source, searchFailed bool, note string) {
	switch {
	case m.Read:
		target := modes.URL.FindString(q)
		if target == "" {
			return nil, false, ""
		}
		target = strings.TrimRight(target, ".,;:!?)]}'\"")
		status(m.Status)
		pctx, cancel := context.WithTimeout(ctx, 14*time.Second)
		defer cancel()
		p, err := f.Page(pctx, target, m.PageChars)
		if err != nil || p.Text == "" {
			why := "it returned no readable text"
			if err != nil {
				why = text.Clip(err.Error(), 80)
			}
			note = "The page the user linked, " + target + ", could not be opened (" + why + "). Say so in one short line, " +
				"and that the link may be wrong or private. Never guess a different link."
			// a moved or misspelt page: open its parent (the user or project page) and follow the links that match
			// the missing name and the question, before trying the open web
			if parent, ok := parentURL(target); ok {
				if pp, err := f.Page(pctx, parent, m.PageChars); err == nil && strings.TrimSpace(pp.Text) != "" {
					missing := strings.NewReplacer("-", " ", "_", " ", ".", " ").Replace(path.Base(strings.TrimSuffix(target, "/")))
					if more := follow(pctx, s, f, pp, parent, missing+" "+modesURLStrip(q), m.PageChars/2); len(more) > 0 {
						status("couldn't open that page, found " + strconv.Itoa(len(more)) + " close matches on " + site(parent))
						note += " The closest pages on that site are given as sources: point the user to the right one with its link."
						return append([]Source{withDate(Source{URL: parent, Title: text.FirstNonEmpty(pp.Title, parent), Text: pp.Text}, pp.Published)}, more...), false, note
					}
				}
			}
			// look for it instead: the address's own words and the question, on the open web
			status("couldn't open that page, searching for it instead")
			sm := *m
			sm.Read, sm.Search, sm.SearchIf, sm.Categories, sm.Pages = false, true, nil, "general", 4
			sq := strings.TrimSpace(strings.NewReplacer("/", " ", "-", " ", "_", " ").Replace(strings.TrimPrefix(strings.TrimPrefix(target, "https://"), "http://")) +
				" " + modesURLStrip(q))
			src, failed, _ := Gather(ctx, s, f, &sm, sq, status)
			if len(src) > 0 {
				note += " Then answer from the sources found by searching for it instead."
			}
			return src, failed && len(src) == 0, note
		}
		out := []Source{withDate(Source{URL: target, Title: text.FirstNonEmpty(p.Title, target), Text: p.Text, Image: p.Image}, p.Published)}
		// open the site's own deeper pages the question is about (a file in a repo, a docs section), in the time left
		if more := follow(pctx, s, f, p, target, q, m.PageChars/2); len(more) > 0 {
			status("read " + strconv.Itoa(len(more)+1) + " pages on that site")
			out = append(out, more...)
		}
		return out, false, ""

	case m.WantsSearch(q):
		status(m.Status)
		sq := q
		if ReadIntent(q) { // "could you read the github user ru-dr": search for what to read, not the request
			sq = strings.TrimSpace(reReadIntent.ReplaceAllString(q, ""))
		}
		results, failed := searchAll(ctx, s, m, sq)
		if failed {
			return nil, true, ""
		}
		if len(results) == 0 {
			return nil, false, ""
		}
		cands := dropMedia(results)
		if m.Fresh {
			cands = onePerSite(dropNonNews(cands)) // real outlets only, one story per outlet first
		}
		if n := m.Pages + spare(m); len(cands) > n {
			cands = cands[:n]
		}
		status("reading " + strconv.Itoa(min(m.Pages, len(cands))) + " pages")

		// fetch in parallel; keep pages that worked, fall back to search snippets
		pages := make([]fetch.Page, len(cands))
		fctx, cancel := context.WithTimeout(ctx, 7*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		for i, c := range cands {
			wg.Go(func() {
				if p, err := f.Page(fctx, c.URL, m.PageChars); err == nil {
					if len(p.Text) <= 200 {
						p.Text = "" // too little to read: the search snippet stands in, but the links stay
					}
					pages[i] = p
				}
			})
		}
		wg.Wait()

		keys := keywords(q)
		var pool []Source
		var poolPages []fetch.Page
		for i, c := range cands {
			body := pages[i].Text
			if body == "" {
				body = text.Collapse(c.Content)
			}
			if body == "" {
				continue
			}
			title := text.Clip(text.FirstNonEmpty(c.Title, pages[i].Title, c.URL), 160)
			if relevance(keys, title+" "+c.URL+" "+body) < 0.5 {
				continue // off-topic page: the model would cite it anyway, so it never gets to see it
			}
			when := pages[i].Published
			if when.IsZero() {
				when = fetch.ParseDate(c.Published)
			}
			if m.Undated {
				when = time.Time{} // e.g. book engines turn a bare year into a full date (open library adds today's month and day)
			}
			img := pages[i].Image
			if img == "" && strings.HasPrefix(c.Thumbnail, "https://") {
				img = c.Thumbnail
			}
			pool = append(pool, withDate(Source{URL: c.URL, Title: title, Text: body, Image: img, Free: FreeToRead(c.URL)}, when))
			poolPages = append(poolPages, pages[i])
		}
		if m.Fresh {
			pool = freshest(pool, time.Now())
		}
		if len(pool) > m.Pages {
			pool = pool[:m.Pages]
		}
		// "read the github user ru-dr", "open the uniseg repo": the best hit is the page they mean, so read into it
		// like a pasted link. search engines index few profile pages, so when no hit carries the name asked for,
		// the page at <site>/<name> is tried on a site the results come from, and kept only if it names it too
		if m.OpenTop {
			if g, gp, ok := guessPage(ctx, f, sq, results, pool, m.PageChars); ok {
				pool, poolPages = append([]Source{g}, pool...), append([]fetch.Page{gp}, poolPages...)
				if len(pool) > m.Pages {
					pool, poolPages = pool[:m.Pages], poolPages[:m.Pages]
				}
			}
		}
		if m.OpenTop && len(pool) > 0 && len(poolPages[0].Links) > 0 {
			if more := follow(ctx, s, f, poolPages[0], pool[0].URL, q, m.PageChars); len(more) > 0 {
				status("read " + strconv.Itoa(len(more)+1) + " pages on " + site(pool[0].URL))
				pool = append(pool[:1], append(more, pool[1:]...)...)
			}
		}
		return pool, false, ""
	}
	return nil, false, ""
}

var reReadIntent = regexp.MustCompile(`(?i)^\s*(please\s+)?((can|could|would|will)\s+(you|u)\s+)?(please\s+)?(read|open|look at|look through|go through|check out|browse|dig into|explore)\b(\s+(the|a|an|this|that))?`)

var reIdent = regexp.MustCompile(`\b[a-z0-9]+(?:[-_.][a-z0-9]+)+\b|\b[a-z]*\d[a-z0-9]*\b`)

// guessPage tries https://<host>/<name> for a name-like word in the request ("ru-dr", "user123") on a host the
// request mentions ("github" → github.com among the results). nothing about any site is built in.
func guessPage(ctx context.Context, f PageFetcher, q string, results []search.Result, pool []Source, maxChars int) (Source, fetch.Page, bool) {
	lq := strings.ToLower(q)
	name := ""
	for _, w := range reIdent.FindAllString(lq, -1) {
		if !strings.Contains(w, ".") && len(w) >= 3 { // "github.com" is a site, not a name
			name = w
			break
		}
	}
	if name == "" {
		return Source{}, fetch.Page{}, false
	}
	for _, s := range pool {
		if strings.Contains(strings.ToLower(s.URL), name) {
			return Source{}, fetch.Page{}, false // a hit already is that page
		}
	}
	tried := map[string]bool{}
	for _, r := range results {
		h := site(r.URL)
		label, _, _ := strings.Cut(h, ".")
		if h == "" || tried[h] || len(label) < 3 || !strings.Contains(lq, label) {
			continue
		}
		tried[h] = true
		u := "https://" + h + "/" + url.PathEscape(name)
		gctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		p, err := f.Page(gctx, u, maxChars)
		cancel()
		if err == nil && strings.Contains(strings.ToLower(p.Title+" "+p.Text), name) {
			return withDate(Source{URL: u, Title: text.FirstNonEmpty(p.Title, u), Text: p.Text, Image: p.Image}, p.Published), p, true
		}
	}
	return Source{}, fetch.Page{}, false
}

// parentURL is the page one level up ("github.com/ru-dr/plip-logger" → "github.com/ru-dr"); never the site root.
func parentURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	p := strings.TrimSuffix(u.Path, "/")
	if strings.Count(p, "/") < 2 {
		return "", false
	}
	u.Path, u.RawQuery, u.Fragment = path.Dir(p), "", ""
	return u.String(), true
}

// ReadIntent reports whether q asks to read or open something rather than to answer a question.
func ReadIntent(q string) bool { return reReadIntent.MatchString(q) }

// searchAll runs the mode's search and, for wide modes, a second web search limited by time, then merges them.
// a narrow category that comes back empty is widened to a plain web search.
func searchAll(ctx context.Context, s Searcher, m *modes.Mode, q string) ([]search.Result, bool) {
	queries := []search.Query{{Q: q + m.QuerySuffix, Categories: m.Categories, TimeRange: m.TimeRange}}
	for _, extra := range m.AlsoSearch {
		queries = append(queries, search.Query{Q: extra, Categories: m.Categories})
	}
	if m.WideTimeRange != "" {
		queries = append(queries, search.Query{Q: q, Categories: "general", TimeRange: m.WideTimeRange})
	}
	lists := make([][]search.Result, len(queries))
	errs := make([]error, len(queries))
	var wg sync.WaitGroup
	for i, qq := range queries {
		wg.Go(func() {
			sctx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			lists[i], errs[i] = s.Search(sctx, qq)
		})
	}
	wg.Wait()
	if !slices.ContainsFunc(errs, func(e error) bool { return e == nil }) {
		log.Printf("search failed (mode %s): %v", m.ID, errs[0])
		return nil, true
	}
	merged := interleave(lists...)
	if len(merged) == 0 && (m.Categories != "general" || m.TimeRange != "" || m.QuerySuffix != "") {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		res, err := s.Search(sctx, search.Query{Q: q, Categories: "general"})
		if err != nil {
			return nil, true
		}
		merged = res
	}
	return merged, false
}

// interleave merges ranked lists a, b, a, b… without repeating a page.
func interleave(lists ...[]search.Result) []search.Result {
	seen := map[string]bool{}
	var out []search.Result
	for i := 0; ; i++ {
		added := false
		for _, l := range lists {
			if i < len(l) {
				added = true
				if k := pageKey(l[i].URL); !seen[k] {
					seen[k] = true
					out = append(out, l[i])
				}
			}
		}
		if !added {
			return out
		}
	}
}

func pageKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return strings.TrimPrefix(u.Hostname(), "www.") + u.Path
}

func site(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return strings.TrimPrefix(u.Hostname(), "www.")
}

// onePerSite keeps the best-ranked result from each site first, then the rest, so outlets are spread out.
func onePerSite(rs []search.Result) []search.Result {
	seen := map[string]bool{}
	var first, rest []search.Result
	for _, r := range rs {
		if h := site(r.URL); !seen[h] {
			seen[h] = true
			first = append(first, r)
		} else {
			rest = append(rest, r)
		}
	}
	return append(first, rest...)
}

// site lists from the config (search.skip_sites, search.not_news, search.free_hosts). set by Configure.
var (
	notNews   = map[string]bool{} // social networks and aggregators: login walls, no article text
	media     = map[string]bool{} // audio, video and image hosts: no readable text, dropped in every mode
	freeHosts []string            // full texts anyone can read without paying or signing in
)

// Configure sets the site lists and the site's own description from the config.
func Configure(c config.Config) {
	set := func(l []string) map[string]bool {
		m := map[string]bool{}
		for _, h := range l {
			m[strings.TrimPrefix(strings.ToLower(strings.TrimSpace(h)), "www.")] = true
		}
		return m
	}
	notNews, media, freeHosts = set(c.Search.NotNews), set(c.Search.SkipSites), c.Search.FreeHosts
	var ids []string
	for _, m := range c.Modes {
		ids = append(ids, m.ID)
	}
	siteName = c.Site.Name
	about = strings.NewReplacer("{name}", c.Site.Name, "{url}", c.Site.URL, "{modes}", "auto, "+strings.Join(ids, ", ")).Replace(c.Site.About)
}

func init() { Configure(config.Default()) }

func dropMedia(rs []search.Result) []search.Result {
	out := rs[:0:0]
	for _, r := range rs {
		h := site(r.URL)
		if h == "" || media[h] || media[strings.TrimPrefix(h, "www.")] {
			continue
		}
		out = append(out, r)
	}
	return out
}

func dropNonNews(rs []search.Result) []search.Result {
	out := rs[:0:0]
	for _, r := range rs {
		h := site(r.URL)
		if i := strings.Index(h, "."); i >= 0 && notNews[h[i+1:]] { // m.facebook.com, mobile.x.com
			continue
		}
		if !notNews[h] {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return rs // nothing else found: better something than nothing
	}
	return out
}

func spare(m *modes.Mode) int {
	if m.Fresh {
		return 6 // news pages fail and go stale more often
	}
	return 3
}

func withDate(s Source, t time.Time) Source {
	if !t.IsZero() {
		s.when, s.Date = t, t.UTC().Format("2006-01-02")
	}
	return s
}

// freshest orders dated sources newest first (undated keep their rank, after them) and drops stale
// stories when there are enough recent ones.
func freshest(src []Source, now time.Time) []Source {
	fresh := 0
	for _, s := range src {
		if !s.when.IsZero() && now.Sub(s.when) <= staleAfter {
			fresh++
		}
	}
	keep := src[:0:0]
	for _, s := range src {
		age := now.Sub(s.when)
		if !s.when.IsZero() && ((fresh >= minFresh && age > staleAfter) || (len(src) > 1 && age > ancient)) {
			continue
		}
		keep = append(keep, s)
	}
	sort.SliceStable(keep, func(i, j int) bool {
		a, b := keep[i].when, keep[j].when
		if a.IsZero() != b.IsZero() {
			return !a.IsZero()
		}
		return a.After(b)
	})
	return keep
}

var stop = map[string]bool{}

func init() {
	for w := range strings.FieldsSeq(`a an the and or of in on at to is it its be by as do if my me we so up no not for how what why who
		when does with are can you your this that from into about best way use using any there which vs get make
		reddit forum latest news today recent new happened happening happen week month year yesterday now current
		currently update updates going on`) {
		stop[w] = true
	}
}

// keywords are the question's content words, lowercased. two-letter words count ("go", "ai", "js").
func keywords(q string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= 2 && !stop[w] {
			out = append(out, w)
		}
	}
	return out
}

// relevance is the share of question keywords found in a page. short questions with no keywords pass. words of up
// to 3 letters ("go", "ru", "dr") must appear as whole words: inside other words they match almost any page
// ("ru" and "dr" in "rudrprasad").
func relevance(keys []string, page string) float64 {
	if len(keys) == 0 {
		return 1
	}
	page = strings.ToLower(page)
	var words map[string]bool
	hit := 0
	for _, k := range keys {
		if len([]rune(k)) > 3 {
			if strings.Contains(page, k) {
				hit++
			}
			continue
		}
		if words == nil {
			words = map[string]bool{}
			for _, w := range strings.FieldsFunc(page, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
				words[w] = true
			}
		}
		if words[k] {
			hit++
		}
	}
	return float64(hit) / float64(len(keys))
}

// FreeToRead reports whether a link points at a freely readable full text.
func FreeToRead(u string) bool {
	pu, err := url.Parse(u)
	if err != nil {
		return false
	}
	h := strings.TrimPrefix(strings.ToLower(pu.Hostname()), "www.")
	for _, f := range freeHosts {
		if h == f || strings.HasSuffix(h, "."+f) {
			return h != "archive.org" || strings.HasPrefix(pu.Path, "/details/")
		}
	}
	return false
}
