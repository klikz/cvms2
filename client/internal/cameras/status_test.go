package cameras

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"cvms/client/internal/config"
	"cvms/client/internal/secret"
)

func newTestManager() *Manager {
	return &Manager{
		online:  map[string]bool{},
		checked: map[string]time.Time{},
		fails:   map[string]int{},
		alive:   map[string]time.Time{},
	}
}

func TestApplyCheckHysteresis(t *testing.T) {
	m := newTestManager()
	var changes []bool
	m.onChange = func(_ string, online bool) { changes = append(changes, online) }
	c := config.Camera{ID: "a", Name: "A"}
	iv := 30 * time.Second
	fail := errors.New("dial timeout")

	m.applyCheck(c, true, nil, false, iv)
	for i := 1; i < offlineAfter; i++ {
		m.applyCheck(c, false, fail, false, iv)
		if !m.Online("a") {
			t.Fatalf("offline after %d failures, want %d", i, offlineAfter)
		}
	}
	m.applyCheck(c, false, fail, false, iv)
	if m.Online("a") {
		t.Fatalf("still online after %d failures", offlineAfter)
	}
	m.applyCheck(c, true, nil, false, iv)
	if !m.Online("a") {
		t.Fatal("not online after first success")
	}
	if len(changes) != 3 {
		t.Fatalf("changes = %v", changes)
	}
}

func TestApplyCheckSuccessResetsCount(t *testing.T) {
	m := newTestManager()
	c := config.Camera{ID: "a"}
	iv := 30 * time.Second
	fail := errors.New("x")
	m.applyCheck(c, true, nil, false, iv)
	for round := 0; round < 3; round++ {
		for i := 1; i < offlineAfter; i++ {
			m.applyCheck(c, false, fail, false, iv)
		}
		m.applyCheck(c, true, nil, false, iv)
	}
	if !m.Online("a") {
		t.Fatal("non-consecutive failures marked camera offline")
	}
}

func TestApplyCheckAliveStream(t *testing.T) {
	m := newTestManager()
	c := config.Camera{ID: "a"}
	iv := 30 * time.Second
	m.MarkAlive("a")
	for i := 0; i < offlineAfter+2; i++ {
		m.applyCheck(c, false, errors.New("x"), false, iv)
	}
	if !m.Online("a") {
		t.Fatal("camera with a live stream went offline")
	}
	m.applyCheck(c, false, errors.New("disabled"), true, iv)
	if m.Online("a") {
		t.Fatal("final failure did not mark offline")
	}
}

func TestApplyCheckUnknownFailsAtOnce(t *testing.T) {
	m := newTestManager()
	var changes []bool
	m.onChange = func(_ string, online bool) { changes = append(changes, online) }
	m.applyCheck(config.Camera{ID: "a"}, false, errors.New("x"), false, time.Second)
	if m.Online("a") || len(changes) != 1 {
		t.Fatalf("unknown camera: online=%v changes=%v", m.Online("a"), changes)
	}
}

func TestRTSPAddrDoublePort(t *testing.T) {
	c := config.Camera{Main: config.Stream{URL: "rtsp://u:p@10.10.10.40:80:554/cam/realmonitor?channel=1"}}
	if a := rtspAddr(c); a != "10.10.10.40:554" {
		t.Fatalf("rtspAddr = %q", a)
	}
}

// Many camera addresses are dialled in parallel; the results must be
// collected without racing the loop that starts the dials.
func TestCheckAllManyAddresses(t *testing.T) {
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := config.Load(filepath.Join(dir, "config.yaml"), box)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(c *config.Config) error {
		for i := 0; i < 40; i++ {
			// nothing listens on these ports
			c.Cameras = append(c.Cameras, config.Camera{ID: fmt.Sprint(i), Enabled: true, Main: config.Stream{URL: fmt.Sprintf("rtsp://127.0.0.1:%d/s", i+1)}})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	New(store).checkAll(context.Background())
}
