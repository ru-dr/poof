package text

import (
	"strings"
	"testing"
)

func TestClip(t *testing.T) {
	if got := Clip("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
	got := Clip("the quick brown fox jumps over the lazy dog", 20)
	if got != "the quick brown fox …" {
		t.Errorf("got %q", got)
	}
	if got := Clip("héllo wörld ünïcode", 7); !strings.HasPrefix(got, "héllo") {
		t.Errorf("clip broke runes: %q", got)
	}
}

func TestCollapse(t *testing.T) {
	in := "Home\n\n  Menu  \nThis line is long enough to be real article text.\nOK.\n\t\tx"
	want := "This line is long enough to be real article text.\nOK."
	if got := Collapse(in); got != want {
		t.Errorf("got %q", got)
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", "  ", " b ", "c"); got != "b" {
		t.Errorf("got %q", got)
	}
}
