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

func TestParseUnrpycFailuresBoundaryAndMultiLineTraceback(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.rpyc")
	extraA := filepath.Join(dir, "extra_a.rpyc")
	for _, f := range []string{a, extraA} {
		if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	output := strings.Join([]string{
		"Decompiling " + extraA + " to " + filepath.Join(dir, "extra_a.rpy") + "...",
		"Traceback (most recent call last):",
		"  File 'unrpyc.py', line 10, in decompile_rpyc",
		"  File 'decompiler/__init__.py', line 20, in pprint",
		"  File 'decompiler/ast.py', line 30, in visit",
		"ValueError: synthetic failure",
		"Error while decompiling " + extraA + ":",
	}, "\n")

	failed := parseUnrpycFailures(output, []string{a, extraA}, dir)
	if failed[a] {
		t.Fatalf("a.rpyc must not be marked failed when only extra_a.rpyc failed")
	}
	if !failed[extraA] {
		t.Fatalf("extra_a.rpyc should be marked failed across >2-line traceback")
	}
}

func TestDecompileAllRPYCCrashDoesNotMarkCleanable(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "game")
	if err := os.MkdirAll(gameDir, 0755); err != nil {
		t.Fatal(err)
	}
	rpyc := filepath.Join(gameDir, "script.rpyc")
	rpy := filepath.Join(gameDir, "script.rpy")
	if err := os.WriteFile(rpyc, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rpy, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	crashPy := filepath.Join(root, "fake_python.sh")
	if err := os.WriteFile(crashPy, []byte("#!/bin/sh\necho 'SyntaxError: boom' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		GameInfo:  &detector.GameInfo{RootDir: root, GameDir: gameDir, RPYCFiles: []string{rpyc}},
		PythonExe: crashPy,
		IsPython3: true,
	}
	defer r.Cleanup()

	res, _ := r.DecompileAllRPYC(true)
	if len(res.Cleanable) != 0 {
		t.Fatalf("expected 0 cleanable files on python crash, got %d", len(res.Cleanable))
	}
	if res.Failed != 1 {
		t.Fatalf("expected 1 failed file on python crash, got %d", res.Failed)
	}
}
