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

func TestEnableQuickSaveOverlayAndValidation(t *testing.T) {
	gameDir := t.TempDir()
	p := New(gameDir, &Config{QuickSaveKey: "K_F6", QuickLoadKey: "K_F10"})

	if err := p.EnableQuickSave(); err != nil {
		t.Fatalf("EnableQuickSave failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(gameDir, "unren-quick.rpy"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"config.overlay_screens", "screen unren_quick_keys():", `key "K_F6" action QuickSave()`, `key "K_F10" action QuickLoad()`} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in unren-quick.rpy:\n%s", want, text)
		}
	}

	bad := New(gameDir, &Config{QuickSaveKey: `K_F5") + bad`, QuickLoadKey: "K_F9"})
	if err := bad.EnableQuickSave(); err == nil {
		t.Fatal("expected error for invalid QuickSaveKey")
	}
}

func TestEnableRollbackAppendsKeymapAndBlocksRollback(t *testing.T) {
	gameDir := t.TempDir()
	p := New(gameDir, DefaultConfig())

	if err := p.EnableRollback(); err != nil {
		t.Fatalf("EnableRollback failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(gameDir, "unren-rollback.rpy"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"renpy.block_rollback = unren_noblock", "config.keymap.setdefault('rollback', [])", "rollback_keys.append(unren_key)"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in unren-rollback.rpy:\n%s", want, text)
		}
	}
}
