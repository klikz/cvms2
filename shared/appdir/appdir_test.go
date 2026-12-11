package appdir

import (
	"os"
	"path/filepath"
	"testing"
)

// Test binaries live in a temp go-build folder, so Dir behaves as under `go run`.
func TestDirDev(t *testing.T) {
	wd := t.TempDir()
	t.Chdir(wd)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got := Dir(); got != wd {
		t.Fatalf("without builds config: got %s, want %s", got, wd)
	}
	built := filepath.Join(wd, "builds")
	if err := os.Mkdir(built, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(built, "config.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Dir(); got != built {
		t.Fatalf("with builds config: got %s, want %s", got, built)
	}
}
