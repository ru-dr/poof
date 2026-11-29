// Package server wires the http routes: the embedded ui, the streaming answer api and its helpers.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"log"
	"math"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"poof/internal/answer"
	"poof/internal/cache"
	"poof/internal/config"
	"poof/internal/fetch"
	"poof/internal/fund"
	"poof/internal/limit"
	"poof/internal/llm"
	"poof/internal/modes"
	"poof/internal/router"
	"poof/internal/search"
	"poof/internal/session"
	"poof/internal/stats"
	"poof/web"
)

// Version is set at build time: go build -ldflags "-X poof/internal/server.Version=1.2.3"
var Version = "0.1.0"

type Server struct {
	cfg       config.Config
	providers llm.Providers
	searcher  answer.Searcher
	fetcher   answer.PageFetcher
	router    *router.Clairic                // nil when cloudflare is not configured; the chat-model check is used instead
	decided   *cache.Cache[*router.Decision] // recent classifier decisions, keyed by what it read
	classify  *limit.Daily                   // classifier calls left today
	images    ImageFetcher
	imgSem    chan struct{}
	stats     *stats.Counter
	limiter   *limit.Limiter
	daily     *limit.Daily
	sessions  *session.Sessions
	cache     *cache.Cache[*cached]
	fund      *fund.Fund
	sem       chan struct{}
	static    http.Handler
	now       func() time.Time

	emptyStreak atomic.Int64 // questions in a row whose web search found nothing
}

// cached is a finished answer kept for replay.
type cached struct {
	sources  []answer.Source
	text     string
	model    string
	provider string
	ref      string
}

// Deps lets tests swap the outside world (search, page fetching, model providers).
type Deps struct {
	Providers llm.Providers
	Searcher  answer.Searcher
	Fetcher   answer.PageFetcher
	Images    ImageFetcher // nil: taken from Fetcher when it can fetch images
	Router    *router.Clairic
}

// ImageFetcher downloads a preview image for the image proxy.
type ImageFetcher interface {
	Image(ctx context.Context, url string) ([]byte, string, error)
}

func New(cfg config.Config) (*Server, error) {
	return NewWith(cfg, Deps{
		Providers: llm.FromConfig(cfg),
		Searcher:  search.New(cfg.Search.SearxURL),
		Fetcher:   fetch.New(cfg.Site.URL),
		Router:    router.New(cfg.Routing.Classifier, modes.Kinds, modes.KindsHelp()),
	})
}

func NewWith(cfg config.Config, d Deps) (*Server, error) {
	if cfg.Server.ThinkLimit > 0 {
		llm.ThinkTimeout = time.Duration(cfg.Server.ThinkLimit)
	}
	if err := modes.Configure(cfg); err != nil {
		return nil, err
	}
	answer.Configure(cfg)
	sub, err := fs.Sub(web.FS, ".")
	if err != nil {
		return nil, err
	}
	if len(d.Providers) == 0 {
		log.Print("warning: no model api keys set; every answer will fail")
	}
	return &Server{
		cfg:       cfg,
		providers: d.Providers,
		searcher:  d.Searcher,
		fetcher:   d.Fetcher,
		router:    d.Router,
		decided:   cache.New[*router.Decision](10*time.Minute, 2000),
		classify:  limit.NewDaily(cfg.Routing.Classifier.DailyMax),
		images:    imagesFrom(d),
		imgSem:    make(chan struct{}, 8),
		stats:     stats.New(),
		limiter:   limit.New(cfg.Server.RatePerMin),
		daily:     limit.NewDaily(cfg.Server.DailyMax),
		sessions:  session.New(cfg.BotCheck.Secret, cfg.SessionKey),
		cache:     cache.New[*cached](time.Duration(cfg.Server.CacheTTL), cfg.Server.CacheMax),
		fund:      fund.New(cfg.Fund.Goal, cfg.Fund.Raised, cfg.Fund.OpenCollective),
		sem:       make(chan struct{}, max(1, cfg.Server.MaxConcurrent)),
		static:    staticHandler(sub, cfg.Site),
		now:       time.Now,
	}, nil
}

// Background starts the sweepers and the funding refresh; they stop with ctx.
func (s *Server) Background(ctx context.Context) {
	go s.limiter.Sweep(ctx)
	go s.cache.Sweep(ctx)
	go s.decided.Sweep(ctx)
	go s.fund.Refresh(ctx)
	go s.stats.LogEvery(ctx, time.Hour)
}

func (s *Server) trustCF() bool { return s.cfg.Server.TrustCF.Or(false) }

func (s *Server) ProviderNames() string {
	if n := s.providers.Names(); len(n) > 0 {
		return strings.Join(n, ", ")
	}
	return "none"
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/ask", s.handleAsk)
	mux.HandleFunc("POST /api/session", s.handleSession)
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("GET /api/fund", s.handleFund)
	mux.HandleFunc("GET /api/stats", s.handleStats)
	mux.HandleFunc("GET /api/img", s.handleImage)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.Handle("GET /", s.static)
	return securityHeaders(accessLog(mux))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// handleConfig tells the page what it needs at boot and what /poof shows: version, providers, the model that
// leads each mode on this server, and which router and search engine are in use. no keys, no internals.
func (s *Server) handleConfig(w http.ResponseWriter, _ *http.Request) {
	var providers []string
	for _, n := range s.providers.Names() {
		providers = append(providers, s.providers.Label(n))
	}
	leads := map[string]map[string]string{}
	for _, id := range modes.Order {
		m, _ := modes.Get(id)
		for _, ref := range m.Chain {
			name, _, _ := strings.Cut(strings.SplitN(ref, "#", 2)[0], ":")
			if s.providers[name] != nil {
				leads[id] = map[string]string{"model": llm.ShortModel(llm.RefModel(ref)), "provider": s.providers.Label(name)}
				break
			}
		}
	}
	// every model this server can actually reach, grouped by provider, in chain order
	seen := map[string]bool{}
	models := map[string][]string{}
	for _, id := range modes.Order {
		m, _ := modes.Get(id)
		for _, ref := range append(append([]string{}, m.Chain...), m.CiteChain...) {
			name, _, _ := strings.Cut(strings.SplitN(ref, "#", 2)[0], ":")
			short := llm.ShortModel(llm.RefModel(ref))
			if s.providers[name] == nil || seen[name+short] {
				continue
			}
			seen[name+short] = true
			models[s.providers.Label(name)] = append(models[s.providers.Label(name)], short)
		}
	}
	routerName := "word rules + chat check"
	if s.router != nil {
		routerName = "classifier + word rules"
	}
	type modeInfo struct {
		ID   string `json:"id"`
		Desc string `json:"desc"`
		Auto bool   `json:"auto"`
	}
	var ms []modeInfo
	for _, id := range modes.Order {
		m, _ := modes.Get(id)
		ms = append(ms, modeInfo{ID: m.ID, Desc: m.Description, Auto: m.Auto})
	}
	w.Header().Set("Cache-Control", "no-cache") // a restart with new keys or models shows up on the next load
	writeJSON(w, http.StatusOK, map[string]any{
		"models":            models,
		"turnstile_sitekey": s.cfg.BotCheck.Sitekey,
		"name":              s.cfg.Site.Name,
		"modes":             ms,
		"costs":             s.cfg.Fund.Costs,
		"version":           Version,
		"providers":         providers,
		"router":            routerName,
		"search":            "private searxng",
		"leads":             leads,
		"links":             map[string]string{"donate": s.cfg.Fund.DonateURL, "sponsor": s.cfg.Fund.SponsorURL, "issues": s.cfg.Fund.IssuesURL},
	})
}

func (s *Server) handleFund(w http.ResponseWriter, _ *http.Request) {
	raised, goal := s.fund.Get()
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeJSON(w, http.StatusOK, map[string]any{"raised": math.Round(raised), "goal": math.Round(goal), "currency": "USD"})
}

// handleStats shows the routing counters to whoever holds POOF_STATS_TOKEN; without a token it does not exist.
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	want := s.cfg.Server.StatsToken
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		http.NotFound(w, r)
		return
	}
	n, up := s.stats.Snapshot()
	used, capped := s.daily.Used()
	raised, goal := s.fund.Get()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"version": Version, "since_seconds": int(up.Seconds()), "counts": n, "averages": s.stats.Averages(),
		"daily":               map[string]int{"used": used, "max": capped},
		"classifier":          classifierStats(s.classify),
		"busy":                map[string]int{"now": len(s.sem), "max": cap(s.sem)},
		"cache":               map[string]int{"entries": s.cache.Len(), "max": s.cfg.Server.CacheMax},
		"fund":                map[string]float64{"raised": math.Round(raised), "goal": math.Round(goal)},
		"providers":           s.providers.Names(),
		"router":              s.router != nil,
		"models_down":         llm.Down(),
		"rate_limits":         llm.Limited(),
		"search_empty_streak": s.emptyStreak.Load(),
		"models_live":         llm.Speeds(),
		"memory_mb":           math.Round(float64(mem.Sys)/(1<<20)*10) / 10,
	})
}

// searchAlarm is how many searches in a row may come back empty before poof warns that the search engines are
// probably refusing the server (they answer captchas, or a key was suspended). one empty search is normal.
const searchAlarm = 5

// searchMissed counts a search that found nothing, and logs once when a streak reaches searchAlarm.
func (s *Server) searchMissed() {
	if s.emptyStreak.Add(1) == searchAlarm {
		s.stats.Add("search.alarm")
		log.Printf("warning: web search found nothing for %d questions in a row. the engines may be blocking this server: "+
			"check searxng (docker compose logs searxng) and its engines in deploy/searxng/settings.yml", searchAlarm)
	}
}

func classifierStats(d *limit.Daily) map[string]int {
	used, max := d.Used()
	return map[string]int{"calls_today": used, "max": max}
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	if !s.sessions.Enabled() {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ip := limit.ClientIP(r, s.trustCF())
	if wait := s.limiter.Take(ip, 1); wait > 0 {
		httpError(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		httpError(w, http.StatusBadRequest, "missing token")
		return
	}
	ok, err := s.sessions.Verify(r.Context(), req.Token, ip)
	if err != nil {
		httpError(w, http.StatusBadGateway, "bot check unavailable")
		return
	}
	if !ok {
		httpError(w, http.StatusForbidden, "bot check failed")
		return
	}
	secure := r.TLS != nil || s.trustCF() || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	s.sessions.Issue(w, secure)
	w.WriteHeader(http.StatusNoContent)
}

// staticHandler serves the embedded ui. no directory listings. every file carries a content-hash etag and
// no-cache, so browsers revalidate cheaply (304) and a new build is picked up on the next reload.
func staticHandler(sub fs.FS, site config.Site) http.Handler {
	files := http.FileServerFS(sub)
	etags := map[string]string{}
	_ = fs.WalkDir(sub, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, err := fs.ReadFile(sub, path); err == nil {
				sum := sha256.Sum256(b)
				etags["/"+path] = `"` + hex.EncodeToString(sum[:8]) + `"`
			}
		}
		return nil
	})
	// index.html links every asset as name?v=<hash>, so a changed file is a new url and no browser cache,
	// however old its rules, can serve a stale copy
	index, _ := fs.ReadFile(sub, "index.html")
	// share previews need absolute urls: the page names the site's own
	base := strings.TrimRight(site.URL, "/")
	index = []byte(strings.NewReplacer("{{SITE_URL}}", base, "{{SITE_NAME}}", site.Name).Replace(string(index)))
	page := reAsset.ReplaceAllFunc(index, func(m []byte) []byte {
		sm := reAsset.FindSubmatch(m)
		if strings.HasPrefix(string(sm[2]), "assets/fonts/") {
			return m // the css asks for fonts by their plain path; a versioned preload would download them twice
		}
		if tag, ok := etags["/"+string(sm[2])]; ok {
			return []byte(string(sm[1]) + string(sm[2]) + "?v=" + strings.Trim(tag, `"`) + `"`)
		}
		return m
	})
	sum := sha256.Sum256(page)
	pageTag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/" || p == "/index.html" {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", pageTag)
			if r.Header.Get("If-None-Match") == pageTag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			// a fresh nonce per page view: cloudflare reads it from this header and puts it on the bot-detection
			// script it injects, so that one inline script runs and nothing else inline ever can
			w.Header().Set("Content-Security-Policy", cspWithNonce(newNonce()))
			_, _ = w.Write(page)
			return
		}
		if strings.HasSuffix(p, "/") || strings.HasSuffix(p, ".go") || strings.HasSuffix(p, ".md") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		if tag, ok := etags[p]; ok {
			w.Header().Set("ETag", tag)
		}
		files.ServeHTTP(w, r)
	})
}

var reAsset = regexp.MustCompile(`((?:src|href)=")(assets/[^"?]+)"`)

// the page loads nothing from other sites except the turnstile bot check.
const csp = "default-src 'self'; script-src 'self' https://challenges.cloudflare.com; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-src https://challenges.cloudflare.com; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"

func newNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func cspWithNonce(n string) string {
	return strings.Replace(csp, "script-src 'self'", "script-src 'self' 'nonce-"+n+"'", 1)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		// browsers that reached poof over https never try plain http for it again. only this host: other
		// subdomains of the domain may not serve https, so no includeSubDomains and no preload
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// accessLog records method, path, status and time for api calls. never the question, never the ip.
type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(code int)        { r.status = code; r.ResponseWriter.WriteHeader(code) }
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api/img" { // images: many per answer, noise
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}
