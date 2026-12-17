package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/unren/unren-go/detector"
)

func TestTempDirIsolationAndCleanup(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "game")
	pycache := filepath.Join(root, "__pycache__")
	if err := os.MkdirAll(gameDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pycache, 0755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(pycache, "keep.pyc")
	if err := os.WriteFile(sentinel, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		GameInfo:  &detector.GameInfo{RootDir: root, GameDir: gameDir},
		IsPython3: true,
	}
	if err := r.SetupUnrpyc(); err != nil {
		t.Fatalf("SetupUnrpyc failed: %v", err)
	}
	if r.TempDir == root {
		t.Fatal("TempDir must not be GameInfo.RootDir")
	}
	tmpDir := r.TempDir
	r.Cleanup()

	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Fatalf("expected TempDir %s to be removed", tmpDir)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("Cleanup deleted pre-existing game __pycache__ file: %v", err)
	}
}

func TestGetPythonEnvDeduplicatesAndRespectsPythonLib(t *testing.T) {
	t.Setenv("PYTHONHOME", "/stale/home")
	t.Setenv("PYTHONPATH", "/stale/path")

	r := &Runner{
		PythonExe: "/usr/bin/python3",
		PythonLib: "",
		TempDir:   "/tmp/unren-test",
	}
	env := r.getPythonEnv()
	for _, kv := range env {
		if strings.HasPrefix(kv, "PYTHONHOME=") {
			t.Fatalf("PYTHONHOME should not be set when PythonLib is empty, got %s", kv)
		}
		if strings.HasPrefix(kv, "PYTHONPATH=") && strings.Contains(kv, "/stale/path") {
			t.Fatalf("stale PYTHONPATH leaked into env: %s", kv)
		}
	}
}
