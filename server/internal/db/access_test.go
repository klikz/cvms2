package db

import (
	"path/filepath"
	"testing"

	"cvms/shared/protocol"
)

func TestAccess(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	u := &User{Username: "bob", PasswordHash: "x", Role: RoleUser}
	if err := d.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	c1, c2 := &Client{UID: "c1"}, &Client{UID: "c2"}
	for _, c := range []*Client{c1, c2} {
		if err := d.CreateClient(c); err != nil {
			t.Fatal(err)
		}
	}
	ids1, err := d.SyncCameras(c1.ID, []protocol.CameraInfo{{ID: "a"}, {ID: "b"}, {ID: "c"}})
	if err != nil {
		t.Fatal(err)
	}
	ids2, err := d.SyncCameras(c2.ID, []protocol.CameraInfo{{ID: "x"}})
	if err != nil {
		t.Fatal(err)
	}

	err = d.SetAccess(u.ID, []ClientAccess{
		{ClientID: c1.ID, Cameras: []int64{ids1["a"], ids1["c"], ids2["x"]}}, // x is not c1's: ignored
		{ClientID: c2.ID, All: true},
		{ClientID: 999, All: true}, // unknown
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := d.UserAccess(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Camera(c1.ID, ids1["a"]) || a.Camera(c1.ID, ids1["b"]) || !a.Camera(c1.ID, ids1["c"]) {
		t.Fatalf("c1 cameras wrong: %v", a)
	}
	if !a.Camera(c2.ID, ids2["x"]) || !a.Camera(c2.ID, 12345) || a.Client(999) || a.Camera(c1.ID, ids2["x"]) {
		t.Fatalf("access wrong: %v", a)
	}
	us, err := d.UserWithAccess(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(us.Access) != 2 || us.Access[0].All || len(us.Access[0].Cameras) != 2 || !us.Access[1].All {
		t.Fatalf("user access: %+v", us.Access)
	}

	// a client limited to no valid camera is not granted
	if err := d.SetAccess(u.ID, []ClientAccess{{ClientID: c1.ID, Cameras: []int64{ids2["x"]}}, {ClientID: c2.ID}}); err != nil {
		t.Fatal(err)
	}
	if a, _ := d.UserAccess(u.ID); len(a) != 0 {
		t.Fatalf("want no access, got %v", a)
	}

	// back to "all cameras" via SetPermissions; deleting a client drops it
	if err := d.SetPermissions(u.ID, []int64{c1.ID, c2.ID}); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteClient(c1.ID); err != nil {
		t.Fatal(err)
	}
	all, err := d.Users()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || len(all[0].Clients) != 1 || all[0].Clients[0] != c2.ID {
		t.Fatalf("users: %+v", all[0])
	}
}
