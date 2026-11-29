package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"poof/internal/config"
	"poof/internal/fetch"
	"poof/internal/llm"
	"poof/internal/modes"
	"poof/internal/router"
	"poof/internal/search"
)

type fakeSearch struct{ results []search.Result }

func (f fakeSearch) Search(context.Context, search.Query) ([]search.Result, error) {
	return f.results, nil
}

type fakePages struct{}

func (fakePages) Page(_ context.Context, url string, _ int) (fetch.Page, error) {
	if strings.Contains(url, "broken") {
		return fetch.Page{}, fmt.Errorf("down")
	}
	return fetch.Page{Title: "Page " + url, Text: strings.Repeat("Caffeine half-life is about five hours in adults. ", 20)}, nil
}

func fakeModel(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []llm.Msg `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		if body.Messages[0].Content == modes.RouterPrompt { // the "needs web?" check
			reply := "web"
			if strings.Contains(body.Messages[1].Content, "explain recursion") {
				reply = "none"
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", reply)
			return
		}
		if strings.Contains(body.Messages[len(body.Messages)-1].Content, "explain recursion") {
			if strings.Contains(body.Messages[len(body.Messages)-1].Content, "<sources>") {
				t.Error("a 'none' question was searched anyway")
			}
		} else if last := body.Messages[len(body.Messages)-1].Content; strings.Contains(last, "caffeine") && !strings.Contains(last, "<sources>") &&
			!strings.Contains(body.Messages[0].Content, "Answer from your own knowledge") { // web off: no sources is right
			t.Error("prompt has no sources")
		}
		for _, wd := range []string{"Five ", "hours ", "[1]."} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", wd)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func testServer(t *testing.T, rate int) (*httptest.Server, func()) {
	model := fakeModel(t)
	cfg := config.Default()
	cfg.Server.RatePerMin, cfg.Server.MaxConcurrent, cfg.Server.CacheTTL, cfg.Server.CacheMax = rate, 4, config.Duration(time.Minute), 10
	cfg.Fund.Goal, cfg.Fund.Raised = 40, 28
	s, err := NewWith(cfg, Deps{
		Providers: llm.Providers{"groq": llm.New("groq", model.URL, "k", false)},
		Searcher: fakeSearch{results: []search.Result{
			{URL: "https://broken.example/a", Title: "Broken", Content: "Snippet text from the search engine about caffeine half-life is used when the page fails."},
			{URL: "https://ok.example/b", Title: "OK"},
			{URL: "https://ok.example/c", Title: "OK 2"},
		}},
		Fetcher: fakePages{},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Routes())
	return ts, func() { ts.Close(); model.Close() }
}

func askEvents(t *testing.T, base, body string) (int, []map[string]any) {
	res, err := http.Post(base+"/api/ask", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var evs []map[string]any
	sc := bufio.NewScanner(res.Body)
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			var ev map[string]any
			if err := json.Unmarshal([]byte(line[6:]), &ev); err != nil {
				t.Fatal(err)
			}
			evs = append(evs, ev)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("reading the event stream: %v", err)
	}
	return res.StatusCode, evs
}

func types(evs []map[string]any) string {
	var t []string
	for _, e := range evs {
		t = append(t, e["type"].(string))
	}
	return strings.Join(t, ",")
}

func TestAskStreamsInOrder(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()

	code, evs := askEvents(t, ts.URL, `{"q":"half-life of caffeine","mode":"auto"}`)
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	want := "mode,status,status,sources,status,model,token,token,token,done"
	if got := types(evs); got != want {
		t.Fatalf("events %s\nwant   %s", got, want)
	}
	if evs[0]["mode"] != "quick" || evs[0]["auto"] != true {
		t.Errorf("mode event %v", evs[0])
	}
	srcs := evs[3]["sources"].([]any)
	if len(srcs) != 3 || srcs[0].(map[string]any)["url"] != "https://broken.example/a" {
		t.Errorf("sources %v (a failed page should fall back to its snippet, in rank order)", srcs)
	}

	// the same question again comes from memory
	_, evs = askEvents(t, ts.URL, `{"q":"  Half-life   of CAFFEINE ","mode":"auto"}`)
	last := evs[len(evs)-1]
	if last["type"] != "done" || last["provider"] != "cache" {
		t.Fatalf("expected cached replay, got %v", types(evs))
	}
}

func TestAskRejectsBadInput(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()
	for body, want := range map[string]int{
		`{"q":""}`: 400,
		`not json`: 400,
		`{"q":"` + strings.Repeat("a", 2001) + `"}`: 413,
	} {
		if code, _ := askEvents(t, ts.URL, body); code != want {
			t.Errorf("%.30s… → %d, want %d", body, code, want)
		}
	}
}

func TestAskRateLimit(t *testing.T) {
	ts, done := testServer(t, 4)
	defer done()
	// deep costs 4: the first fits the budget, the second must wait
	askEvents(t, ts.URL, `{"q":"x","mode":"deep"}`)
	res, err := http.Post(ts.URL+"/api/ask", "application/json", strings.NewReader(`{"q":"y","mode":"deep"}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 429 || res.Header.Get("Retry-After") == "" {
		t.Fatalf("status %d retry-after %q", res.StatusCode, res.Header.Get("Retry-After"))
	}
}

func TestStaticAndHeaders(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()
	res, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("index: %d csp=%q", res.StatusCode, res.Header.Get("Content-Security-Policy"))
	}
	for path, want := range map[string]int{"/assets/app.js": 200, "/assets/fonts/lilex-400-normal.woff2": 200,
		"/assets/": 404, "/assets/vendor/README.md": 404, "/embed.go": 404, "/tests/lib.test.js": 404} {
		res, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s → %d, want %d", path, res.StatusCode, want)
		}
	}
	res, _ = http.Get(ts.URL + "/api/fund")
	var f map[string]float64
	_ = json.NewDecoder(res.Body).Decode(&f)
	res.Body.Close()
	if f["raised"] != 28 || f["goal"] != 40 {
		t.Errorf("fund %v", f)
	}
}

func TestAssetsRevalidate(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()
	res, err := http.Get(ts.URL + "/assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	tag := res.Header.Get("ETag")
	if tag == "" || res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("etag=%q cache=%q", tag, res.Header.Get("Cache-Control"))
	}
	req, _ := http.NewRequest("GET", ts.URL+"/assets/app.js", nil)
	req.Header.Set("If-None-Match", tag)
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("revalidation gave %d, want 304", res.StatusCode)
	}
}

func TestIndexVersionsAssets(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()
	res, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !regexp.MustCompile(`src="assets/app\.js\?v=[0-9a-f]{16}"`).Match(b) || !regexp.MustCompile(`href="assets/app\.css\?v=[0-9a-f]{16}"`).Match(b) {
		t.Fatalf("assets not versioned:\n%s", b)
	}
	if res.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("index lost its security headers")
	}
}

func TestAutoSkipsWebWhenModelSaysNone(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()
	_, evs := askEvents(t, ts.URL, `{"q":"explain recursion simply","mode":"auto"}`)
	// "explain" routes to deep; when the web is not needed it stays deep (same structure) but skips the search
	if evs[0]["mode"] != "deep" || strings.Contains(types(evs), "sources") || strings.Contains(types(evs), "status") {
		t.Fatalf("events %s, mode %v", types(evs), evs[0]["mode"])
	}
	_, evs = askEvents(t, ts.URL, `{"q":"hello how are you?","mode":"auto"}`)
	if evs[0]["mode"] != "raw" {
		t.Fatalf("small talk went to %v", evs[0]["mode"])
	}
}

// fakeRouter answers like clairic-flash: per question, a kind and whether the web is needed
func fakeRouter(t *testing.T, answers map[string][2]string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			State string `json:"state"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		a, ok := answers[body.State]
		if !ok {
			http.Error(w, "unknown", 500)
			return
		}
		fmt.Fprintf(w, `{"result":{"answers":{"needs_web":{"value":%s,"confidence":0.99},"kind":{"value":%q,"confidence":0.95}}}}`, a[1], a[0])
	}))
}

func TestRouterPicksModeAndWeb(t *testing.T) {
	rt := fakeRouter(t, map[string][2]string{
		"why do cats purr":           {"explain", "false"},
		"caffeine half-life studies": {"research", "true"},
	})
	defer rt.Close()
	model := fakeModel(t)
	defer model.Close()
	cfg := config.Default()
	cfg.Server.RatePerMin, cfg.Server.MaxConcurrent, cfg.Server.StatsToken = 60, 4, "s3cret"
	s, err := NewWith(cfg, Deps{
		Providers: llm.Providers{"groq": llm.New("groq", model.URL, "k", false)},
		Searcher:  fakeSearch{results: []search.Result{{URL: "https://ok.example/c", Title: "caffeine half-life", Content: "Caffeine half-life studies say five hours in adults."}}},
		Fetcher:   fakePages{},
		Router:    router.NewAt(rt.URL, "k", modes.Kinds, modes.KindsHelp()),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	_, evs := askEvents(t, ts.URL, `{"q":"why do cats purr","mode":"auto"}`)
	if evs[0]["mode"] != "deep" || strings.Contains(types(evs), "sources") {
		t.Fatalf("explain + no web: %s mode=%v", types(evs), evs[0]["mode"])
	}
	last := evs[len(evs)-1]
	if last["route"] != "router" || last["web"] != false {
		t.Fatalf("done event %v", last)
	}
	_, evs = askEvents(t, ts.URL, `{"q":"caffeine half-life studies","mode":"auto"}`)
	if evs[0]["mode"] != "papers" || !strings.Contains(types(evs), "sources") {
		t.Fatalf("research + web: %s mode=%v", types(evs), evs[0]["mode"])
	}
	// the router fails on this one: the word rules and chat check take over
	_, evs = askEvents(t, ts.URL, `{"q":"half-life of caffeine","mode":"auto","retry":{"route":"router","web":false}}`)
	if evs[len(evs)-1]["route"] != "fallback" {
		t.Fatalf("expected fallback, got %v", evs[len(evs)-1])
	}

	// stats: hidden without the token, counts with it
	res, _ := http.Get(ts.URL + "/api/stats")
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("stats visible without token: %d", res.StatusCode)
	}
	req, _ := http.NewRequest("GET", ts.URL+"/api/stats", nil)
	req.Header.Set("Authorization", "Bearer s3cret")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Counts map[string]int64 `json:"counts"`
	}
	_ = json.NewDecoder(res.Body).Decode(&st)
	res.Body.Close()
	for k, want := range map[string]int64{"route.router": 2, "route.fallback": 1, "router.error": 1, "mode.deep": 1,
		"mode.papers": 1, "web.no": 1, "retry.router.noweb": 1} {
		if st.Counts[k] != want {
			t.Errorf("stats %s = %d, want %d (all: %v)", k, st.Counts[k], want, st.Counts)
		}
	}
}

func TestCacheKeepsWebAndNoWebApart(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()
	_, on := askEvents(t, ts.URL, `{"q":"half-life of caffeine","mode":"quick","web":"on"}`)
	_, off := askEvents(t, ts.URL, `{"q":"half-life of caffeine","mode":"quick","web":"off"}`)
	if !strings.Contains(types(on), "sources") || strings.Contains(types(off), "sources") {
		t.Fatalf("on=%s off=%s", types(on), types(off))
	}
}

func TestRetrySkipsTheCache(t *testing.T) {
	ts, done := testServer(t, 60)
	defer done()
	q := `{"q":"half-life of caffeine","mode":"quick"%s}`
	_, first := askEvents(t, ts.URL, fmt.Sprintf(q, ""))
	_, again := askEvents(t, ts.URL, fmt.Sprintf(q, ""))
	_, retry := askEvents(t, ts.URL, fmt.Sprintf(q, `,"retry":{}`))
	provider := func(evs []map[string]any) any {
		for _, e := range evs {
			if e["type"] == "done" {
				return e["provider"]
			}
		}
		return nil
	}
	if provider(first) == "cache" || provider(again) != "cache" || provider(retry) == "cache" {
		t.Fatalf("first=%v again=%v retry=%v", provider(first), provider(again), provider(retry))
	}
}

// recordSearch remembers every query it is sent.
type recordSearch struct {
	mu      sync.Mutex
	queries []search.Query
}

func (r *recordSearch) Search(_ context.Context, q search.Query) ([]search.Result, error) {
	r.mu.Lock()
	r.queries = append(r.queries, q)
	r.mu.Unlock()
	return []search.Result{{URL: "https://go.dev/dl/", Title: "go downloads", Content: "go 1.27.4 is the latest go version, released 2026-11-10, download it here."}}, nil
}

func TestClassifierDrivesTheSearch(t *testing.T) {
	var states []string
	rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			State  string         `json:"state"`
			Fields map[string]any `json:"fields"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		states = append(states, body.State)
		for _, f := range []string{"needs_web", "kind", "open_page", "changes_over_time", "search_query"} {
			if body.Fields[f] == nil {
				t.Errorf("classifier not asked for %s", f)
			}
		}
		// says no web on purpose: a current answer searches anyway
		fmt.Fprint(w, `{"result":{"answers":{"needs_web":{"value":false,"confidence":0.99},"kind":{"value":"fact","confidence":0.9},`+
			`"open_page":{"value":false,"confidence":0.99},"changes_over_time":{"value":true,"confidence":0.97},`+
			`"search_query":{"value":"go latest version","confidence":0.5}}}}`)
	}))
	defer rt.Close()
	model := fakeModel(t)
	defer model.Close()
	rec := &recordSearch{}
	cfg := config.Default()
	cfg.Server.RatePerMin, cfg.Server.MaxConcurrent = 60, 4
	s, err := NewWith(cfg, Deps{
		Providers: llm.Providers{"groq": llm.New("groq", model.URL, "k", false)},
		Searcher:  rec, Fetcher: fakePages{},
		Router: router.NewAt(rt.URL, "k", modes.Kinds, modes.KindsHelp()),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	// no word rule could read this one right; the classifier's query is what gets searched
	_, evs := askEvents(t, ts.URL, `{"q":"okay tell me which is the latest go version we have right now?","mode":"auto"}`)
	if !strings.Contains(types(evs), "sources") || evs[len(evs)-1]["route"] != "router" {
		t.Fatalf("%s %v", types(evs), evs[len(evs)-1])
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.queries) == 0 || rec.queries[0].Q != "go latest version" || rec.queries[0].Categories != "general" {
		t.Fatalf("searched %+v", rec.queries)
	}
	if len(states) != 1 || states[0] != "okay tell me which is the latest go version we have right now?" {
		t.Fatalf("classifier read %q", states)
	}
}

func TestHSTSOnlyOverHTTPS(t *testing.T) {
	h := securityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, httptest.NewRequest("GET", "/", nil))
	if plain.Header().Get("Strict-Transport-Security") != "" {
		t.Error("hsts over plain http")
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	tls := httptest.NewRecorder()
	h.ServeHTTP(tls, req)
	if tls.Header().Get("Strict-Transport-Security") != "max-age=31536000" {
		t.Error("no hsts behind an https proxy")
	}
}
