package utils

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFileAndDirExists(t *testing.T) {
	tmp := t.TempDir()
	f := filepath.Join(tmp, "sample.txt")
	if err := os.WriteFile(f, []byte("ok"), 0644); err != nil {
		t.Fatal(err)
	}

	if !FileExists(f) {
		t.Fatalf("expected FileExists(%s) to be true", f)
	}
	if DirExists(f) {
		t.Fatalf("expected DirExists(%s) to be false for regular file", f)
	}
	if !DirExists(tmp) {
		t.Fatalf("expected DirExists(%s) to be true", tmp)
	}
	if FileExists(tmp) {
		t.Fatalf("expected FileExists(%s) to be false for directory", tmp)
	}
	if FileExists(filepath.Join(tmp, "missing")) || DirExists(filepath.Join(tmp, "missing")) {
		t.Fatal("expected false for missing paths")
	}
}

func TestExistsNoPanicOnPermissionError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 000 permission test requires non-root Unix")
	}
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(filepath.Join(locked, "game"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0755) })

	if DirExists(filepath.Join(locked, "game")) {
		t.Fatal("expected false when parent directory is unreadable")
	}
	if FileExists(filepath.Join(locked, "game")) {
		t.Fatal("expected false when parent directory is unreadable")
	}
}

func TestFindFilesWithExtensions(t *testing.T) {
	tmp := t.TempDir()
	sub := filepath.Join(tmp, "nested")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.rpyc", "b.RPYMC", "c.rpy"} {
		if err := os.WriteFile(filepath.Join(sub, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	found, err := FindFilesWithExtensions(tmp, ".rpyc", ".rpymc")
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 {
		t.Fatalf("expected 2 compiled files, got %d: %v", len(found), found)
	}
}
