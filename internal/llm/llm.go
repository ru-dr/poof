// Package llm streams chat completions from any openai-compatible api and walks a fallback chain of models.
package llm

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"poof/internal/config"
	"poof/internal/text"
)

type Msg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Usage struct {
	OutputTokens int  `json:"output_tokens"`
	Cut          bool `json:"cut,omitempty"` // the model stopped at its token limit, mid-answer
}

type ProviderError struct {
	Status     int
	Body       string
	RetryAfter time.Duration // from the Retry-After header, when the provider sent one
}

func (e *ProviderError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Body) }

var ErrNoProviders = errors.New("no model provider is configured or available")

// FirstTokenTimeout is how long a provider may stay silent before the next model in the chain is tried.
var FirstTokenTimeout = 8 * time.Second

// ThinkTimeout is how long a model may think (stream reasoning) without writing any answer before the next model is
// tried. nothing has reached the reader yet, so the switch is invisible; without it a model that thinks for minutes
// used up the whole answer time and the reader got nothing.
var ThinkTimeout = 25 * time.Second

type Provider struct {
	Name    string
	Label   string // shown to people
	BaseURL string
	Key     string
	Usage   bool                      // accepts stream_options.include_usage
	Headers map[string]string         // sent on every request (gateway routing and auth)
	Options map[string]map[string]any // request fields per "#option", replacing the defaults
	c       *http.Client
}

// Providers maps provider names to clients. a provider that is not configured is left out.
type Providers map[string]*Provider

// FromConfig builds every active provider in the config. providers with a gateway_path go through the gateway
// when one is configured; those whose keys are stored there send only the gateway's own headers.
func FromConfig(c config.Config) Providers {
	hc := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 20 * time.Second, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}}
	ps := Providers{}
	gw := c.Gateway
	for name, pc := range c.Providers {
		if ok, why := pc.Active(name, gw); !ok {
			if why != "no api key" && why != "disabled" {
				log.Printf("provider %s skipped: %s", name, why)
			}
			continue
		}
		p := &Provider{Name: name, Label: cmp.Or(pc.Label, name), BaseURL: strings.TrimRight(pc.BaseURL, "/"),
			Usage: pc.Usage, Headers: clean(pc.Headers), Options: pc.Options, c: hc}
		if pc.APIKey != nil {
			p.Key = *pc.APIKey
		}
		if gw.On() && pc.GatewayPath != "" {
			p.BaseURL = strings.TrimRight(gw.URL, "/") + pc.GatewayPath
			maps.Copy(p.Headers, clean(gw.Headers))
			if gw.Stored(name) { // the gateway adds the provider key itself; no provider key sits on the server
				p.Key = ""
				maps.Copy(p.Headers, clean(gw.StoredKeyHeaders))
			}
		}
		ps[name] = p
	}
	return ps
}

// clean copies headers, leaving out empty values (an unset ${VAR}).
func clean(h map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range h {
		if v = strings.TrimSpace(v); v != "" && v != "Bearer" {
			out[k] = v
		}
	}
	return out
}

// New builds a provider by hand (used by tests and custom setups).
func New(name, baseURL, key string, usage bool) *Provider {
	return &Provider{Name: name, BaseURL: strings.TrimRight(baseURL, "/"), Key: key, Usage: usage, c: http.DefaultClient}
}

func (ps Providers) Names() []string {
	var n []string
	for k := range ps {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// Option tweaks a request, set per model with a "#" suffix in a chain ref:
//
//	#nothink  turn chain-of-thought off (glm, qwen: chat_template_kwargs.enable_thinking=false)
//	#low      reasoning_effort=low (gpt-oss and other reasoning models)
type Option string

// Hooks receive streamed text. OnModel fires once, as soon as a model starts responding, with the model the
// provider says it used (a router like openrouter/free names the real one). OnThinking fires at most once.
type Hooks struct {
	OnToken    func(string) error
	OnThinking func()
	OnModel    func(provider, model string)
	OnRetry    func() // a model failed before answering and the next one is being tried
}

// Cooldown is how long a model that failed before answering (timeout, error, empty reply) goes to the back of
// every chain. a dead model then costs one person one timeout, not every person a timeout each.
var Cooldown = 3 * time.Minute

// LimitCooldown is how long a provider that said "rate limited" (429) sits out when it does not say for how long.
// free tiers have daily caps (openrouter: 50 requests a day), so asking again every few minutes only wastes time.
var LimitCooldown = 15 * time.Minute

type health struct {
	mu      sync.Mutex
	down    map[string]time.Time // ref or "provider:" → until when it sits out
	live    map[string]*speed    // ref → how fast it has been lately
	limited map[string]*limitHit // provider → its rate limit answers
}

type limitHit struct {
	Count int       `json:"count"`
	Last  time.Time `json:"last"`
	Until time.Time `json:"until"`
}

// speed is a moving average of what people actually waited: seconds to the first word and words per second after it
type speed struct {
	TTFT  float64 `json:"ttft_s"`
	TPS   float64 `json:"tok_s"`
	Seen  int     `json:"answers"`
	Fails int     `json:"fails"`
}

func newHealth() *health {
	return &health{down: map[string]time.Time{}, live: map[string]*speed{}, limited: map[string]*limitHit{}}
}

var models = newHealth()

func (h *health) stat(ref string) *speed {
	sp := h.live[ref]
	if sp == nil {
		sp = &speed{}
		h.live[ref] = sp
	}
	return sp
}

func (h *health) fail(ref string) {
	h.mu.Lock()
	h.down[ref] = time.Now().Add(Cooldown)
	h.stat(ref).Fails++
	h.mu.Unlock()
}

// limit benches a whole provider: its rate limits cover every model it serves.
func (h *health) limit(provider string, wait time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	until := time.Now().Add(wait)
	h.down[provider+":"] = until
	l := h.limited[provider]
	if l == nil {
		l = &limitHit{}
		h.limited[provider] = l
	}
	l.Count++
	l.Last, l.Until = time.Now(), until
}

func (h *health) ok(ref string, ttft, tps float64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.down, ref)
	sp := h.stat(ref)
	const a = 0.3 // recent answers count most
	if sp.Seen == 0 {
		sp.TTFT, sp.TPS = ttft, tps
	} else {
		sp.TTFT = (1-a)*sp.TTFT + a*ttft
		if tps > 0 {
			sp.TPS = (1-a)*sp.TPS + a*tps
		}
	}
	sp.Seen++
}

// wait estimates the seconds a typical answer (~300 tokens) takes on ref. unmeasured models score 0, so each one
// gets tried once and measured instead of never being picked.
func (h *health) wait(ref string) float64 {
	sp := h.live[ref]
	if sp == nil || sp.Seen == 0 {
		return 0
	}
	t := sp.TTFT
	if sp.TPS > 0 {
		t += 300 / sp.TPS
	}
	return t
}
func (h *health) cooling(ref string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, k := range []string{ref, RefProvider(ref) + ":"} {
		if until, bad := h.down[k]; bad {
			if time.Now().Before(until) {
				return true
			}
			delete(h.down, k)
		}
	}
	return false
}

// Tier separates groups in a chain: models in an earlier tier are better at the mode's job; inside a tier they
// are about as good, so the one that has been fastest lately goes first.
const Tier = "|"

// order sorts a chain for one request: tiers stay in order, each tier is sorted by live speed, and models in
// cooldown go to the very end, so they are still tried when everything else fails
func (h *health) order(chain []string) []string {
	var live, cold, tier []string
	flush := func() {
		h.mu.Lock()
		slices.SortStableFunc(tier, func(a, b string) int {
			ra, _, _ := strings.Cut(a, "#")
			rb, _, _ := strings.Cut(b, "#")
			return cmp.Compare(h.wait(ra), h.wait(rb))
		})
		h.mu.Unlock()
		live = append(live, tier...)
		tier = nil
	}
	for _, full := range chain {
		if full == Tier {
			flush()
			continue
		}
		ref, _, _ := strings.Cut(full, "#")
		if h.cooling(ref) {
			cold = append(cold, full)
		} else {
			tier = append(tier, full)
		}
	}
	flush()
	return append(live, cold...)
}

// Speeds reports the live speed of every model that has answered or failed, for /api/stats.
func Speeds() map[string]speed {
	models.mu.Lock()
	defer models.mu.Unlock()
	out := make(map[string]speed, len(models.live))
	for ref, sp := range models.live {
		v := *sp
		v.TTFT, v.TPS = math.Round(v.TTFT*100)/100, math.Round(v.TPS)
		out[ref] = v
	}
	return out
}

// Down lists the models currently in cooldown, for /api/stats.
func Down() []string {
	models.mu.Lock()
	defer models.mu.Unlock()
	var out []string
	for ref, until := range models.down {
		if time.Now().Before(until) {
			out = append(out, ref)
		}
	}
	sort.Strings(out)
	return out
}

// Limited reports each provider's rate-limit answers since start, for /api/stats: how often, the last one, and until
// when it sits out. it shows how early in the day a free daily cap runs out.
func Limited() map[string]limitHit {
	models.mu.Lock()
	defer models.mu.Unlock()
	out := map[string]limitHit{}
	for p, l := range models.limited {
		out[p] = *l
	}
	return out
}

// Label is the name shown to people for provider name.
func (ps Providers) Label(name string) string {
	if p := ps[name]; p != nil && p.Label != "" {
		return p.Label
	}
	return name
}

// Stream sends one chat completion and calls the hooks as text arrives.
func (p *Provider) Stream(ctx context.Context, model string, opt Option, msgs []Msg, maxTokens int, h Hooks) (Usage, error) {
	body := map[string]any{"model": model, "messages": msgs, "stream": true, "max_tokens": maxTokens, "temperature": 0.3}
	if p.Usage {
		body["stream_options"] = map[string]bool{"include_usage": true}
	}
	if fields, ok := p.Options[string(opt)]; ok { // this provider spells the option its own way
		maps.Copy(body, fields)
	} else {
		switch opt {
		case "nothink":
			body["chat_template_kwargs"] = map[string]bool{"enable_thinking": false}
		case "low", "medium", "high":
			body["reasoning_effort"] = string(opt)
		}
	}
	buf, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return Usage{}, err
	}
	if p.Key != "" { // empty with gateway-stored keys: the gateway adds the provider key itself
		req.Header.Set("Authorization", "Bearer "+p.Key)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range p.Headers {
		req.Header.Set(k, v)
	}
	res, err := p.c.Do(req)
	if err != nil {
		return Usage{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		pe := &ProviderError{Status: res.StatusCode, Body: strings.TrimSpace(string(b))}
		if secs, err := strconv.Atoi(strings.TrimSpace(res.Header.Get("Retry-After"))); err == nil && secs > 0 {
			pe.RetryAfter = time.Duration(secs) * time.Second
		}
		return Usage{}, pe
	}

	// usage arrives either once at the end (openai style, empty choices) or on every chunk (workers ai).
	// for tok/s we want visible output, so per-chunk counts are summed only for chunks that carry text.
	var final, visible int
	cut := false
	thinking, announced := false, false
	announce := func(m string) {
		if announced {
			return
		}
		announced = true
		if m == "" {
			m = model
		}
		if h.OnModel != nil {
			h.OnModel(p.Name, m)
		}
	}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk struct {
			Model   string `json:"model"`
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					Reasoning        string `json:"reasoning"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				CompletionTokens int `json:"completion_tokens"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil {
			return Usage{}, errors.New(chunk.Error.Message)
		}
		hasText := false
		for _, c := range chunk.Choices {
			if c.FinishReason == "length" || c.FinishReason == "max_tokens" {
				cut = true
			}
			if c.Delta.Content != "" {
				hasText = true
				announce(chunk.Model)
				if err := h.OnToken(c.Delta.Content); err != nil {
					return Usage{}, err
				}
			} else if !thinking && (c.Delta.Reasoning != "" || c.Delta.ReasoningContent != "") {
				thinking = true
				announce(chunk.Model)
				if h.OnThinking != nil {
					h.OnThinking()
				}
			}
		}
		if chunk.Usage != nil {
			if len(chunk.Choices) == 0 {
				final = chunk.Usage.CompletionTokens
			} else if hasText {
				visible += chunk.Usage.CompletionTokens
			}
		}
	}
	u := Usage{OutputTokens: visible, Cut: cut}
	if u.OutputTokens == 0 {
		u.OutputTokens = final
	}
	return u, sc.Err()
}

// RefModel returns the model part of a "provider:model[#option]" ref.
func RefModel(ref string) string {
	ref, _, _ = strings.Cut(ref, "#")
	_, m, _ := strings.Cut(ref, ":")
	return m
}

// RefProvider returns the provider part of a ref.
func RefProvider(ref string) string {
	p, _, _ := strings.Cut(ref, ":")
	return p
}

// Generate walks a chain of "provider:model[#option]" refs and returns the ref that answered. it moves to the
// next model only while nothing has streamed yet, so the user never sees two answers glued together.
func (ps Providers) Generate(ctx context.Context, chain []string, msgs []Msg, maxTokens int, h Hooks) (used string, u Usage, err error) {
	var last error
	for _, full := range models.order(chain) {
		ref, opt, _ := strings.Cut(full, "#")
		pname, mname, ok := strings.Cut(ref, ":")
		p := ps[pname]
		if !ok || p == nil {
			continue
		}
		if last != nil && h.OnRetry != nil {
			h.OnRetry()
		}
		// a provider that has said nothing after FirstTokenTimeout is skipped for the next one; once it streams
		// (text or thinking), it gets the rest of the request's time
		var started, alive atomic.Bool
		var chars atomic.Int64
		var firstAt atomic.Int64
		t0 := time.Now()
		actx, acancel := context.WithCancel(ctx)
		stall := time.AfterFunc(FirstTokenTimeout, func() {
			if !alive.Load() {
				acancel()
			}
		})
		var overthought atomic.Bool
		think := time.AfterFunc(ThinkTimeout, func() {
			if !started.Load() {
				overthought.Store(true)
				acancel()
			}
		})
		u, err := p.Stream(actx, mname, Option(opt), msgs, maxTokens, Hooks{
			OnToken: func(t string) error {
				if !started.Swap(true) {
					firstAt.Store(time.Since(t0).Nanoseconds())
				}
				alive.Store(true)
				chars.Add(int64(len(t)))
				return h.OnToken(t)
			},
			OnThinking: func() {
				alive.Store(true)
				if h.OnThinking != nil {
					h.OnThinking()
				}
			},
			OnModel: h.OnModel,
		})
		silent := !alive.Load() && actx.Err() != nil // our own stall timer cut it off, before acancel below
		stall.Stop()
		think.Stop()
		acancel()
		if err == nil && started.Load() {
			ttft := time.Duration(firstAt.Load()).Seconds()
			gen := time.Since(t0).Seconds() - ttft
			tps := 0.0
			if toks := max(float64(u.OutputTokens), float64(chars.Load())/4); gen > 0.2 && toks > 20 {
				tps = toks / gen
			}
			models.ok(ref, ttft, tps)
			return full, u, nil
		}
		if started.Load() || ctx.Err() != nil {
			return full, u, err
		}
		var pe *ProviderError
		switch {
		case errors.As(err, &pe): // the provider said why: keep its answer
		case err == nil:
			err = errors.New("empty answer")
		case overthought.Load():
			err = fmt.Errorf("thought for %s without writing an answer", ThinkTimeout)
		case silent:
			err = fmt.Errorf("no first token after %s", FirstTokenTimeout)
		}
		models.fail(ref)
		if pe != nil && pe.Status == http.StatusTooManyRequests {
			models.limit(pname, max(pe.RetryAfter, LimitCooldown))
		}
		log.Printf("model %s/%s unavailable: %s", pname, mname, text.Clip(err.Error(), 200))
		last = err
	}
	if last == nil {
		last = ErrNoProviders
	}
	return "", Usage{}, last
}

// ShortModel turns "@cf/meta/llama-3.1-8b-instruct-fast" or "openai/gpt-oss-20b" into its last path part.
func ShortModel(m string) string {
	if i := strings.LastIndex(m, "/"); i >= 0 {
		return m[i+1:]
	}
	return m
}
