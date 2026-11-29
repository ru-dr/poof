package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"poof/internal/config"
	"testing"
)

func fake(t *testing.T, web string, webConf float64, kind string, kindConf float64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			State  string                    `json:"state"`
			Fields map[string]map[string]any `json:"fields"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.State == "" || body.Fields["needs_web"] == nil || body.Fields["kind"] == nil || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("bad request %+v", body)
		}
		fmt.Fprintf(w, `{"result":{"answers":{"needs_web":{"type":"boolean","value":%s,"confidence":%g},`+
			`"kind":{"type":"enum","value":%q,"confidence":%g}}},"success":true}`, web, webConf, kind, kindConf)
	}))
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		web      string
		webConf  float64
		kind     string
		kindConf float64
		wantWeb  bool
		wantKind string
	}{
		{"true", 0.99, "news", 0.9, true, "news"},
		{"false", 0.99, "explain", 0.95, false, "explain"}, // confident no web: skip it
		{"false", 0.55, "fact", 0.8, true, "fact"},         // unsure no: search anyway
		{"true", 0.9, "compare", 0.3, true, ""},            // unsure kind: left to the word rules
	} {
		srv := fake(t, c.web, c.webConf, c.kind, c.kindConf)
		d, err := NewAt(srv.URL, "k", []string{"fact"}, "").Classify(context.Background(), "q")
		srv.Close()
		if err != nil || d.Web != c.wantWeb || d.Kind != c.wantKind {
			t.Errorf("%+v → %+v err=%v", c, d, err)
		}
	}
}

func TestErrorsAndMissingConfig(t *testing.T) {
	if New(config.Classifier{}, nil, "") != nil || New(config.Classifier{URL: "http://x", Missing: []string{"T"}}, nil, "") != nil {
		t.Fatal("missing config must disable the router")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nope", 500) }))
	defer srv.Close()
	if _, err := NewAt(srv.URL, "k", []string{"fact"}, "").Classify(context.Background(), "q"); err == nil {
		t.Fatal("a failing router must report an error so the caller falls back")
	}
}
