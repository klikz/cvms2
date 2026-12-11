package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/shared/protocol"

	"github.com/gorilla/websocket"
)

// A client approved while offline gets its token on the next connection
// instead of being reset to pending.
func TestApproveOfflineClient(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	h := New(d, &config.Config{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.HandleClientWS(w, r, "test", func(_, _, _ string) {})
	}))
	t.Cleanup(srv.Close)

	connect := func(token string) protocol.Status {
		t.Helper()
		ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		data, _ := json.Marshal(protocol.Hello{ClientUID: "u", Name: "c", Token: token})
		if err := ws.WriteJSON(protocol.Envelope{Type: protocol.TypeHello, Data: data}); err != nil {
			t.Fatal(err)
		}
		var env protocol.Envelope
		var st protocol.Status
		if err := ws.ReadJSON(&env); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(env.Data, &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	cl := &db.Client{UID: "u", Name: "c"}
	if err := d.CreateClient(cl); err != nil {
		t.Fatal(err)
	}
	if err := h.Approve(cl.ID); err != nil {
		t.Fatal(err)
	}
	st := connect("")
	if st.Status != protocol.StatusApproved || st.Token == "" {
		t.Fatalf("first connect: %+v", st)
	}
	// The token was lost before it was saved: it is sent again.
	if again := connect(""); again.Token != st.Token {
		t.Fatalf("redelivery: %+v", again)
	}
	// The client proves it has the token; from then on a wrong one is refused.
	if got := connect(st.Token); got.Status != protocol.StatusApproved || got.Token != "" {
		t.Fatalf("with token: %+v", got)
	}
	if got := connect(""); got.Status != protocol.StatusPending || got.Token != "" {
		t.Fatalf("lost token after confirmation: %+v", got)
	}
}
