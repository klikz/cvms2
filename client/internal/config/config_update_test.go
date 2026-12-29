package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"cvms/client/internal/secret"
)

func newUpdateTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	s, _, err := Load(path, box)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestUpdateCallbackErrorDoesNotMutateConfig(t *testing.T) {
	s, _ := newUpdateTestStore(t)
	before := s.Get()
	wantErr := errors.New("stop")
	err := s.Update(func(c *Config) error {
		c.Name = "changed"
		c.Cameras = append(c.Cameras, Camera{ID: "new"})
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("got %v, want %v", err, wantErr)
	}
	after := s.Get()
	if after.Name != before.Name || len(after.Cameras) != len(before.Cameras) {
		t.Fatalf("failed callback mutated config: before=%+v after=%+v", before, after)
	}
}

func TestUpdateSaveErrorRestoresConfig(t *testing.T) {
	s, path := newUpdateTestStore(t)
	before := s.Get()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(c *Config) error {
		c.Name = "changed"
		return nil
	}); err == nil {
		t.Fatal("expected save to fail")
	}
	if after := s.Get(); after.Name != before.Name {
		t.Fatalf("save failure changed in-memory config: %q", after.Name)
	}
}
