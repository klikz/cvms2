package hub

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"cvms/server/internal/db"
	"cvms/shared/media"
	"cvms/shared/protocol"
)

func TestClientReconnectRestartsRuns(t *testing.T) {
	h, old := testHub(t, "server")
	v, err := h.Subscribe(h265Cam(), "sub", false)
	if err != nil {
		t.Fatal(err)
	}
	oldStart := nextStart(t, old)
	replacement := &conn{clientID: 1, status: protocol.StatusApproved, out: make(chan outMsg, 100), done: make(chan struct{})}

	h.mu.Lock()
	h.replaceClientConnLocked(old, replacement)
	h.mu.Unlock()

	v.s.mu.Lock()
	r := v.s.run
	v.s.mu.Unlock()
	if r == nil || r.owner != replacement || r.id == oldStart.StreamID {
		t.Fatalf("replacement did not get a fresh owned run: %+v", r)
	}
	newStart := nextStart(t, replacement)
	if newStart.StreamID != r.id {
		t.Fatalf("started ID %d, run ID %d", newStart.StreamID, r.id)
	}
	if s, _ := h.lookup(old, oldStart.StreamID); s != nil {
		t.Fatal("old connection can still look up its run")
	}
	if s, _ := h.lookup(replacement, r.id); s == nil {
		t.Fatal("replacement cannot look up its run")
	}
	h.Unsubscribe(v)
}

func TestStaleStreamErrorDoesNotStopNewRun(t *testing.T) {
	h, old := testHub(t, "server")
	v, _ := h.Subscribe(h265Cam(), "sub", false)
	oldStart := nextStart(t, old)
	replacement := &conn{clientID: 1, status: protocol.StatusApproved, out: make(chan outMsg, 100), done: make(chan struct{})}
	h.mu.Lock()
	h.replaceClientConnLocked(old, replacement)
	h.mu.Unlock()
	_ = nextStart(t, replacement)

	h.onStreamError(old, protocol.StreamError{StreamID: oldStart.StreamID, Error: "old failure"})
	v.s.mu.Lock()
	running := v.s.run != nil
	v.s.mu.Unlock()
	if !running {
		t.Fatal("stale error stopped the replacement run")
	}
	h.Unsubscribe(v)
}

func TestTranscoderStartFailureRetries(t *testing.T) {
	oldRetry := transcoderRetry
	transcoderRetry = 20 * time.Millisecond
	defer func() { transcoderRetry = oldRetry }()

	h, c := testHub(t, "server")
	h.ffmpeg = filepath.Join(t.TempDir(), "missing-ffmpeg")
	v, _ := h.Subscribe(h265Cam(), "sub", false)
	start := nextStart(t, c)
	h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: start.StreamID, Codec: protocol.CodecH265})

	var firstRetry time.Time
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		v.s.mu.Lock()
		if v.s.run != nil {
			if firstRetry.IsZero() && !v.s.run.tcRetryAt.IsZero() {
				firstRetry = v.s.run.tcRetryAt
			} else if !firstRetry.IsZero() && v.s.run.tcRetryAt.After(firstRetry) {
				v.s.mu.Unlock()
				h.Unsubscribe(v)
				return
			}
		}
		v.s.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	h.Unsubscribe(v)
	t.Fatal("transcoder start failure was not retried")
}

func TestTranscoderQueueOverflowRequiresKeyframe(t *testing.T) {
	tr := &transcoder{in: make(chan []byte, 1), queueLimit: 8}
	au := media.AU{{1, 2, 3, 4}} // eight bytes with a four-byte start code
	tr.Write(au, true)
	if len(tr.in) != 1 || !tr.gotKey {
		t.Fatal("first keyframe was not queued")
	}
	tr.Write(au, false)
	if len(tr.in) != 1 || tr.gotKey {
		t.Fatal("overflow did not reset the keyframe requirement")
	}
	queued := <-tr.in
	tr.releaseQueue(int64(len(queued)))
	tr.Write(au, false)
	if len(tr.in) != 0 {
		t.Fatal("non-keyframe was sent after overflow")
	}
	tr.Write(au, true)
	if len(tr.in) != 1 || !tr.gotKey {
		t.Fatal("next keyframe was not accepted")
	}
}

func TestSnapshotCancelledOnClientDisconnect(t *testing.T) {
	h, c := testHub(t, "server")
	cam := &db.Camera{ID: 7, ClientID: 1, CamUID: "cam"}
	result := make(chan error, 1)
	go func() {
		_, err := h.Snapshot(context.Background(), cam, protocol.ProfileSub, false)
		result <- err
	}()

	deadline := time.Now().Add(time.Second)
	for {
		h.mu.Lock()
		n := len(h.snaps)
		h.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("snapshot request was not registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.close()
	select {
	case err := <-result:
		if !errors.Is(err, ErrClientOffline) {
			t.Fatalf("got %v, want ErrClientOffline", err)
		}
	case <-time.After(time.Second):
		t.Fatal("snapshot did not cancel on disconnect")
	}
}

func TestHubCloseReleasesViewersAndControlWorker(t *testing.T) {
	h, c := testHub(t, "server")
	c.control = make(chan protocol.Envelope, 1)
	c.controlWG.Add(1)
	go h.controlWorker(c)
	v, _ := h.Subscribe(h265Cam(), "sub", false)
	h.Close()
	select {
	case <-v.Done():
	default:
		t.Fatal("viewer was not closed")
	}
	h.mu.Lock()
	streams := len(h.streams)
	h.mu.Unlock()
	if streams != 0 {
		t.Fatalf("streams remain after Close: %d", streams)
	}
}
