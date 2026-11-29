package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestPublic(t *testing.T) {
	blocked := []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1",
		"0.0.0.0", "::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "224.0.0.1"}
	for _, s := range blocked {
		if Public(netip.MustParseAddr(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "93.184.216.34", "2606:4700:4700::1111"} {
		if !Public(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
}

// a page on localhost (where searxng and the vps live) must never be fetched
func TestPageRefusesLocalhost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("secret")) }))
	defer srv.Close()
	_, err := New("").Page(context.Background(), srv.URL, 1000)
	if err == nil || !errors.Is(err, ErrBlocked) && !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("expected blocked, got %v", err)
	}
	for _, u := range []string{"file:///etc/passwd", "ftp://example.com/x", "gopher://x", "not a url"} {
		if _, err := New("").Page(context.Background(), u, 1000); err == nil {
			t.Errorf("%s should be refused", u)
		}
	}
}

func TestExtractHTML(t *testing.T) {
	page := `<html><head><title> Strings in   Go </title><style>.x{}</style></head><body>
	<nav>Home About Blog Contact and more menu links here</nav>
	<main><h1>Strings, bytes, runes</h1>
	<p>A string in Go is a read-only slice of bytes, and this sentence is long enough to keep.</p>
	<script>alert("nope, this must never show up in the text")</script>
	<p>Ranging over a string decodes UTF-8 and yields runes one by one, which is the point.</p>
	<p>` + strings.Repeat("More useful article text that should be kept. ", 12) + `</p>
	</main><footer>Copyright footer text that is long enough to pass the filter</footer></body></html>`
	title, body := ExtractHTML(strings.NewReader(page))
	if title != "Strings in Go" {
		t.Errorf("title = %q", title)
	}
	for _, bad := range []string{"alert", "Copyright", "menu links"} {
		if strings.Contains(body, bad) {
			t.Errorf("body kept %q:\n%s", bad, body)
		}
	}
	if !strings.Contains(body, "read-only slice of bytes") || !strings.Contains(body, "yields runes") {
		t.Errorf("body lost article text:\n%s", body)
	}
}

// real pages leave <nav> unclosed; that must not swallow the article (go.dev did this)
func TestExtractSurvivesUnclosedChrome(t *testing.T) {
	page := `<html><body><nav>menu <nav>more menu <ul><li>a</li></ul>
	<main><h1>Strings</h1><p>` + strings.Repeat("The article text is still found after unclosed navigation. ", 10) + `</p></main>
	<footer>footer text that is long enough to pass the line filter</footer></body></html>`
	_, body := ExtractHTML(strings.NewReader(page))
	if !strings.Contains(body, "article text is still found") {
		t.Fatalf("lost the article:\n%q", body)
	}
	if strings.Contains(body, "footer text") {
		t.Fatalf("kept the footer:\n%q", body)
	}
}

func TestPublishDate(t *testing.T) {
	cases := map[string]string{
		`<meta property="article:published_time" content="2026-11-24T08:30:00Z">`:                                         "2026-11-24",
		`<script type="application/ld+json">{"@type":"NewsArticle","datePublished":"2026-11-20T10:00:00+05:30"}</script>`: "2026-11-20",
		`<time datetime="2026-10-01">Oct 1</time>`:                                                                        "2026-10-01",
		`<p>no date here</p>`: "",
	}
	for head, want := range cases {
		p := ExtractPage(strings.NewReader("<html><head>" + head + "</head><body><p>x</p></body></html>"))
		got := ""
		if !p.Published.IsZero() {
			got = p.Published.Format("2006-01-02")
		}
		if got != want {
			t.Errorf("%s → %q, want %q", head, got, want)
		}
	}
}
