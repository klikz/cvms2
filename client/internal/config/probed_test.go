package config

import (
	"path/filepath"
	"testing"

	"cvms/client/internal/secret"
)

func TestSetStreamCodec(t *testing.T) {
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := Load(filepath.Join(dir, "config.yaml"), box)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Update(func(c *Config) error {
		c.Cameras = append(c.Cameras,
			Camera{ID: "a", Main: Stream{URL: "rtsp://10.0.0.5/main"}, Sub: Stream{URL: "rtsp://10.0.0.5/sub"}},
			Camera{ID: "b", Main: Stream{URL: "rtsp://10.0.0.6/main"}}) // no sub: sub uses main
		return nil
	})

	if ch, err := s.SetStreamCodec("a", "sub", "h264", 704, 576); err != nil || !ch {
		t.Fatalf("first save: changed=%v err=%v", ch, err)
	}
	if ch, _ := s.SetStreamCodec("a", "sub", "h264", 704, 576); ch {
		t.Fatal("same value must not count as a change")
	}
	a, _ := s.Camera("a")
	if a.Sub.Codec != "h264" || a.Sub.Width != 704 || a.Main.Codec != "" {
		t.Fatalf("wrong stream updated: %+v", a)
	}
	if ch, _ := s.SetStreamCodec("b", "sub", "h265", 1920, 1080); !ch {
		t.Fatal("sub without URL should update main")
	}
	b, _ := s.Camera("b")
	if b.Main.Codec != "h265" || b.Sub.Codec != "" {
		t.Fatalf("main not updated: %+v", b)
	}
	if ch, _ := s.SetStreamCodec("a", "main", "mjpeg", 0, 0); ch {
		t.Fatal("only h264/h265 are stored")
	}
	if ch, _ := s.SetStreamCodec("missing", "main", "h264", 0, 0); ch {
		t.Fatal("unknown camera")
	}
}
