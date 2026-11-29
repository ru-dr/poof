// Package text has small string helpers shared by the fetcher, prompts and handlers.
package text

import (
	"regexp"
	"strings"
)

// Clip cuts s to n runes, at a word boundary when one is close, and marks the cut with " …".
func Clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	cut := string(r[:n])
	if i := strings.LastIndexAny(cut, " \n"); i > len(cut)/2 {
		cut = cut[:i]
	}
	return cut + " …"
}

var (
	reSpaces = regexp.MustCompile(`[ \t\r\f\v\x{00a0}]+`)
	reLines  = regexp.MustCompile(`\s*\n\s*`)
)

// Collapse squeezes whitespace and drops very short lines (menus, buttons, stray labels).
func Collapse(s string) string {
	s = reSpaces.ReplaceAllString(s, " ")
	s = reLines.ReplaceAllString(s, "\n")
	var out []string
	for l := range strings.SplitSeq(s, "\n") {
		l = strings.TrimSpace(l)
		if len(l) >= 25 || (len(l) > 0 && strings.ContainsAny(l[len(l)-1:], ".:?!")) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// FirstNonEmpty returns the first argument that is not blank, trimmed.
func FirstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}
