package search

import (
	"context"
	"strings"
	"testing"
)

// errors end up in logs, so they must never contain the question
func TestErrorsDoNotLeakTheQuestion(t *testing.T) {
	_, err := New("http://127.0.0.1:1").Search(context.Background(), Query{Q: "my secret medical question"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "medical") {
		t.Fatalf("error leaks the question: %v", err)
	}
}
