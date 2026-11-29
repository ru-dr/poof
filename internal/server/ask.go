package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"poof/internal/answer"
	"poof/internal/cache"
	"poof/internal/limit"
	"poof/internal/llm"
	"poof/internal/modes"
	"poof/internal/router"
	"poof/internal/text"
)

const (
	maxQuestion = 2000 // runes
	maxContext  = 4000 // runes of the previous answer
	answerLimit = 75 * time.Second
	queueWait   = 3 * time.Second
	routerLimit = 2 * time.Second
)

type askReq struct {
	Q       string           `json:"q"`
	Mode    string           `json:"mode"`
	Context *answer.Followup `json:"context"`
	Web     string           `json:"web"` // "on" or "off" forces web search; anything else leaves it to the mode and router
	Retry   *struct {        // set when the user presses retry: how the answer being retried was routed
		Route string `json:"route"`
		Web   bool   `json:"web"`
	} `json:"retry"`
}

// stream writes one json event per sse message and flushes it straight away.
type stream struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func (s *stream) send(v map[string]any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if _, err := s.w.Write(append(append([]byte("data: "), b...), '\n', '\n')); err != nil {
		return err
	}
	return s.rc.Flush()
}

// handleAsk answers one question as a server-sent event stream:
// mode → status… → sources → token… → done | error
func (s *Server) handleAsk(w http.ResponseWriter, r *http.Request) {
	if s.sessions.Enabled() && !s.sessions.Valid(r) {
		httpError(w, http.StatusUnauthorized, "bot check needed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10) // question, previous answer and a few clipped thread turns
	var req askReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "bad request")
		return
	}
	q := strings.TrimSpace(req.Q)
	switch {
	case q == "":
		httpError(w, http.StatusBadRequest, "empty question")
		return
	case utf8.RuneCountInString(q) > maxQuestion:
		httpError(w, http.StatusRequestEntityTooLarge, "question too long")
		return
	}
	prev := req.Context
	if prev != nil {
		prev.Q = text.Clip(strings.TrimSpace(prev.Q), maxQuestion)
		prev.A = text.Clip(prev.A, maxContext)
		prev.Clean()
		if prev.Q == "" || prev.A == "" {
			prev = nil
		}
	}

	m, auto := modes.Pick(req.Mode, q)
	if wait := s.limiter.Take(limit.ClientIP(r, s.trustCF()), m.Weight); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		httpError(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-time.After(queueWait):
		w.Header().Set("Retry-After", "5")
		httpError(w, http.StatusServiceUnavailable, "busy")
		return
	case <-r.Context().Done():
		return
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	out := &stream{w: w, rc: http.NewResponseController(w)}

	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), answerLimit)
	defer cancel()
	if auto && prev == nil && modes.Greeting(q) { // a plain hello needs no model, not even the classifier: instant, and free
		s.stats.Add("answer.greeting")
		_ = out.send(map[string]any{"type": "mode", "mode": m.ID, "auto": auto})
		_ = out.send(map[string]any{"type": "token", "text": s.cfg.Site.Greeting})
		_ = out.send(map[string]any{"type": "done", "model": "poof", "provider": "instant", "route": "rule", "web": false})
		return
	}
	m, path, d := s.route(ctx, m, auto, q, prev)
	if req.Web == "on" || req.Web == "off" {
		m, path = modes.Force(m, req.Web), "manual"
	}
	// "huskies with images", "+ show me pictures": pictures need the web, even when the router said no
	wantImages := req.Web != "off" && s.images != nil && modes.WantsImages(q)
	if wantImages && !m.Search && !m.Read {
		m = modes.Online(m)
	}
	// what to search for, whether the answer must be current, and whether to read into the top hit. the classifier
	// says (any product, any site, follow-ups resolved); without it the config's word rules stand in
	searchText := answer.SearchText(q, prev)
	fresh, open := false, false
	var also []string
	switch {
	case d != nil:
		fresh, open = d.Fresh, d.Open
		if d.Query != "" && !m.Read { // read mode needs the link, which stays in the question
			searchText = d.Query
		}
	case prev == nil:
		fresh, open = modes.Current(q), answer.ReadIntent(q)
		if fresh {
			qs := modes.CurrentQueries(q, s.now())
			searchText, also = qs[0], qs[1:]
		}
	}
	// current answers search the general web (not narrow engines: the it engines read "go" as the word), also limited
	// to the past year, and read a few more pages
	if fresh && (m.Search || m.SearchIf != nil) && !m.Read && req.Web != "off" {
		cp := *m
		cp.Search, cp.SearchIf, cp.Categories, cp.TimeRange, cp.QuerySuffix = true, nil, "general", "", ""
		cp.Pages, cp.AlsoSearch = max(cp.Pages, 5), also
		if len(also) == 0 {
			cp.WideTimeRange = "year"
		}
		m = &cp
	}
	if open && m.Search && !m.Read {
		cp := *m
		cp.OpenTop = true
		m = &cp
	}
	web := m.WantsSearch(searchText) || m.Read
	s.stats.Add("route."+path, "mode."+m.ID, map[bool]string{true: "web.yes", false: "web.no"}[web])
	if req.Retry != nil { // a retry right after a no-web answer is the clearest sign the router got it wrong
		s.stats.Add("retry." + statKey(req.Retry.Route) + "." + map[bool]string{true: "web", false: "noweb"}[req.Retry.Web])
	}
	_ = out.send(map[string]any{"type": "mode", "mode": m.ID, "auto": auto})

	// same question in the same mode, no follow-up context: replay from memory
	key := ""
	if prev == nil && !wantImages { // image answers are not replayed: the pictures come from a separate search
		key = cache.Key(m.ID+map[bool]string{true: "+web", false: "-web"}[web], q) // a no-web answer never replays a web one
		if a, ok := s.cache.Get(key); ok && req.Retry == nil {                     // retry asks for a new answer; it replaces the cached one
			s.stats.Add("answer.cache")
			replay(out, a, path, web)
			return
		}
	}

	if !s.daily.Take() { // cached replays above stay free; only new answers count
		s.stats.Add("daily.capped")
		_ = out.send(map[string]any{"type": "error", "message": "poof has used today's free answers. it resets at 00:00 utc. /fund helps raise the limit."})
		return
	}
	status := func(t string) { _ = out.send(map[string]any{"type": "status", "text": t}) }
	if !m.Search && !m.Read && m.Base() { // a mode that never searches says what it is doing up front
		status(m.Status)
	}
	// a follow-up like "give me real figures" means nothing to a search engine on its own,
	// so the web search (and the relevance check) uses the previous question too
	imagesDone := make(chan []map[string]string, 1)
	if wantImages {
		go func() { imagesDone <- s.findImages(ctx, modes.ImageQuery(searchText)) }()
	} else {
		imagesDone <- nil
	}
	sources, searchFailed, note := answer.Gather(ctx, s.searcher, s.fetcher, m, searchText, status)
	switch {
	case searchFailed:
		s.stats.Add("search.failed")
		s.searchMissed()
	case web && len(sources) == 0 && !m.Read:
		s.stats.Add("search.empty")
		s.searchMissed()
	case web:
		s.stats.Add("search.ok")
		s.emptyStreak.Store(0)
	}
	if ctx.Err() != nil {
		return
	}
	imgs := <-imagesDone
	if len(imgs) > 0 {
		s.stats.Add("answer.images")
		_ = out.send(map[string]any{"type": "images", "images": imgs})
	}
	s.addThumbs(m.ID, sources)
	if len(sources) > 0 {
		_ = out.send(map[string]any{"type": "sources", "sources": sources})
	}
	if m.WantsSearch(q) || m.Read {
		status("writing the answer")
	}

	var body strings.Builder
	var used, via string // the model that actually answered, and where it ran
	prefer := ""
	if prev != nil {
		prefer = prev.Ref
	}
	ref, usage, err := s.providers.Generate(ctx, m.ChainFor(len(sources) > 0, prefer), answer.WithNote(answer.WithImages(answer.Messages(m, q, sources, prev, searchFailed, s.now()), imageTitles(imgs)), note), m.MaxTokens, llm.Hooks{
		OnToken: func(t string) error {
			body.WriteString(t)
			return out.send(map[string]any{"type": "token", "text": t})
		},
		OnThinking: func() { status("thinking") },
		OnRetry:    func() { s.stats.Add("answer.retry"); status("that model is slow right now, trying another") },
		OnModel: func(provider, model string) {
			used = llm.ShortModel(model)
			via = s.providers.Label(provider)
			_ = out.send(map[string]any{"type": "model", "model": used, "provider": via})
		},
	})
	if err != nil {
		if ctx.Err() == nil {
			msg := "every model is busy right now. try again in a moment."
			switch {
			case errors.Is(err, llm.ErrNoProviders):
				msg = "no answer model is configured on this server."
			case body.Len() > 0:
				msg = "the answer was cut off. press retry."
			}
			s.stats.Add(map[bool]string{true: "answer.cut", false: "answer.failed"}[body.Len() > 0])
			log.Printf("answer failed (mode %s): %s", m.ID, text.Clip(err.Error(), 200))
			_ = out.send(map[string]any{"type": "error", "message": msg})
		} else if r.Context().Err() == nil { // our own time limit ran out, the reader is still there: say so
			s.stats.Add("answer.timeout")
			log.Printf("answer timed out (mode %s): %s", m.ID, text.Clip(err.Error(), 200))
			msg := "every model took too long this time. press retry."
			if body.Len() > 0 {
				msg = "the answer took too long and was cut off. press retry."
			}
			_ = out.send(map[string]any{"type": "error", "message": msg})
		}
		return
	}
	if used == "" {
		used = llm.ShortModel(llm.RefModel(ref))
	}
	s.stats.Add("answer.ok", "provider."+llm.RefProvider(ref), "model."+used)
	s.stats.Observe("answer.seconds", time.Since(started).Seconds())
	done := map[string]any{"type": "done", "model": used, "provider": via, "ref": ref, "route": path, "web": web}
	if p := readPage(m, q, sources); p != "" {
		done["page"] = p // the browser sends it back with follow-ups, so they read this page again
	}
	if usage.OutputTokens > 0 {
		done["usage"] = usage
	}
	if usage.Cut { // stopped at its token limit: shown as cut, and never replayed to the next person
		s.stats.Add("answer.cut_by_limit")
		done["cut"] = true
	}
	_ = out.send(done)
	if key != "" && body.Len() > 0 && !usage.Cut {
		s.cache.Put(key, &cached{sources: sources, text: body.String(), model: used, provider: via, ref: ref})
	}
}

// readPage is the page an answer read into: the linked page in read mode, or the top hit of "read the github user x".
func readPage(m *modes.Mode, q string, sources []answer.Source) string {
	if len(sources) == 0 || !(m.Read || m.OpenTop) {
		return ""
	}
	return sources[0].URL
}

func imageTitles(imgs []map[string]string) []string {
	t := make([]string, len(imgs))
	for i, im := range imgs {
		t[i] = im["title"]
	}
	return t
}

func replay(out *stream, a *cached, path string, web bool) {
	if len(a.sources) > 0 {
		_ = out.send(map[string]any{"type": "sources", "sources": a.sources})
	}
	r := []rune(a.text) // in chunks, so the page still renders progressively
	for i := 0; i < len(r); i += 400 {
		_ = out.send(map[string]any{"type": "token", "text": string(r[i:min(i+400, len(r))])})
	}
	_ = out.send(map[string]any{"type": "model", "model": a.model, "provider": "cache"})
	_ = out.send(map[string]any{"type": "done", "model": a.model, "provider": "cache", "ref": a.ref, "route": path, "web": web})
}

// route settles the mode for an auto question. certain word rules win outright; otherwise clairic-flash picks the
// question kind and whether it needs the web. when the router is missing, down or unsure, the word rules and a
// one-word chat check decide. path names which of these decided, for the stats.
// route settles the mode, and reads the question. the classifier (a system-one model) goes first for every
// question: it picks the kind and whether the web is needed, and says whether to read into one page, whether the
// answer must be current, and what to search for. the word rules in the config are only the fallback for when it is
// missing, down or unsure. path names which of these decided, for the stats. d is nil without the classifier.
func (s *Server) route(ctx context.Context, m *modes.Mode, auto bool, q string, prev *answer.Followup) (*modes.Mode, string, *router.Decision) {
	var d *router.Decision
	if s.router != nil {
		state := q
		if prev != nil {
			state = router.State(q, prev.Q, prev.A, prev.Page)
		}
		state = text.Clip(state, 2000)
		key := cache.Key("classify", state)
		if hit, ok := s.decided.Get(key); ok { // the same question a moment ago: same decision, no cost
			s.stats.Add("router.cached")
			cp := *hit
			d = &cp
		} else if !s.classify.Take() {
			s.stats.Add("router.capped") // today's classifier budget is spent: the word rules decide
		} else {
			rctx, cancel := context.WithTimeout(ctx, routerLimit)
			got, err := s.router.Classify(rctx, state)
			cancel()
			if err == nil {
				d = &got
				s.decided.Put(key, &got)
				s.stats.Observe("router.input_tokens", float64(got.InputTokens))
				s.stats.Observe("router.passes", float64(got.Passes))
			} else {
				s.stats.Add("router.error")
				log.Printf("router unavailable, using fallback: %s", text.Clip(err.Error(), 160))
			}
		}
	}
	if !auto {
		return m, "chosen", d
	}
	// a link in the question is read; a follow-up in a thread that started from a link ("what is plip, give me the
	// link" after reading a profile) reads that site again and follows its links
	if modes.URL.MatchString(q) {
		if rm, ok := modes.ReadMode(); ok {
			return rm, "link", d
		}
	}
	// the classifier says whether the follow-up is about that page ("what is plip" yes, "weather in boston" no);
	// without it, a follow-up in a link thread is taken to be about the page
	if prev != nil && !modes.AboutPoof(q) && (prev.Page != "" || modes.URL.MatchString(prev.Q)) && (d == nil || d.AboutPage) {
		if rm, ok := modes.ReadMode(); ok {
			return rm, "thread", d
		}
	}
	if d != nil {
		path := "router"
		if km, ok := modes.ForKind(d.Kind); ok {
			m = km
		} else {
			path = "router-rules" // router unsure of the kind: the word rules picked the mode
			s.stats.Add("router.unsure_kind")
		}
		if d.Fresh || d.Open {
			d.Web = true // current facts and named pages are on the web, whatever the kind
		}
		return applyWeb(m, d.Web), path, d
	}
	if modes.Firm(q) {
		return m, "rule", nil
	}
	if modes.Unsure(m, auto) {
		rctx, cancel := context.WithTimeout(ctx, routerLimit)
		defer cancel()
		return applyWeb(m, s.chatNeedsWeb(rctx, text.Clip(answer.SearchText(q, prev), 600))), "fallback", nil
	}
	return m, "rule", nil
}

// applyWeb switches search off (or, for code, on) to follow a web decision, except for modes that are the web.
func applyWeb(m *modes.Mode, web bool) *modes.Mode {
	switch {
	case m.NeedsWebAlways() || !m.Search:
		return m
	case !web:
		return modes.OfflineFor(m) // its offline mode (quick → raw), or the same mode without search
	case m.SearchIf != nil:
		return modes.Online(m) // e.g. a code question the router says needs current docs
	}
	return m
}

// statKey keeps client-sent labels to a known set, so nobody can stuff the counters with junk keys.
func statKey(route string) string {
	switch route {
	case "chosen", "rule", "router", "router-rules", "fallback", "manual", "thread", "link":
		return route
	}
	return "other"
}

// chatNeedsWeb is the fallback check: one word from a small chat model. failure or slowness means yes.
func (s *Server) chatNeedsWeb(ctx context.Context, q string) bool {
	var out strings.Builder
	_, _, err := s.providers.Generate(ctx, modes.RouterChain,
		[]llm.Msg{{Role: "system", Content: modes.RouterPrompt}, {Role: "user", Content: q}}, 4,
		llm.Hooks{OnToken: func(t string) error { out.WriteString(t); return nil }})
	if err != nil {
		return true
	}
	return !strings.Contains(strings.ToLower(out.String()), "none")
}
