package patcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnableSaveLocationAndRemoveAll(t *testing.T) {
	gameDir := t.TempDir()
	p := New(gameDir, DefaultConfig())

	if err := p.EnableSaveLocation(); err != nil {
		t.Fatalf("EnableSaveLocation failed: %v", err)
	}

	target := filepath.Join(gameDir, "unren-save-location.rpy")
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("expected %s to exist: %v", target, err)
	}
	text := string(data)
	if !strings.Contains(text, "config.savedir") || !strings.Contains(text, "config.has_sync = None") {
		t.Fatalf("unexpected save-location content:\n%s", text)
	}

	if err := p.RemoveAll(); err != nil {
		t.Fatalf("RemoveAll failed: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed by RemoveAll", target)
	}
}
