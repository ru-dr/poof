package limit

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestTakeSpendsWeightedBudget(t *testing.T) {
	l := New(6)
	for i := range 3 {
		if d := l.Take("1.2.3.4", 2); d != 0 {
			t.Fatalf("request %d limited too early (%s)", i, d)
		}
	}
	if d := l.Take("1.2.3.4", 2); d <= 0 {
		t.Fatal("budget should be spent")
	}
	if d := l.Take("5.6.7.8", 2); d != 0 {
		t.Fatal("another visitor should have their own budget")
	}
	if d := l.Take("9.9.9.9", 100); d <= 0 {
		t.Fatal("a request bigger than the whole budget must be refused")
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.9:5555"
	r.Header.Set("CF-Connecting-IP", "203.0.113.7")
	if got := ClientIP(r, false); got != "10.0.0.9" {
		t.Errorf("untrusted header was used: %s", got)
	}
	if got := ClientIP(r, true); got != "203.0.113.7" {
		t.Errorf("trusted header ignored: %s", got)
	}
}

func TestDailyCapResetsAtUTCMidnight(t *testing.T) {
	now := time.Date(2026, 11, 26, 23, 59, 0, 0, time.UTC)
	d := NewDaily(2)
	d.now = func() time.Time { return now }
	for i := range 2 {
		if !d.Take() {
			t.Fatalf("answer %d of 2 refused", i+1)
		}
	}
	if d.Take() {
		t.Fatal("the third answer of the day must be refused")
	}
	now = now.Add(2 * time.Minute)
	if !d.Take() {
		t.Fatal("a new utc day must reset the cap")
	}
	if !NewDaily(0).Take() {
		t.Fatal("0 means no cap")
	}
}
