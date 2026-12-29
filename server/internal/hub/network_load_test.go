package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/shared/media"
	"cvms/shared/protocol"
)

func writeLoadHello(t *testing.T, ws *websocket.Conn, uid string) {
	t.Helper()
	msg, err := protocol.Encode(protocol.TypeHello, protocol.Hello{
		ProtocolVersion: protocol.ProtocolVersion,
		ClientUID:       uid,
		Token:           "token",
		Name:            uid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatal(err)
	}
}

func readLoadEnvelope(t *testing.T, ws *websocket.Conn) protocol.Envelope {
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

func TestWebSocketNetworkLoad(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "network-load.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	h := New(d, config.Default())
	defer h.Close()
	mux := http.NewServeMux()
	mux.Handle(protocol.ClientWSPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.HandleClientWS(w, r, "127.0.0.1", func(string, string, string) {})
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + protocol.ClientWSPath

	const clientCount = 6
	type loadClient struct {
		ws     *websocket.Conn
		client *db.Client
		viewer []*Viewer
		start  protocol.StreamStart
	}
	clients := make([]*loadClient, 0, clientCount)
	for i := 0; i < clientCount; i++ {
		uid := fmt.Sprintf("load-client-%d", i)
		cl := &db.Client{UID: uid}
		if err := d.CreateClient(cl); err != nil {
			t.Fatal(err)
		}
		if err := d.SetClientStatus(cl.ID, protocol.StatusApproved, "token"); err != nil {
			t.Fatal(err)
		}
		camUID := fmt.Sprintf("load-cam-%d", i)
		if _, err := d.SyncCameras(cl.ID, []protocol.CameraInfo{{
			ID: camUID, Name: camUID, Online: true,
			Main: protocol.StreamInfo{Available: true, Codec: protocol.CodecH264},
			Sub:  protocol.StreamInfo{Available: true, Codec: protocol.CodecH264},
		}}); err != nil {
			t.Fatal(err)
		}
		ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		lc := &loadClient{ws: ws, client: cl}
		clients = append(clients, lc)
		writeLoadHello(t, ws, uid)
		env := readLoadEnvelope(t, ws)
		if env.Type != protocol.TypeStatus {
			t.Fatalf("client %s got %s instead of status", uid, env.Type)
		}
	}

	for _, lc := range clients {
		cams, err := d.Cameras(lc.client.ID)
		if err != nil || len(cams) != 1 {
			t.Fatalf("load cameras: %v, count=%d", err, len(cams))
		}
		v1, err := h.Subscribe(cams[0], protocol.ProfileSub, false)
		if err != nil {
			t.Fatal(err)
		}
		v2, err := h.Subscribe(cams[0], protocol.ProfileSub, false)
		if err != nil {
			t.Fatal(err)
		}
		lc.viewer = []*Viewer{v1, v2}
		env := readLoadEnvelope(t, lc.ws)
		if env.Type != protocol.TypeStreamStart {
			t.Fatalf("got %s instead of stream_start", env.Type)
		}
		if err := json.Unmarshal(env.Data, &lc.start); err != nil {
			t.Fatal(err)
		}
		info, err := protocol.Encode(protocol.TypeStreamInfo, protocol.StreamInfoMsg{
			StreamID: lc.start.StreamID, Codec: protocol.CodecH264,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := lc.ws.WriteMessage(websocket.TextMessage, info); err != nil {
			t.Fatal(err)
		}
		codecReady := false
		deadline := time.Now().Add(2 * time.Second)
		for !codecReady {
			h.mu.Lock()
			c := h.conns[lc.client.ID]
			h.mu.Unlock()
			s, r := h.lookup(c, lc.start.StreamID)
			if s != nil && r != nil {
				s.mu.Lock()
				codecReady = r.codec == protocol.CodecH264
				s.mu.Unlock()
			}
			if !codecReady {
				if time.Now().After(deadline) {
					t.Fatal("stream codec was not updated")
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		frame := protocol.EncodeBin(protocol.BinVideo, lc.start.StreamID, time.Now().UnixMicro(),
			media.JoinAnnexB(media.AU{{0x67, 1}, {0x68, 1}, {0x65, 0x88}}))
		if err := lc.ws.WriteMessage(websocket.BinaryMessage, frame); err != nil {
			t.Fatal(err)
		}
		for _, viewer := range lc.viewer {
			select {
			case f := <-viewer.Frames():
				viewer.Release(f)
				if !f.Key {
					t.Fatal("network load viewer did not receive a keyframe")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("network load viewer did not receive video")
			}
		}
	}
	stats := h.Stats()
	if stats["clients_connected"] != clientCount || stats["streams"] != clientCount || stats["viewers"] != clientCount*2 {
		t.Fatalf("unexpected network load stats: %+v", stats)
	}
	for _, lc := range clients {
		lc.ws.Close()
	}
}
