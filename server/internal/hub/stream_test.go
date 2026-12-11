package hub

import (
	"encoding/json"
	"os/exec"
	"testing"
	"time"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/shared/ffmpegx"
	"cvms/shared/media"
	"cvms/shared/protocol"
)

func testHub(t *testing.T, fallback string) (*Hub, *conn) {
	t.Helper()
	cfg := config.Default()
	cfg.H265Fallback = fallback
	h := New(nil, cfg)
	h.pipe, h.pipeDone = ffmpegx.Pipeline{Name: "CPU", Encoder: "libx264"}, true
	c := &conn{clientID: 1, status: protocol.StatusApproved, out: make(chan outMsg, 100), done: make(chan struct{})}
	h.conns[1] = c
	return h, c
}

func nextStart(t *testing.T, c *conn) protocol.StreamStart {
	t.Helper()
	select {
	case m := <-c.out:
		var env protocol.Envelope
		_ = json.Unmarshal(m.data, &env)
		if env.Type != protocol.TypeStreamStart {
			t.Fatalf("want stream_start, got %s", env.Type)
		}
		var s protocol.StreamStart
		_ = json.Unmarshal(env.Data, &s)
		return s
	case <-time.After(time.Second):
		t.Fatal("no stream_start sent")
	}
	return protocol.StreamStart{}
}

var h265Key = media.AU{{0x40, 0x01, 1}, {0x42, 0x01, 1}, {0x44, 0x01, 1}, {0x26, 0x01, 0x80, 5}} // VPS SPS PPS IDR

func h265Cam() *db.Camera {
	return &db.Camera{ID: 7, ClientID: 1, CamUID: "cam", Main: protocol.StreamInfo{Available: true, Codec: "h265"}, Sub: protocol.StreamInfo{Available: true, Codec: "h265"}}
}

func TestH265PassthroughAndLazyTranscoder(t *testing.T) {
	h, c := testHub(t, "server")
	v1, _ := h.Subscribe(h265Cam(), "sub", true)
	if v1.Codec != "h265" {
		t.Fatalf("browser with H.265 should get h265, got %s", v1.Codec)
	}
	st := nextStart(t, c)
	if st.Codec != "" {
		t.Fatalf("native upstream expected, got %q", st.Codec)
	}
	h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: st.StreamID, Codec: "h265"})
	if v1.s.run.tc != nil || v1.s.run.tcStarting {
		t.Fatal("transcoder must not run without H.264 viewers")
	}
	h.onVideo(c, protocol.BinFrame{Type: protocol.BinVideo, ID: st.StreamID, TS: 1, Payload: media.JoinAnnexB(h265Key)})
	select {
	case f := <-v1.Frames():
		if f.Codec != "h265" || !f.Key || f.VPS == nil {
			t.Fatalf("bad frame %+v", f)
		}
	case <-time.After(time.Second):
		t.Fatal("h265 viewer got no frame")
	}

	v2, _ := h.Subscribe(h265Cam(), "sub", false)
	if v2.Codec != "h264" || v2.s != v1.s {
		t.Fatalf("H.264 viewer should share the native upstream: %s", v2.Codec)
	}
	v1.s.mu.Lock()
	starting := v1.s.run.tc != nil || v1.s.run.tcStarting
	v1.s.mu.Unlock()
	if !starting {
		t.Fatal("transcoder should start for the H.264 viewer")
	}
	h.Unsubscribe(v2)
	time.Sleep(200 * time.Millisecond) // let startTranscoder settle
	v1.s.mu.Lock()
	tc := v1.s.run.tc
	v1.s.mu.Unlock()
	if tc != nil {
		t.Fatal("transcoder must stop when the last H.264 viewer leaves")
	}
	h.Unsubscribe(v1)
}

func TestClientFallbackUsesSeparateUpstream(t *testing.T) {
	h, c := testHub(t, "client")
	v, _ := h.Subscribe(h265Cam(), "main", false)
	st := nextStart(t, c)
	if st.Codec != "h264" || v.Codec != "h264" {
		t.Fatalf("client fallback should request h264 from client: %+v", st)
	}
	h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: st.StreamID, Codec: "h264", Transcoded: true})
	if v.s.run.tc != nil || v.s.run.tcStarting {
		t.Fatal("server must not transcode in client fallback mode")
	}
	v2, _ := h.Subscribe(h265Cam(), "main", true)
	if v2.s == v.s {
		t.Fatal("H.265 viewer should use the native upstream")
	}
	if nextStart(t, c).Codec != "" {
		t.Fatal("native upstream expected")
	}
}

// A client without encoder capacity pushes H.265: browsers that can play it
// get it as it is, without a server transcoder and without reconnect loops.
func TestLimitedClientStream(t *testing.T) {
	h, c := testHub(t, "server")
	cam := h265Cam()
	cam.Sub.Codec = "h264" // announced by a client that forces H.264
	v, _ := h.Subscribe(cam, "sub", true)
	if v.Codec != "h264" {
		t.Fatalf("want h264, got %s", v.Codec)
	}
	st := nextStart(t, c)
	h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: st.StreamID, Codec: "h265", Limited: true})
	select {
	case <-v.Done():
	default:
		t.Fatal("viewer must reconnect")
	}
	v2, _ := h.Subscribe(cam, "sub", true)
	h.Unsubscribe(v)
	if v2.Codec != "h265" {
		t.Fatalf("want h265, got %s", v2.Codec)
	}
	v2.s.mu.Lock()
	defer v2.s.mu.Unlock()
	if v2.s.needTranscodeLocked(v2.s.run) || v2.s.run.tcStarting {
		t.Fatal("no server transcoder expected")
	}
}

// A transcoder whose ffmpeg dies must be replaced; otherwise H.264 viewers
// of an H.265 camera wait forever while the run itself looks healthy.
func TestCrashedTranscoderIsRestarted(t *testing.T) {
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skip("no false binary")
	}
	old := transcoderRetry
	transcoderRetry = 50 * time.Millisecond
	defer func() { transcoderRetry = old }()

	h, c := testHub(t, "server")
	h.ffmpeg = falseBin // exits at once, like a crashing ffmpeg
	v, _ := h.Subscribe(h265Cam(), "sub", false)
	st := nextStart(t, c)
	h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: st.StreamID, Codec: "h265"})

	deadline := time.Now().Add(3 * time.Second)
	for {
		v.s.mu.Lock()
		starts := v.s.run.tcStarts
		lastErr := v.s.lastErr
		v.s.mu.Unlock()
		if starts >= 3 {
			if lastErr == "" {
				t.Fatal("the crash should be reported in lastErr")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("transcoder was not restarted after crashing (starts=%d)", starts)
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.Unsubscribe(v)
	time.Sleep(150 * time.Millisecond)
	v.s.mu.Lock()
	defer v.s.mu.Unlock()
	if v.s.run != nil && (v.s.run.tc != nil || v.s.run.tcStarting) {
		t.Fatal("no transcoder restarts once the H.264 viewer left")
	}
}

// Before the first frame the watchdog waits longer (probe + RTSP + keyframe).
func TestWatchdogFirstFrameGrace(t *testing.T) {
	h, c := testHub(t, "server")
	cam := h265Cam()
	cam.Sub.Codec = "h264"
	v, _ := h.Subscribe(cam, "sub", false)
	st := nextStart(t, c)

	v.s.mu.Lock()
	v.s.lastFrame = time.Now().Add(-30 * time.Second) // 30 s without a first frame
	v.s.mu.Unlock()
	h.watchdog()
	if v.s.run == nil || v.s.run.id != st.StreamID {
		t.Fatal("run restarted before the first-frame limit")
	}

	h.onStreamInfo(c, protocol.StreamInfoMsg{StreamID: st.StreamID, Codec: "h264"})
	h.onVideo(c, protocol.BinFrame{Type: protocol.BinVideo, ID: st.StreamID, TS: 1, Payload: media.JoinAnnexB(media.AU{{0x67, 1}, {0x68, 1}, {0x65, 1}})})
	v.s.mu.Lock()
	v.s.lastFrame = time.Now().Add(-30 * time.Second) // frames stopped after the first
	v.s.mu.Unlock()
	h.watchdog()
	if v.s.run != nil {
		t.Fatal("run should be stopped once frames stop after the first one")
	}
	h.Unsubscribe(v)
}
