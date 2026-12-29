package api

import (
	"path/filepath"
	"testing"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/server/internal/hub"
)

func TestServerCloseStopsAuditWriter(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "cvms-test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	cfg := config.Default()
	h := hub.New(d, cfg)
	defer h.Close()
	s := New(cfg, d, h, nil, nil, "test")
	s.audit(nil, "127.0.0.1", "test", "target", "")
	s.Close()
	select {
	case <-s.done:
	default:
		t.Fatal("API done channel is still open")
	}
	// Close is idempotent and must not wait for a second writer.
	s.Close()
}
