package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"poof"
	"poof/internal/config"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeAPI streams words as an openai-compatible sse response, or fails with status.
// perChunkUsage mimics workers ai, which reports usage on every chunk; otherwise usage comes once at the end.
func fakeAPI(t *testing.T, status int, words []string, usage int, perChunkUsage bool, seen *map[string]any) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("bad request %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if seen != nil {
			*seen = body
		}
		if status != 200 {
			http.Error(w, `{"error":"rate limited"}`, status)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"hmm\"}}],\"usage\":{\"completion_tokens\":1}}\n\n")
		for _, wd := range words {
			if perChunkUsage {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}],\"usage\":{\"completion_tokens\":1}}\n\n", wd)
			} else {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", wd)
			}
		}
		if usage > 0 {
			fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":{\"completion_tokens\":%d}}\n\n", usage)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
}

func collect(sb *strings.Builder, thought *int) Hooks {
	return Hooks{OnToken: func(s string) error { sb.WriteString(s); return nil }, OnThinking: func() { *thought++ }}
}

func TestGenerateFallsBackBeforeFirstToken(t *testing.T) {
	down := fakeAPI(t, 429, nil, 0, false, nil)
	defer down.Close()
	var body map[string]any
	up := fakeAPI(t, 200, []string{"hello ", "world"}, 7, false, &body)
	defer up.Close()
	ps := Providers{"a": New("a", down.URL, "k", true), "b": New("b", up.URL, "k", true)}

	var got strings.Builder
	thought := 0
	model, u, err := ps.Generate(context.Background(), []string{"missing:x", "a:first", "b:@cf/meta/second#nothink"},
		[]Msg{{Role: "user", Content: "hi"}}, 50, collect(&got, &thought))
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "hello world" || model != "b:@cf/meta/second#nothink" || RefModel(model) != "@cf/meta/second" || u.OutputTokens != 7 || thought != 1 {
		t.Fatalf("got %q model=%s usage=%d thought=%d", got.String(), model, u.OutputTokens, thought)
	}
	if ShortModel(RefModel(model)) != "second" {
		t.Fatal(ShortModel(RefModel(model)))
	}
	kw, _ := body["chat_template_kwargs"].(map[string]any)
	if body["model"] != "@cf/meta/second" || kw["enable_thinking"] != false {
		t.Fatalf("#nothink not applied: %v", body)
	}
}

func TestPerChunkUsageCountsOnlyVisibleText(t *testing.T) {
	var body map[string]any
	srv := fakeAPI(t, 200, []string{"a", "b", "c"}, 0, true, &body)
	defer srv.Close()
	var got strings.Builder
	thought := 0
	_, u, err := Providers{"w": New("w", srv.URL, "k", false)}.Generate(context.Background(), []string{"w:m#low"}, nil, 10, collect(&got, &thought))
	if err != nil {
		t.Fatal(err)
	}
	if u.OutputTokens != 3 {
		t.Fatalf("usage %d, want 3 (the reasoning chunk must not count)", u.OutputTokens)
	}
	if body["reasoning_effort"] != "low" || body["stream_options"] != nil {
		t.Fatalf("request body %v", body)
	}
}

func TestGenerateNoProviders(t *testing.T) {
	var sb strings.Builder
	n := 0
	_, _, err := Providers{}.Generate(context.Background(), []string{"groq:x"}, nil, 10, collect(&sb, &n))
	if err != ErrNoProviders {
		t.Fatalf("got %v", err)
	}
}

func TestSilentProviderIsSkipped(t *testing.T) {
	old := FirstTokenTimeout
	FirstTokenTimeout = 100 * time.Millisecond
	defer func() { FirstTokenTimeout = old }()
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done() // never sends a token
	}))
	defer silent.Close()
	up := fakeAPI(t, 200, []string{"ok"}, 0, false, nil)
	defer up.Close()
	var got strings.Builder
	n := 0
	start := time.Now()
	ref, _, err := Providers{"s": New("s", silent.URL, "k", false), "u": New("u", up.URL, "k", false)}.
		Generate(context.Background(), []string{"s:m", "u:m"}, nil, 10, collect(&got, &n))
	if err != nil || ref != "u:m" || got.String() != "ok" {
		t.Fatalf("ref=%s got=%q err=%v", ref, got.String(), err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("did not move on quickly")
	}
}

func TestGatewayHeadersAreSent(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("cf-aig-gateway-id")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	p := New("w", srv.URL, "k", false)
	p.Headers = map[string]string{"cf-aig-gateway-id": "poof"}
	var sb strings.Builder
	n := 0
	if _, _, err := (Providers{"w": p}).Generate(context.Background(), []string{"w:m"}, nil, 5, collect(&sb, &n)); err != nil || got != "poof" {
		t.Fatalf("header %q err %v", got, err)
	}
}

func TestGatewayStoredKeysSendNoProviderKey(t *testing.T) {
	var auth, gwAuth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, gwAuth, path = r.Header.Get("Authorization"), r.Header.Get("cf-aig-authorization"), r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg, err := config.Parse(poof.DefaultConfig, func(k string) (string, bool) {
		v, ok := map[string]string{"CF_ACCOUNT_ID": "acct", "POOF_AI_GATEWAY": "poof", "POOF_AI_GATEWAY_TOKEN": "gt",
			"POOF_GATEWAY_KEYS": "openrouter, groq", "POOF_GATEWAY_KEY_ALIAS": "poof-gateway", "POOF_KILO": "off"}[k]
		return v, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	ps := FromConfig(cfg)
	if ps["openrouter"].Headers["cf-aig-byok-alias"] != "poof-gateway" {
		t.Fatal("stored-key alias not sent")
	}
	if ps["openrouter"] == nil || ps["groq"] == nil || ps["cerebras"] != nil {
		t.Fatalf("providers %v", ps.Names())
	}
	if !strings.HasSuffix(ps["openrouter"].BaseURL, "/acct/poof/openrouter") {
		t.Fatalf("base %s", ps["openrouter"].BaseURL)
	}
	p := ps["groq"]
	p.BaseURL = srv.URL + "/groq"
	var sb strings.Builder
	n := 0
	if _, _, err := (Providers{"groq": p}).Generate(context.Background(), []string{"groq:m"}, nil, 5, collect(&sb, &n)); err != nil {
		t.Fatal(err)
	}
	if auth != "" || gwAuth != "Bearer gt" || path != "/groq/chat/completions" {
		t.Fatalf("auth=%q gw=%q path=%q", auth, gwAuth, path)
	}
}

func TestFailedModelGoesToTheBack(t *testing.T) {
	models = newHealth()
	defer func() { models = newHealth() }()
	calls := map[string]int{}
	count := func(name string, srv *httptest.Server) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls[name]++
			srv.Config.Handler.ServeHTTP(w, r)
		}))
	}
	down := fakeAPI(t, 500, nil, 0, false, nil)
	defer down.Close()
	empty := fakeAPI(t, 200, nil, 0, false, nil) // streams only reasoning, never text
	defer empty.Close()
	up := fakeAPI(t, 200, []string{"ok"}, 0, false, nil)
	defer up.Close()
	d, e, u := count("d", down), count("e", empty), count("u", up)
	defer d.Close()
	defer e.Close()
	defer u.Close()
	ps := Providers{"d": New("d", d.URL, "k", false), "e": New("e", e.URL, "k", false), "u": New("u", u.URL, "k", false)}
	chain := []string{"d:m", "e:m", "u:m"}
	retries := 0
	for i := 0; i < 2; i++ {
		var got strings.Builder
		n := 0
		h := collect(&got, &n)
		h.OnRetry = func() { retries++ }
		ref, _, err := ps.Generate(context.Background(), chain, nil, 10, h)
		if err != nil || ref != "u:m" || got.String() != "ok" {
			t.Fatalf("run %d: ref=%s got=%q err=%v", i, ref, got.String(), err)
		}
	}
	if calls["d"] != 1 || calls["e"] != 1 || calls["u"] != 2 {
		t.Fatalf("failed models were tried again first: %v", calls)
	}
	if retries != 2 {
		t.Fatalf("retries %d, want 2", retries)
	}
	if got := Down(); len(got) != 2 {
		t.Fatalf("down %v", got)
	}
	// with every model cooling, the chain is still tried
	ps2 := Providers{"d": ps["d"]}
	if _, _, err := ps2.Generate(context.Background(), []string{"d:m"}, nil, 10, collect(&strings.Builder{}, new(int))); err == nil || calls["d"] != 2 {
		t.Fatalf("cooling-only chain not tried: err=%v calls=%v", err, calls)
	}
}

func TestTierSortsByLiveSpeed(t *testing.T) {
	models = newHealth()
	defer func() { models = newHealth() }()
	models.ok("p:slow", 3, 20)    // 3s + 300/20 = 18s
	models.ok("p:fast", 0.5, 150) // 2.5s
	models.ok("p:best", 9, 10)
	models.fail("p:dead")
	got := models.order([]string{"p:best", Tier, "p:slow#low", "p:dead", "p:fast", "p:new", Tier, "p:last"})
	want := []string{"p:best", "p:new", "p:fast", "p:slow#low", "p:last", "p:dead"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if sp := Speeds()["p:fast"]; sp.Seen != 1 || sp.TPS != 150 {
		t.Fatalf("speeds %+v", sp)
	}
}

func TestProviderOptionsReplaceDefaults(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	p := New("z", srv.URL, "k", false)
	p.Options = map[string]map[string]any{"nothink": {"thinking": map[string]any{"type": "disabled"}}}
	var sb strings.Builder
	n := 0
	if _, _, err := (Providers{"z": p}).Generate(context.Background(), []string{"z:m#nothink"}, nil, 5, collect(&sb, &n)); err != nil {
		t.Fatal(err)
	}
	if _, def := body["chat_template_kwargs"]; def || body["thinking"] == nil {
		t.Fatalf("body %v", body)
	}
}

func TestOverthinkingModelGivesWay(t *testing.T) {
	models = newHealth()
	defer func() { models = newHealth() }()
	old := ThinkTimeout
	ThinkTimeout = 300 * time.Millisecond
	defer func() { ThinkTimeout = old }()
	// streams reasoning forever, never a word of answer
	thinker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			if _, err := fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"hmm \"}}]}\n\n"); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}))
	defer thinker.Close()
	up := fakeAPI(t, 200, []string{"ok"}, 0, false, nil)
	defer up.Close()
	ps := Providers{"t": New("t", thinker.URL, "k", false), "u": New("u", up.URL, "k", false)}
	var sb strings.Builder
	n := 0
	t0 := time.Now()
	used, _, err := ps.Generate(context.Background(), []string{"t:m", "u:m"}, nil, 5, collect(&sb, &n))
	if err != nil || used != "u:m" || sb.String() != "ok" || time.Since(t0) > 3*time.Second {
		t.Fatalf("used=%s text=%q err=%v after %s", used, sb.String(), err, time.Since(t0))
	}
}

func TestRateLimitBenchesTheWholeProvider(t *testing.T) {
	models = newHealth()
	defer func() { models = newHealth() }()
	calls := 0
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Retry-After", "3600")
		http.Error(w, "daily limit", http.StatusTooManyRequests)
	}))
	defer limited.Close()
	up := fakeAPI(t, 200, []string{"ok"}, 0, false, nil)
	defer up.Close()
	ps := Providers{"or": New("or", limited.URL, "k", false), "u": New("u", up.URL, "k", false)}
	var sb strings.Builder
	n := 0
	if _, _, err := ps.Generate(context.Background(), []string{"or:a", "u:m"}, nil, 5, collect(&sb, &n)); err != nil {
		t.Fatal(err)
	}
	// another model on the same provider is not tried first: the provider sits out
	sb.Reset()
	used, _, err := ps.Generate(context.Background(), []string{"or:b", "u:m"}, nil, 5, collect(&sb, &n))
	if err != nil || used != "u:m" || calls != 1 {
		t.Fatalf("used=%s calls=%d err=%v", used, calls, err)
	}
	if l := Limited()["or"]; l.Count != 1 || time.Until(l.Until) < 59*time.Minute {
		t.Fatalf("limit %+v", l)
	}
}

func TestLengthCutIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half an ans\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	var sb strings.Builder
	n := 0
	_, u, err := (Providers{"p": New("p", srv.URL, "k", false)}).Generate(context.Background(), []string{"p:m"}, nil, 5, collect(&sb, &n))
	if err != nil || !u.Cut {
		t.Fatalf("cut=%v err=%v", u.Cut, err)
	}
}
