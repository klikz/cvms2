package stream

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/server/internal/hub"
	"cvms/shared/media"
	"cvms/shared/protocol"
)

func writeLiveHello(t *testing.T, ws *websocket.Conn, uids ...string) {
	t.Helper()
	uid := "live-mse-client"
	if len(uids) > 0 {
		uid = uids[0]
	}
	msg, err := protocol.Encode(protocol.TypeHello, protocol.Hello{
		ProtocolVersion: protocol.ProtocolVersion,
		ClientUID:       uid,
		Token:           "token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatal(err)
	}
}

func readLiveEnvelope(t *testing.T, ws *websocket.Conn) protocol.Envelope {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, msg, err := ws.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var env protocol.Envelope
	if err := json.Unmarshal(msg, &env); err != nil {
		t.Fatal(err)
	}
	return env
}

func liveH264AU(t *testing.T) media.AU {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=s=320x240:r=25", "-frames:v", "2",
		"-pix_fmt", "yuv420p", "-c:v", "libx264", "-f", "h264", "pipe:1").Output()
	if err != nil {
		t.Skipf("cannot generate H.264 test stream: %v", err)
	}
	r := media.NewAUReader(bytes.NewReader(out), protocol.CodecH264)
	au, err := r.Next()
	if err != nil {
		t.Fatalf("no H.264 access unit: %v", err)
	}
	return au
}

func TestLiveMSEOutputIntegration(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "live-mse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	cfg := config.Default()
	cfg.RTSP.Enabled = false
	cfg.WebRTC.UDPPort = 0
	cfg.WebRTC.TCPPort = 0
	h := hub.New(d, cfg)
	defer h.Close()
	client := &db.Client{UID: "live-mse-client"}
	if err := d.CreateClient(client); err != nil {
		t.Fatal(err)
	}
	if err := d.SetClientStatus(client.ID, protocol.StatusApproved, "token"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SyncCameras(client.ID, []protocol.CameraInfo{{
		ID: "live-cam", Name: "live-cam", Online: true,
		Main: protocol.StreamInfo{Available: true, Codec: protocol.CodecH264},
		Sub:  protocol.StreamInfo{Available: true, Codec: protocol.CodecH264},
	}}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(protocol.ClientWSPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.HandleClientWS(w, r, "127.0.0.1", func(string, string, string) {})
	}))
	clientServer := httptest.NewServer(mux)
	defer clientServer.Close()
	clientURL := "ws" + strings.TrimPrefix(clientServer.URL, "http") + protocol.ClientWSPath
	clientWS, _, err := websocket.DefaultDialer.Dial(clientURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientWS.Close()
	writeLiveHello(t, clientWS)
	if env := readLiveEnvelope(t, clientWS); env.Type != protocol.TypeStatus {
		t.Fatalf("got %s instead of status", env.Type)
	}
	cams, err := d.Cameras(client.ID)
	if err != nil || len(cams) != 1 {
		t.Fatalf("load cameras: %v, count=%d", err, len(cams))
	}
	viewer, err := h.Subscribe(cams[0], protocol.ProfileSub, false)
	if err != nil {
		t.Fatal(err)
	}
	env := readLiveEnvelope(t, clientWS)
	if env.Type != protocol.TypeStreamStart {
		t.Fatalf("got %s instead of stream_start", env.Type)
	}
	var start protocol.StreamStart
	if err := json.Unmarshal(env.Data, &start); err != nil {
		t.Fatal(err)
	}

	mseServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeMSE(w, r, h, viewer, nil)
	}))
	defer mseServer.Close()
	mseURL := "ws" + strings.TrimPrefix(mseServer.URL, "http")
	mseWS, _, err := websocket.DefaultDialer.Dial(mseURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mseWS.Close()

	info, err := protocol.Encode(protocol.TypeStreamInfo, protocol.StreamInfoMsg{
		StreamID: start.StreamID, Codec: protocol.CodecH264,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := clientWS.WriteMessage(websocket.TextMessage, info); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		ready := false
		for _, debug := range h.StreamsDebug() {
			if debug.Codec == protocol.CodecH264 {
				ready = true
			}
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stream codec was not updated")
		}
		time.Sleep(5 * time.Millisecond)
	}
	au := liveH264AU(t)
	payload := media.JoinAnnexB(au)
	for i := 0; i < 2; i++ {
		frame := protocol.EncodeBin(protocol.BinVideo, start.StreamID, int64(i)*40000, payload)
		if err := clientWS.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
	}

	_ = mseWS.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, metadata, err := mseWS.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metadata, &meta); err != nil {
		t.Fatalf("MSE metadata is not JSON: %v", err)
	}
	if !strings.HasPrefix(meta["codec"].(string), "avc1.") {
		t.Fatalf("unexpected MSE codec: %+v", meta)
	}
	for i := 0; i < 2; i++ {
		_, segment, err := mseWS.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if len(segment) == 0 {
			t.Fatal("empty fMP4 segment")
		}
	}
}
