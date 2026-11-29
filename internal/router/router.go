// Package router reads a question and decides, in a few hundred milliseconds, what kind of question it is and
// whether it needs the web. it speaks the api of cloudflare's clairic-flash, a "system one" model that fills typed fields
// (a boolean and an enum here) and reports how confident it is, instead of writing free text.
// input is ~$0.10 per million tokens and output is free.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"poof/internal/config"
)

// field instructions. shorter ones were tried (2026-11-29): they cost about the same per call and the decisions got
// worse ("why is the sky blue" marked as changing over time), so they stay explicit.
const (
	webInstructions = "True if a good answer needs facts from the internet: news, prices, people, companies, products, versions, " +
		"releases, installation or setup steps for software, places, laws, statistics, recent events, or a specific page, profile, " +
		"repository or site. False for general knowledge, explanations, definitions, advice, writing, translation, maths, code without " +
		"a named library or error, small talk, or questions about the assistant itself."
	openInstructions = "True if the user asks to open, read, look through or explore one specific page, profile, repository, " +
		"document or site, rather than asking a general question."
	freshInstructions = "True if the answer changes with new releases or over time and must be current: the latest or current " +
		"version or release of something, how to install, set up or upgrade a piece of software (the steps change between versions), " +
		"who currently holds a role, current prices or status. False for explanations, history, writing and small talk."
	pageInstructions = "True only if the latest message asks about the page the user was reading earlier, or about something shown " +
		"on it (a project, file, person or link it lists). False if no page was being read, or if the message asks about something " +
		"unrelated to that page, such as the weather, the news or a general question."
	queryInstructions = "The best short web search query to answer the user's latest message. Name the subject explicitly and " +
		"resolve words like it, that or this from the earlier conversation. Keep the words that say what is wanted (latest version, " +
		"install, release notes, reviews, what's new) and drop filler. For a latest version question write '<product> latest version'. " +
		"Empty for small talk."
)

// below these confidences the router is treated as unsure
const (
	MinWebConfidence  = 0.7 // an unsure "no web" searches anyway
	MinKindConfidence = 0.6 // an unsure kind falls back to the word rules
)

type Clairic struct {
	url     string
	token   string
	headers map[string]string
	kinds   []string // question kinds to choose from (routing.kinds)
	help    string   // what each kind means
	c       *http.Client
}

// New returns nil when the classifier is not configured, so callers can fall back to the word rules.
func New(c config.Classifier, kinds []string, help string) *Clairic {
	if !c.On() {
		return nil
	}
	r := NewAt(c.URL, c.Token, kinds, help)
	for k, v := range c.Headers {
		if v != "" {
			r.headers[k] = v
		}
	}
	return r
}

// NewAt points the router at any url (tests).
func NewAt(url, token string, kinds []string, help string) *Clairic {
	return &Clairic{url: url, token: token, headers: map[string]string{}, kinds: kinds, help: help, c: &http.Client{Timeout: 3 * time.Second}}
}

// Decision is the router's answer. Web already applies MinWebConfidence; Kind is "" when the router was unsure.
// Open, Fresh and Query replace word rules: whether to read into one page, whether the answer must be current, and
// what to search for (subject named, follow-up references resolved).
type Decision struct {
	Web            bool
	WebConfidence  float64
	Kind           string
	KindConfidence float64
	Open           bool
	Fresh          bool
	AboutPage      bool // a follow-up about the page the thread was reading
	InputTokens    int  // what the call cost (billed per input token)
	Passes         int
	Query          string
}

// Classify reads the conversation once and returns every decision. state is the latest message, with the earlier
// turn before it for follow-ups (see State).
func (r *Clairic) Classify(ctx context.Context, q string) (Decision, error) {
	body, _ := json.Marshal(map[string]any{
		"model": "clairic-flash",
		"state": q,
		"fields": map[string]any{
			"needs_web":         map[string]any{"type": "boolean", "nullable": false, "instructions": webInstructions},
			"kind":              map[string]any{"type": "enum", "nullable": false, "enum": r.kinds, "instructions": r.help},
			"open_page":         map[string]any{"type": "boolean", "nullable": false, "instructions": openInstructions},
			"changes_over_time": map[string]any{"type": "boolean", "nullable": false, "instructions": freshInstructions},
			"about_page":        map[string]any{"type": "boolean", "nullable": false, "instructions": pageInstructions},
			"search_query":      map[string]any{"type": "text", "knowledge": true, "maxLength": 120, "instructions": queryInstructions},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return Decision{}, err
	}
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	res, err := r.c.Do(req)
	if err != nil {
		return Decision{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 200))
		return Decision{}, fmt.Errorf("clairic status %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	var out struct {
		Result struct {
			Answers map[string]struct {
				Value      json.RawMessage `json:"value"`
				Confidence float64         `json:"confidence"`
			} `json:"answers"`
			Usage struct {
				InputTokens int `json:"input_tokens"`
				Passes      int `json:"passes"`
			} `json:"usage"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&out); err != nil {
		return Decision{}, err
	}
	web, ok := out.Result.Answers["needs_web"]
	var w *bool
	if !ok || json.Unmarshal(web.Value, &w) != nil || w == nil {
		return Decision{}, errors.New("clairic gave no needs_web answer")
	}
	d := Decision{Web: *w, WebConfidence: web.Confidence}
	if !d.Web && d.WebConfidence < MinWebConfidence {
		d.Web = true // unsure "no" → search; a needless search costs seconds, a missing one gives stale answers
	}
	flag := func(name string, min float64) bool {
		var v *bool
		a, ok := out.Result.Answers[name]
		return ok && json.Unmarshal(a.Value, &v) == nil && v != nil && *v && a.Confidence >= min
	}
	d.Open, d.Fresh, d.AboutPage = flag("open_page", 0.6), flag("changes_over_time", 0.6), flag("about_page", 0.6)
	d.InputTokens, d.Passes = out.Result.Usage.InputTokens, out.Result.Usage.Passes
	if a, ok := out.Result.Answers["search_query"]; ok {
		var v string
		if json.Unmarshal(a.Value, &v) == nil {
			d.Query = strings.TrimSpace(v)
		}
	}
	if k, ok := out.Result.Answers["kind"]; ok {
		var kind string
		if json.Unmarshal(k.Value, &kind) == nil && k.Confidence >= MinKindConfidence {
			d.Kind, d.KindConfidence = kind, k.Confidence
		}
	}
	return d, nil
}

// State is what the classifier reads: the latest message, and for a follow-up the turn it follows and the page that
// thread was reading, so "what is plip, give me the link" can become "plip ru-dr github".
func State(q, prevQ, prevA, page string) string {
	if prevQ == "" {
		return q
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Earlier, the user asked: %s\n", clip(prevQ, 300))
	if prevA != "" {
		fmt.Fprintf(&b, "The answer began: %s\n", clip(prevA, 500))
	}
	if page != "" {
		fmt.Fprintf(&b, "They were reading the page %s\n", page)
	}
	fmt.Fprintf(&b, "Latest message: %s", q)
	return b.String()
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
