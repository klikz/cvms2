package db

import (
	"path/filepath"
	"testing"

	"cvms/shared/protocol"
)

func TestSetCameraOnlineBatch(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "camera-batch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	client := &Client{UID: "client"}
	if err := d.CreateClient(client); err != nil {
		t.Fatal(err)
	}
	ids, err := d.SyncCameras(client.ID, []protocol.CameraInfo{{ID: "a"}, {ID: "b"}, {ID: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := d.SetCameraOnlineBatch(client.ID, map[string]bool{"a": true, "c": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(updated) != 2 || updated["a"] != ids["a"] || updated["c"] != ids["c"] {
		t.Fatalf("unexpected batch result: %v", updated)
	}
	for uid, want := range map[string]bool{"a": true, "b": false, "c": true} {
		cam, err := d.CameraByID(ids[uid])
		if err != nil {
			t.Fatal(err)
		}
		if cam.Online != want {
			t.Fatalf("camera %s online=%v, want %v", uid, cam.Online, want)
		}
	}
}
