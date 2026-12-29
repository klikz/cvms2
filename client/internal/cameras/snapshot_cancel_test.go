package cameras

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGrabHonorsCanceledContextWhileWaitingForSemaphore(t *testing.T) {
	m := &Manager{sem: make(chan struct{}, 1)}
	m.sem <- struct{}{} // occupy the only slot
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := m.grab(ctx, "rtsp://camera/main", 0, "h264")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestForgetLockedClearsAllCameraState(t *testing.T) {
	m := &Manager{
		online: map[string]bool{"cam": true}, checked: map[string]time.Time{"cam": time.Now()},
		fails: map[string]int{"cam": 2}, alive: map[string]time.Time{"cam": time.Now()},
		snaps: map[string]snap{"cam/sub": {}}, snapFails: map[string]snap{"cam/sub": {}},
		keys: map[string]keyframe{"cam/sub": {}}, generations: map[string]uint64{},
		streamRefs: map[string]map[uint32]struct{}{"cam/sub": {1: {}}},
	}
	m.forgetLocked("cam")
	if m.generations["cam"] != 1 || m.online["cam"] || len(m.snaps) != 0 || len(m.keys) != 0 || len(m.streamRefs) != 0 {
		t.Fatalf("camera state was not fully cleared: %+v", m)
	}
}
