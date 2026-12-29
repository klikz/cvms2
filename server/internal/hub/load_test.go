package hub

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"cvms/shared/media"
	"cvms/shared/protocol"
)

func TestHubLoadBounds(t *testing.T) {
	h, c := testHub(t, "server")
	defer h.Close()
	const streamCount = 20
	runs := make([]uint32, 0, streamCount)
	viewers := make([]*Viewer, 0, streamCount*2)
	for i := 0; i < streamCount; i++ {
		cam := h265Cam()
		cam.ID = int64(i + 1)
		cam.CamUID = fmt.Sprintf("cam-%d", i)
		cam.Main.Codec = protocol.CodecH264
		cam.Sub.Codec = protocol.CodecH264
		v1, err := h.Subscribe(cam, protocol.ProfileSub, false)
		if err != nil {
			t.Fatal(err)
		}
		v2, err := h.Subscribe(cam, protocol.ProfileSub, false)
		if err != nil {
			t.Fatal(err)
		}
		start := nextStart(t, c)
		h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: start.StreamID, Codec: protocol.CodecH264})
		runs = append(runs, start.StreamID)
		viewers = append(viewers, v1, v2)
	}

	stats := h.Stats()
	if stats["streams"] != streamCount || stats["viewers"] != streamCount*2 {
		t.Fatalf("unexpected load stats: %+v", stats)
	}
	if stats["ffmpeg_processes"] != 0 {
		t.Fatalf("H.264 load started unexpected transcoders: %+v", stats)
	}

	key := media.JoinAnnexB(media.AU{{0x67, 1}, {0x68, 1}, {0x65, 0x88}})
	for i, run := range runs {
		h.onVideo(c, protocol.BinFrame{Type: protocol.BinVideo, ID: run, Payload: key})
		for j := 0; j < 2; j++ {
			v := viewers[i*2+j]
			select {
			case f := <-v.Frames():
				v.Release(f)
				if !f.Key {
					t.Fatal("expected keyframe")
				}
			case <-time.After(time.Second):
				t.Fatalf("viewer %d did not receive frame", i*2+j)
			}
		}
	}

	// Do not read the first viewer: its bounded queue must eventually drop
	// frames instead of growing without limit.
	nonKey := media.JoinAnnexB(media.AU{{0x41, 0x80}})
	for i := 0; i < 100; i++ {
		h.onVideo(c, protocol.BinFrame{Type: protocol.BinVideo, ID: runs[0], Payload: nonKey})
	}
	v := viewers[0]
	if v.dropped.Load() == 0 {
		t.Fatal("slow viewer did not report dropped frames")
	}
	if v.queued.Load() > viewerQueueBytes {
		t.Fatalf("viewer queue exceeded byte bound: %d", v.queued.Load())
	}
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	t.Logf("load streams=%d viewers=%d dropped=%d queued=%d alloc=%d", streamCount, streamCount*2, v.dropped.Load(), v.queued.Load(), mem.Alloc)
}
