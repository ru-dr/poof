package session

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCookieRoundTrip(t *testing.T) {
	s := New("secret", []byte("0123456789abcdef0123456789abcdef"))
	now := time.Now()
	v := s.sign(now.Add(time.Hour))
	if !s.validValue(v, now) {
		t.Fatal("fresh cookie rejected")
	}
	if s.validValue(v, now.Add(2*time.Hour)) {
		t.Fatal("expired cookie accepted")
	}
	tampered := []byte(v)
	tampered[2] ^= 1
	if s.validValue(string(tampered), now) {
		t.Fatal("tampered cookie accepted")
	}
	other := New("secret", []byte("another key, another server.....")).sign(now.Add(time.Hour))
	if s.validValue(other, now) {
		t.Fatal("cookie from another key accepted")
	}
}

func TestIssueSetsSafeCookie(t *testing.T) {
	s := New("secret", []byte("k"))
	w := httptest.NewRecorder()
	s.Issue(w, true)
	c := w.Result().Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/api/" {
		t.Fatalf("unsafe cookie: %+v", c)
	}
	r := httptest.NewRequest("POST", "/api/ask", nil)
	r.AddCookie(c)
	if !s.Valid(r) {
		t.Fatal("issued cookie not valid")
	}
}
