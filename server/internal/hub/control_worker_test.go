package hub

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"cvms/server/internal/config"
	"cvms/server/internal/db"
	"cvms/shared/protocol"
)

func TestControlWorkerBatchesCameraStatus(t *testing.T) {
	d, err := db.Open(filepath.Join(t.TempDir(), "control-worker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	cfg := config.Default()
	h := New(d, cfg)
	defer h.Close()
	client := &db.Client{UID: "client"}
	if err := d.CreateClient(client); err != nil {
		t.Fatal(err)
	}
	ids, err := d.SyncCameras(client.ID, []protocol.CameraInfo{{ID: "a"}, {ID: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	c := &conn{h: h, clientID: client.ID, control: make(chan protocol.Envelope, 4), done: make(chan struct{})}
	h.mu.Lock()
	h.conns[client.ID] = c
	h.mu.Unlock()
	c.controlWG.Add(1)
	go h.controlWorker(c)
	for _, status := range []protocol.CameraStatus{{ID: "a", Online: true}, {ID: "b", Online: true}} {
		data, err := json.Marshal(status)
		if err != nil {
			t.Fatal(err)
		}
		c.control <- protocol.Envelope{Type: protocol.TypeCameraStatus, Data: data}
	}
	time.Sleep(300 * time.Millisecond)
	for uid, id := range ids {
		cam, err := d.CameraByID(id)
		if err != nil {
			t.Fatal(err)
		}
		if !cam.Online {
			t.Fatalf("camera %s was not updated by batch worker", uid)
		}
	}
	c.close()
	c.controlWG.Wait()
}
