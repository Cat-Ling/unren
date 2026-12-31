package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReorderArgs(t *testing.T) {
	got, err := reorderArgs([]string{"/path/to/game", "-e", "-d", "--quicksave-key", "K_F6"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"-e", "-d", "--quicksave-key", "K_F6", "/path/to/game"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	gotDash, err := reorderArgs([]string{"-e", "--", "-dashgame"})
	if err != nil {
		t.Fatalf("unexpected error for --: %v", err)
	}
	wantDash := []string{"-e", "--", "-dashgame"}
	if !reflect.DeepEqual(gotDash, wantDash) {
		t.Fatalf("got %v, want %v", gotDash, wantDash)
	}

	if _, err := reorderArgs([]string{"/path/to/game", "--quicksave-key"}); err == nil {
		t.Fatalf("expected error for dangling --quicksave-key, got nil")
	}
}

func TestReorderArgsSlotKey(t *testing.T) {
	got, err := reorderArgs([]string{"/path/to/game", "-e", "--rpa-key", "aa", "--slot-key", "bb"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"-e", "--rpa-key", "aa", "--slot-key", "bb", "/path/to/game"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, err := reorderArgs([]string{"/path/to/game", "--slot-key"}); err == nil {
		t.Fatal("expected error for dangling --slot-key")
	}
}

func TestRunAllWithSaveLocalAndList(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "game")
	if err := os.MkdirAll(gameDir, 0755); err != nil {
		t.Fatal(err)
	}

	if code := run([]string{"--all", "--save-local", root}); code != 0 {
		t.Fatalf("run(--all --save-local) exited %d, want 0", code)
	}

	for _, name := range []string{
		"unren-dev.rpy",
		"unren-quick.rpy",
		"unren-skip.rpy",
		"unren-rollback.rpy",
		"unren-save-location.rpy",
	} {
		if _, err := os.Stat(filepath.Join(gameDir, name)); err != nil {
			t.Fatalf("expected patch file %s to be created: %v", name, err)
		}
	}

	// Verify -l combined with --all runs cleanly (invalid RPA fails listing instead of being ignored).
	badRPA := filepath.Join(gameDir, "bad.rpa")
	if err := os.WriteFile(badRPA, []byte("not an archive"), 0644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"-l", "--all", root}); code == 0 {
		t.Fatal("expected run(-l --all) to report failure on invalid bad.rpa instead of ignoring -l")
	}
}
