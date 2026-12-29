package hub

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"cvms/shared/media"
	"cvms/shared/protocol"
)

func TestHubTranscoderLoad(t *testing.T) {
	h, c := testHub(t, "server")
	defer h.Close()
	fakeFFmpeg := filepath.Join(t.TempDir(), "ffmpeg")
	// Consume input without producing output; stdin closure lets the process
	// exit during hub shutdown, which makes process accounting observable.
	if err := os.WriteFile(fakeFFmpeg, []byte("#!/bin/sh\nexec cat >/dev/null\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.ffmpeg = fakeFFmpeg
	const streamCount = 8
	runs := make([]uint32, 0, streamCount)
	for i := 0; i < streamCount; i++ {
		cam := h265Cam()
		cam.ID = int64(i + 1)
		cam.CamUID = fmt.Sprintf("transcode-cam-%d", i)
		if _, err := h.Subscribe(cam, protocol.ProfileSub, false); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Subscribe(cam, protocol.ProfileSub, false); err != nil {
			t.Fatal(err)
		}
		start := nextStart(t, c)
		h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: start.StreamID, Codec: protocol.CodecH265})
		runs = append(runs, start.StreamID)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		stats := h.Stats()
		if stats["transcodes"] == streamCount && stats["ffmpeg_processes"] == streamCount {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("transcoders did not start: %+v", stats)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stats := h.Stats()
	if stats["streams"] != streamCount || stats["viewers"] != streamCount*2 {
		t.Fatalf("unexpected load stats: %+v", stats)
	}
	for _, run := range runs {
		for i := 0; i < 5; i++ {
			h.onVideo(c, protocol.BinFrame{Type: protocol.BinVideo, ID: run, Payload: media.JoinAnnexB(h265Key)})
		}
	}
	h.Close()
	deadline = time.Now().Add(5 * time.Second)
	for h.Stats()["ffmpeg_processes"] != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.Stats()["ffmpeg_processes"]; got != 0 {
		t.Fatalf("FFmpeg processes remained after shutdown: %d", got)
	}
	t.Logf("transcoder load streams=%d viewers=%d processes=%d", streamCount, streamCount*2, stats["ffmpeg_processes"])
}
