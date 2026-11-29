// Package bench ranks the answer models for each poof mode. it runs real poof prompts (a live search, the same
// pages for every model, the real system prompt) through every candidate, measures what a reader would wait,
// checks the answer mechanically, asks a strong free model to grade it, and blends that with published
// benchmark scores (internal/modes/scores.json). run it inside the server so speeds match production:
//
//	docker compose -f deploy/compose.yml exec poof /poof bench -runs 2
package bench

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"poof/internal/answer"
	"poof/internal/config"
	"poof/internal/fetch"
	"poof/internal/llm"
	"poof/internal/modes"
	"poof/internal/search"
)

// a case is one real question per job. the pages are fetched once and shared, so every model sees the same prompt.
type benchCase struct{ Mode, Q string }

var cases = []benchCase{
	{"quick", "what is the tallest mountain in africa and how tall is it"},
	{"deep", "how does the james webb space telescope see in infrared"},
	{"code", "how to read a file line by line in go"},
	{"learn", "how does the tcp three-way handshake work? draw a diagram"},
	{"news", "latest news about nasa's artemis program"},
}

// Result is one model's runs on one case.
type Result struct {
	Mode, Ref     string
	Runs, OK      int
	TTFT, TPS     float64 // medians over the runs that answered
	Checks        float64 // share of answers that passed the mechanical check for the job
	Judge         float64 // mean grade 1–5 from the judge model, 0 when ungraded
	Public        float64 // 0–1 published-benchmark score for this job, -1 when unknown
	Score         float64 // the blend used for ranking
	Why, LastErr  string
	ttfts, tpss   []float64
	judged, grade int
}

// Main runs the bench. it prints a table per mode and the chains it would use.
func Main(cfg config.Config, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	runs := fs.Int("runs", 1, "answers per model per case")
	only := fs.String("modes", "", "comma list of modes (default: all bench cases)")
	skip := fs.String("skip", "openrouter", "comma list of providers to leave out (openrouter: 50 free requests a day)")
	judges := fs.String("judge", "kilo:nvidia/nemotron-3-ultra-550b-a55b:free,gonka:zai-org/GLM-5.3-Flash", "judge models, first that answers grades")
	asJSON := fs.Bool("json", false, "print results as json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ps := llm.FromConfig(cfg)
	skipped := map[string]bool{}
	for _, p := range strings.Split(*skip, ",") {
		skipped[strings.TrimSpace(p)] = true
	}
	scores, err := modes.PublicScores()
	if err != nil {
		return err
	}
	searcher, fetcher := search.New(cfg.Search.SearxURL), fetch.New(cfg.Site.URL)
	ctx := context.Background()
	var all []*Result
	for _, c := range cases {
		if *only != "" && !slices.Contains(strings.Split(*only, ","), c.Mode) {
			continue
		}
		m, _ := modes.Get(c.Mode)
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		sources, _, _ := answer.Gather(cctx, searcher, fetcher, m, c.Q, func(string) {})
		cancel()
		msgs := answer.Messages(m, c.Q, sources, nil, false, time.Now())
		fmt.Fprintf(out, "== %s: %q · %d sources\n", c.Mode, c.Q, len(sources))
		for _, ref := range candidates(m, len(sources) > 0) {
			p := llm.RefProvider(ref)
			if ps[p] == nil || skipped[p] {
				continue
			}
			r := &Result{Mode: c.Mode, Ref: ref, Public: public(scores, ref, c.Mode)}
			for i := 0; i < *runs; i++ {
				one(ctx, ps, r, c, m, msgs, sources, *judges)
			}
			finish(r)
			fmt.Fprintf(out, "   %-62s ok %d/%d  first %5.2fs  %4.0f tok/s  checks %3.0f%%  judge %.1f  public %s\n",
				ref, r.OK, r.Runs, r.TTFT, r.TPS, r.Checks*100, r.Judge, pub(r.Public))
			all = append(all, r)
		}
	}
	if *asJSON {
		return json.NewEncoder(out).Encode(all)
	}
	report(out, all)
	return nil
}

func candidates(m *modes.Mode, withSources bool) []string {
	chain := m.ChainFor(withSources, "")
	var out []string
	for _, r := range chain {
		if r != llm.Tier && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

func one(ctx context.Context, ps llm.Providers, r *Result, c benchCase, m *modes.Mode, msgs []llm.Msg, sources []answer.Source, judges string) {
	r.Runs++
	var sb strings.Builder
	var first time.Time
	t0 := time.Now()
	actx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	_, u, err := ps.Generate(actx, []string{r.Ref}, msgs, m.MaxTokens, llm.Hooks{OnToken: func(t string) error {
		if first.IsZero() {
			first = time.Now()
		}
		sb.WriteString(t)
		return nil
	}})
	if err != nil || sb.Len() == 0 {
		if err != nil {
			r.LastErr = err.Error()
		}
		return
	}
	r.OK++
	ttft := first.Sub(t0).Seconds()
	gen := time.Since(first).Seconds()
	toks := math.Max(float64(u.OutputTokens), float64(sb.Len())/4)
	r.ttfts = append(r.ttfts, ttft)
	if gen > 0.2 {
		r.tpss = append(r.tpss, toks/gen)
	}
	text := sb.String()
	if check(c.Mode, text, len(sources)) {
		r.Checks++
	}
	if g, why := grade(ctx, ps, judges, c.Q, sources, text); g > 0 {
		r.grade += g
		r.judged++
		r.Why = why
	}
}

var reCite = regexp.MustCompile(`\[(\d+)\]`)

// check is the mechanical test for the job: citations that exist, a code block, a diagram.
func check(mode, text string, nSources int) bool {
	ok := true
	if nSources > 0 {
		cites := reCite.FindAllStringSubmatch(text, -1)
		ok = len(cites) > 0
		for _, c := range cites {
			if n, _ := strconv.Atoi(c[1]); n < 1 || n > nSources {
				ok = false // cites a source that does not exist
			}
		}
	}
	switch mode {
	case "code":
		ok = ok && strings.Contains(text, "```go")
	case "learn":
		ok = ok && strings.Contains(text, "```mermaid")
	}
	return ok
}

// grade asks a judge model for a 1–5 grade. the judge sees the question, short excerpts of the sources and the answer.
func grade(ctx context.Context, ps llm.Providers, judges, q string, sources []answer.Source, ans string) (int, string) {
	var src strings.Builder
	for i, s := range sources {
		fmt.Fprintf(&src, "[%d] %s: %s\n", i+1, s.Title, clip(s.Text, 500))
	}
	prompt := "Grade this answer from a web answer engine. Question:\n" + q + "\n\nSources it was given:\n" + src.String() +
		"\nAnswer:\n" + clip(ans, 6000) + "\n\nGrade 1-5: 5 = correct, directly answers, citations [n] point at sources that support the claim, " +
		"well formatted; 3 = mostly right but vague, padded or with weak citations; 1 = wrong, off-topic or broken. " +
		`Reply with only JSON: {"grade": <1-5>, "why": "<under 15 words>"}`
	for _, ref := range strings.Split(judges, ",") {
		ref = strings.TrimSpace(ref)
		if ps[llm.RefProvider(ref)] == nil {
			continue
		}
		var sb strings.Builder
		jctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, _, err := ps.Generate(jctx, []string{ref}, []llm.Msg{{Role: "user", Content: prompt}}, 200,
			llm.Hooks{OnToken: func(t string) error { sb.WriteString(t); return nil }})
		cancel()
		if err != nil {
			continue
		}
		raw := sb.String()
		if i, j := strings.Index(raw, "{"), strings.LastIndex(raw, "}"); i >= 0 && j > i {
			var g struct {
				Grade int    `json:"grade"`
				Why   string `json:"why"`
			}
			if json.Unmarshal([]byte(raw[i:j+1]), &g) == nil && g.Grade >= 1 && g.Grade <= 5 {
				return g.Grade, g.Why
			}
		}
	}
	return 0, ""
}

func finish(r *Result) {
	r.TTFT, r.TPS = median(r.ttfts), median(r.tpss)
	if r.OK > 0 {
		r.Checks /= float64(r.OK)
	}
	if r.judged > 0 {
		r.Judge = float64(r.grade) / float64(r.judged)
	}
	// blend: judged quality 35%, published benchmarks 25%, speed 25%, reliability 15%. unknown parts fall back
	// to a neutral 0.5 so a model is not punished for a missing published score.
	q := 0.5
	if r.Judge > 0 {
		q = (r.Judge - 1) / 4
	}
	pb := r.Public
	if pb < 0 {
		pb = 0.5
	}
	wait := r.TTFT
	if r.TPS > 0 {
		wait += 300 / r.TPS
	}
	speed := 0.0
	if r.OK > 0 {
		speed = 1 / (1 + wait/6)
	}
	rel := float64(r.OK) / float64(max(r.Runs, 1)) * (0.5 + 0.5*r.Checks)
	r.Score = 0.35*q + 0.25*pb + 0.25*speed + 0.15*rel
}

func report(out io.Writer, all []*Result) {
	by := map[string][]*Result{}
	for _, r := range all {
		by[r.Mode] = append(by[r.Mode], r)
	}
	fmt.Fprintln(out, "\n== ranking per mode (score = 35% judge, 25% published, 25% speed, 15% reliability)")
	for _, c := range cases {
		rs := by[c.Mode]
		if len(rs) == 0 {
			continue
		}
		sort.SliceStable(rs, func(i, j int) bool { return rs[i].Score > rs[j].Score })
		fmt.Fprintf(out, "\n%s\n", c.Mode)
		var tiers [][]string
		for i, r := range rs {
			fmt.Fprintf(out, "  %2d. %.2f  %-62s %s\n", i+1, r.Score, r.Ref, r.Why)
			t := min(i/3, 2) // three tiers of three, the rest last
			if r.OK == 0 {
				t = 2
			}
			for len(tiers) <= t {
				tiers = append(tiers, nil)
			}
			tiers[t] = append(tiers[t], strconv.Quote(r.Ref))
		}
		var parts []string
		for _, t := range tiers {
			parts = append(parts, strings.Join(t, ", "))
		}
		fmt.Fprintf(out, "  suggested: {%s}\n", strings.Join(parts, ", T,\n              "))
	}
}

// public turns the published scores into one 0–1 number for the job: the benchmarks that matter for it,
// each scaled against the other models' scores. -1 when nothing is known.
func public(s modes.Scores, ref, mode string) float64 {
	e, ok := s.Find(ref)
	if !ok {
		return -1
	}
	var fields []string
	switch mode {
	case "code":
		fields = []string{"livecodebench", "gpqa"}
	case "quick":
		fields = []string{"lmarena_elo", "gpqa"}
	case "learn":
		fields = []string{"ifeval_or_ifbench", "gpqa", "lmarena_elo"}
	default: // answers from many pages: following the rules, reasoning, long context
		fields = []string{"ifeval_or_ifbench", "gpqa", "long_context"}
	}
	sum, n := 0.0, 0
	for _, f := range fields {
		v, ok := e[f]
		if !ok {
			continue
		}
		lo, hi := s.Range(f)
		if hi > lo {
			sum += (v - lo) / (hi - lo)
			n++
		}
	}
	if n == 0 {
		return -1
	}
	return sum / float64(n)
}

func pub(v float64) string {
	if v < 0 {
		return "  ?"
	}
	return fmt.Sprintf("%.2f", v)
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	sort.Float64s(s)
	return s[len(s)/2]
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
