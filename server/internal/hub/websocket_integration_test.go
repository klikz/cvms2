package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/shared/protocol"
)

func writeTestHello(t *testing.T, ws *websocket.Conn) {
	t.Helper()
	msg, err := protocol.Encode(protocol.TypeHello, protocol.Hello{
		ProtocolVersion: protocol.ProtocolVersion,
		ClientUID:       "integration-client",
		Token:           "token",
		Name:            "integration",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatal(err)
	}
}

func readTestStatus(t *testing.T, ws *websocket.Conn) protocol.Status {
	t.Helper()
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, msg, err := ws.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var env protocol.Envelope
	if err := json.Unmarshal(msg, &env); err != nil {
		t.Fatal(err)
	}
	if env.Type != protocol.TypeStatus {
		t.Fatalf("got message type %q", env.Type)
	}
	var status protocol.Status
	if err := json.Unmarshal(env.Data, &status); err != nil {
		t.Fatal(err)
	}
	return status
}

func TestWebSocketReconnectIntegration(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "websocket-integration.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	client := &db.Client{UID: "integration-client"}
	if err := d.CreateClient(client); err != nil {
		t.Fatal(err)
	}
	if err := d.SetClientStatus(client.ID, protocol.StatusApproved, "token"); err != nil {
		t.Fatal(err)
	}
	h := New(d, config.Default())
	defer h.Close()
	mux := http.NewServeMux()
	mux.Handle(protocol.ClientWSPath, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.HandleClientWS(w, r, "127.0.0.1", func(string, string, string) {})
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + protocol.ClientWSPath

	first, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	writeTestHello(t, first)
	if status := readTestStatus(t, first); status.Status != protocol.StatusApproved {
		t.Fatalf("first status = %q", status.Status)
	}

	second, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	writeTestHello(t, second)
	if status := readTestStatus(t, second); status.Status != protocol.StatusApproved {
		t.Fatalf("second status = %q", status.Status)
	}
	_ = first.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, _, err := first.ReadMessage(); err == nil {
		t.Fatal("old WebSocket remained open after replacement")
	}
	if !h.IsOnline(client.ID) {
		t.Fatal("replacement connection is not online")
	}
	second.Close()
	deadline := time.Now().Add(2 * time.Second)
	for h.IsOnline(client.ID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if h.IsOnline(client.ID) {
		t.Fatal("client remained online after disconnect")
	}
}
