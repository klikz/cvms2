package cameras

import (
	"bytes"
	"context"
	"os/exec"
	"testing"
	"time"

	"cvms/shared/media"
	"cvms/shared/protocol"
)

// A snapshot is decoded from the last keyframe of a running stream.
func TestDecodeKeyframe(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	// one H.264 IDR frame (with SPS/PPS) as Annex-B
	out, err := exec.Command(ff, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=s=320x240:r=1",
		"-frames:v", "1", "-c:v", "libx264", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Skipf("cannot encode test frame: %v", err)
	}
	au, err := media.NewAUReader(bytes.NewReader(out), "h264").Next()
	if err != nil || !media.IsKeyframe("h264", au) {
		t.Fatalf("no keyframe in test clip: %v", err)
	}
	m := &Manager{ffmpeg: ff, keys: map[string]keyframe{}, sem: make(chan struct{}, 1)}
	m.SetKeyframe("cam", protocol.ProfileSub, "h264", out)
	kf, ok := m.freshKeyframe("cam/sub")
	if !ok {
		t.Fatal("keyframe not stored")
	}
	jpg, err := m.decodeKeyframe(context.Background(), kf, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(jpg) < 100 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatal("not a JPEG")
	}

	m.ClearKeyframe("cam", protocol.ProfileSub)
	if _, ok := m.freshKeyframe("cam/sub"); ok {
		t.Fatal("keyframe should be gone after the stream stops")
	}
	m.keys["cam/sub"] = keyframe{codec: "h264", data: out, at: time.Now().Add(-time.Minute)}
	if _, ok := m.freshKeyframe("cam/sub"); ok {
		t.Fatal("old keyframe must not be used")
	}
}
