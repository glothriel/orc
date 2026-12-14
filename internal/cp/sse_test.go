package cp

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewSSEWritesOpenCommentFirst(t *testing.T) {
	rec := httptest.NewRecorder()
	if _, ok := newSSE(rec); !ok {
		t.Fatal("newSSE failed")
	}
	if got := rec.Body.String(); !strings.HasPrefix(got, ": open\n\n") {
		t.Fatalf("body = %q, want it to start with the open comment", got)
	}
}
