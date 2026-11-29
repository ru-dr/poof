package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"poof/internal/answer"
	"poof/internal/config"
)

type fakeImages map[string]string // url → content type

func (f fakeImages) Image(_ context.Context, u string) ([]byte, string, error) {
	if ct, ok := f[u]; ok {
		return []byte("img-bytes"), ct, nil
	}
	return nil, "", errors.New("missing")
}

func TestImageProxyServesOnlySignedImages(t *testing.T) {
	cfg := config.Default()
	cfg.SessionKey, cfg.Server.MaxConcurrent = []byte("k"), 1
	s, err := NewWith(cfg, Deps{Images: fakeImages{"https://news.example/a.jpg": "image/jpeg"}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Routes())
	defer ts.Close()

	src := []answer.Source{{URL: "https://news.example/story", Image: "https://news.example/a.jpg"}, {URL: "https://x.example"}}
	s.addThumbs("news", src)
	if src[1].Thumb != "" || !strings.HasPrefix(src[0].Thumb, "/api/img?u=") {
		t.Fatalf("thumbs %q %q", src[0].Thumb, src[1].Thumb)
	}
	res, err := http.Get(ts.URL + src[0].Thumb)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(b) != "img-bytes" || res.Header.Get("Content-Type") != "image/jpeg" || !strings.Contains(res.Header.Get("Cache-Control"), "public") {
		t.Fatalf("signed image: %d %q %v", res.StatusCode, b, res.Header)
	}

	// an unsigned or re-signed url must not be fetched: /api/img is not an open proxy
	for _, q := range []string{"u=" + url.QueryEscape("https://evil.example/x.png"), "u=" + url.QueryEscape("https://news.example/a.jpg") + "&s=forged"} {
		res, err := http.Get(ts.URL + "/api/img?" + q)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Fatalf("%s → %d", q, res.StatusCode)
		}
	}

	code := []answer.Source{{URL: "https://go.dev", Image: "https://go.dev/a.png"}}
	s.addThumbs("code", code)
	if code[0].Thumb != "" {
		t.Fatal("code answers show no images")
	}
}
