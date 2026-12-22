package main

import (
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
