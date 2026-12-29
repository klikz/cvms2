package cameras

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPSnapshotRejectsOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, maxHTTPSnapshotBytes+1)
		copy(body, jpeg)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	if _, err := httpSnapshot(context.Background(), srv.URL, "", ""); err == nil {
		t.Fatal("oversized snapshot was accepted")
	}
}
