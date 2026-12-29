package stream

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/server/internal/hub"
	"cvms/shared/media"
	"cvms/shared/protocol"
)

func setupWebRTCFixture(t *testing.T) (*hub.Hub, *websocket.Conn, protocol.StreamStart, *hub.Viewer) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "live-webrtc.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.RTSP.Enabled = false
	cfg.WebRTC.UDPPort = 0
	cfg.WebRTC.TCPPort = 0
	h := hub.New(d, cfg)
	client := &db.Client{UID: "live-webrtc-client"}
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
	clientURL := "ws" + strings.TrimPrefix(clientServer.URL, "http") + protocol.ClientWSPath
	clientWS, _, err := websocket.DefaultDialer.Dial(clientURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clientWS.Close()
		clientServer.Close()
		h.Close()
		d.Close()
	})
	writeLiveHello(t, clientWS, "live-webrtc-client")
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
	return h, clientWS, start, viewer
}

func TestLiveWebRTCOutputIntegration(t *testing.T) {
	h, clientWS, start, viewer := setupWebRTCFixture(t)
	rtc, err := NewWebRTC(config.WebRTC{UDPPort: 0, TCPPort: 0})
	if err != nil {
		t.Fatal(err)
	}

	mediaEngine := &webrtc.MediaEngine{}
	if err := mediaEngine.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		PayloadType: 102,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(mediaEngine)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}
	packets := make(chan struct{}, 1)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		go func() {
			for {
				if _, _, err := track.ReadRTP(); err != nil {
					return
				}
				select {
				case packets <- struct{}{}:
				default:
				}
			}
		}()
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gather:
	case <-time.After(5 * time.Second):
		t.Fatal("client ICE gathering timed out")
	}
	offer = *pc.LocalDescription()
	answer, err := rtc.Answer(offer.SDP, h, viewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}

	au := liveH264AU(t)
	payload := media.JoinAnnexB(au)
	stop := make(chan struct{})
	sendErr := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		var ts int64
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				frame := protocol.EncodeBin(protocol.BinVideo, start.StreamID, ts, payload)
				if err := clientWS.WriteMessage(websocket.BinaryMessage, frame); err != nil {
					sendErr <- err
					return
				}
				ts += 40000
			}
		}
	}()
	defer close(stop)
	select {
	case <-packets:
	case err := <-sendErr:
		t.Fatalf("camera write failed: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("no RTP packet received from WebRTC output")
	}
}
