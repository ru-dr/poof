package modes

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// scores.json holds published benchmark results per model (artificial analysis, lmarena, model cards), each with
// its source. the bench (internal/bench) blends them with poof's own measurements to rank models per mode.
//
//go:embed scores.json
var scoresJSON []byte

var scoreFields = []string{"aa_intelligence", "aa_coding", "gpqa", "livecodebench", "ifeval_or_ifbench", "long_context", "lmarena_elo"}

// Scores maps a model id (as in scores.json) to its known numbers.
type Scores map[string]map[string]float64

// PublicScores parses the embedded file, keeping only numbers that are present.
func PublicScores() (Scores, error) {
	var f struct {
		Models map[string]map[string]any `json:"models"`
	}
	if err := json.Unmarshal(scoresJSON, &f); err != nil {
		return nil, err
	}
	out := Scores{}
	for id, m := range f.Models {
		e := map[string]float64{}
		for _, k := range scoreFields {
			if v, ok := m[k].(float64); ok {
				e[k] = v
			}
		}
		out[id] = e
	}
	return out, nil
}

// Find returns the entry for a chain ref like "workersai:@cf/google/gemma-4-26b-a4b-it#nothink". a ref that runs with
// thinking off uses the ":non-reasoning" / ":non-thinking" entry when there is one: published scores are mostly
// measured with reasoning on, which would overstate those runs.
func (s Scores) Find(ref string) (map[string]float64, bool) {
	r, opt, _ := strings.Cut(ref, "#")
	_, model, _ := strings.Cut(r, ":")
	base := norm(model)
	var hit, off string
	for id := range s {
		name, variant, _ := strings.Cut(id, ":")
		if norm(name) != base && !strings.HasSuffix(base, norm(name)) && !strings.HasSuffix(norm(name), base) {
			continue
		}
		if variant == "non-reasoning" || variant == "non-thinking" {
			off = id
		} else {
			hit = id
		}
	}
	if opt == "nothink" && off != "" {
		hit = off
	}
	e, ok := s[hit]
	return e, ok && hit != ""
}

// Range is the lowest and highest known value of a field across models.
func (s Scores) Range(field string) (lo, hi float64) {
	first := true
	for _, e := range s {
		if v, ok := e[field]; ok {
			if first || v < lo {
				lo = v
			}
			if first || v > hi {
				hi = v
			}
			first = false
		}
	}
	return lo, hi
}

// norm reduces a model name to its last path part, lower case, without ":free", date suffixes or quantisation tags,
// so "@cf/meta/llama-3.3-70b-instruct-fp8-fast" and "meta/llama-3.3-70b-instruct" match.
func norm(m string) string {
	m = strings.ToLower(m)
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	m = strings.TrimSuffix(m, ":free")
	for _, s := range []string{"-fp8-fast", "-fp8", "-fast", "-0731", "-1017", "-0420"} {
		m = strings.TrimSuffix(m, s)
	}
	return m
}
