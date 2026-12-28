package webui

import (
	"context"
	"testing"
)

func TestParseRange(t *testing.T) {
	cases := map[string]int{
		"192.168.1.64":              1,
		"192.168.1.10-50":           41,
		"192.168.1.250-192.168.2.5": 12,
		"10.0.0.0/30":               2,
		"10.0.0.0/24":               254,
	}
	for in, n := range cases {
		ips, err := parseRange(in)
		if err != nil || len(ips) != n {
			t.Errorf("%s: got %d (%v), want %d", in, len(ips), err, n)
		}
	}
	for _, bad := range []string{"", "abc", "10.0.0.50-10", "10.0.0.0/16", "10.0.0.1-999"} {
		if _, err := parseRange(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	ips, _ := parseRange("192.168.1.10-12")
	if ips[0].String() != "192.168.1.10" || ips[2].String() != "192.168.1.12" {
		t.Fatalf("%v", ips)
	}
}

// The NVR channel import records the camera's own address; editor requests
// do not carry it and must not wipe the stored value.
func TestSaveCameraCamIP(t *testing.T) {
	s := testServer(t)
	cam, _, err := s.saveCamera(context.Background(), "", cameraReq{
		Name: "NVR CH 3", Username: "admin", MainURL: "rtsp://127.0.0.1:1/live", CamIP: "10.9.8.7",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cam.CamIP != "10.9.8.7" {
		t.Fatalf("CamIP = %q, want 10.9.8.7", cam.CamIP)
	}
	cam2, _, err := s.saveCamera(context.Background(), cam.ID, cameraReq{
		Name: "NVR CH 3", Username: "admin", MainURL: "rtsp://127.0.0.1:1/live",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cam2.CamIP != "10.9.8.7" {
		t.Fatalf("edit lost CamIP: %q", cam2.CamIP)
	}
	cam3, _, err := s.saveCamera(context.Background(), "", cameraReq{
		Name: "Direct", Username: "admin", MainURL: "rtsp://127.0.0.1:2/live",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cam3.CamIP != "" {
		t.Fatalf("direct camera CamIP = %q, want empty", cam3.CamIP)
	}
}
