package cameras

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"cvms/client/internal/config"
	"cvms/client/internal/secret"
	"cvms/shared/protocol"
)

func TestSharedSnapshotCancellationUsesReferences(t *testing.T) {
	started := make(chan struct{}, 1)
	requestDone := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
		requestDone <- struct{}{}
	}))
	defer srv.Close()

	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := config.Load(filepath.Join(dir, "config.yaml"), box)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(cfg *config.Config) error {
		cfg.Cameras = append(cfg.Cameras, config.Camera{
			ID: "cam", Main: config.Stream{URL: "rtsp://camera/main", SnapshotURL: srv.URL},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := &Manager{
		store: store, sem: make(chan struct{}, 1), online: map[string]bool{},
		checked: map[string]time.Time{}, fails: map[string]int{}, alive: map[string]time.Time{},
		snaps: map[string]snap{}, snapFails: map[string]snap{}, keys: map[string]keyframe{},
		inflight: map[string]*call{}, generations: map[string]uint64{},
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	result1 := make(chan error, 1)
	result2 := make(chan error, 1)
	go func() {
		_, err := m.Snapshot(ctx1, "cam", protocol.ProfileSub, 0)
		result1 <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first snapshot did not reach HTTP server")
	}
	go func() {
		_, err := m.Snapshot(ctx2, "cam", protocol.ProfileSub, 0)
		result2 <- err
	}()

	deadline := time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		call := m.inflight["cam/sub"]
		refs := 0
		if call != nil {
			refs = call.refs
		}
		m.mu.Unlock()
		if refs == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second snapshot did not join the shared call")
		}
		time.Sleep(5 * time.Millisecond)
	}

	cancel1()
	select {
	case <-requestDone:
		t.Fatal("shared operation was cancelled while one caller remained")
	case <-time.After(100 * time.Millisecond):
	}
	cancel2()
	for i, result := range []chan error{result1, result2} {
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("caller %d got %v, want context.Canceled", i+1, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("caller %d did not finish", i+1)
		}
	}
	select {
	case <-requestDone:
	case <-time.After(time.Second):
		t.Fatal("shared HTTP request was not cancelled after the last caller left")
	}
}
