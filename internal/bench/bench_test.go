package bench

import (
	"testing"

	"poof/internal/modes"
)

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		mode, text string
		n          int
		want       bool
	}{
		{"quick", "Kilimanjaro, 5,895 m [1].", 3, true},
		{"quick", "Kilimanjaro [4].", 3, false}, // source 4 does not exist
		{"quick", "Kilimanjaro.", 3, false},     // no citation with sources
		{"code", "```go\nfunc main(){}\n```", 0, true},
		{"learn", "text only [1]", 2, false},
		{"learn", "```mermaid\nflowchart LR\n```[1]", 2, true},
	} {
		if got := check(c.mode, c.text, c.n); got != c.want {
			t.Errorf("check(%s, %q, %d) = %v", c.mode, c.text, c.n, got)
		}
	}
}

func TestPublicScoresMatchRefs(t *testing.T) {
	s, err := modes.PublicScores()
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"workersai:@cf/google/gemma-4-26b-a4b-it#nothink", "workersai:@cf/meta/llama-3.3-70b-instruct-fp8-fast",
		"gonka:zai-org/GLM-5.3-Flash", "kilo:nvidia/nemotron-3-ultra-550b-a55b:free", "workersai:@cf/openai/gpt-oss-120b#low"} {
		if _, ok := s.Find(ref); !ok {
			t.Errorf("no published scores found for %s", ref)
		}
	}
	on, _ := s.Find("workersai:@cf/google/gemma-4-26b-a4b-it")
	off, _ := s.Find("workersai:@cf/google/gemma-4-26b-a4b-it#nothink")
	if off["ifeval_or_ifbench"] >= on["ifeval_or_ifbench"] {
		t.Fatalf("thinking-off run should use the lower non-reasoning scores: on %v off %v", on, off)
	}
	if v := public(s, "workersai:@cf/zai-org/glm-4.7-flash#nothink", "deep"); v < 0 || v > 1 {
		t.Fatalf("public score out of range: %v", v)
	}
}
