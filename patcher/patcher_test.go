package patcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPatcherAllFilesAndQuickSaveKeymapList(t *testing.T) {
	gameDir := t.TempDir()
	p := New(gameDir, &Config{QuickSaveKey: "K_F6", QuickLoadKey: "K_F10"})

	if err := p.EnableAll(); err != nil {
		t.Fatalf("EnableAll failed: %v", err)
	}

	quickBytes, err := os.ReadFile(filepath.Join(gameDir, "unren-quick.rpy"))
	if err != nil {
		t.Fatal(err)
	}
	quick := string(quickBytes)
	if !strings.Contains(quick, "config.keymap['quickSave'] = ['K_F6']") {
		t.Fatalf("expected list keysym for quickSave, got:\n%s", quick)
	}
	if !strings.Contains(quick, "config.keymap['quickLoad'] = ['K_F10']") {
		t.Fatalf("expected list keysym for quickLoad, got:\n%s", quick)
	}

	for _, name := range PatchFiles() {
		if _, err := os.Stat(filepath.Join(gameDir, name)); err != nil {
			t.Fatalf("missing patch file %s: %v", name, err)
		}
	}

	if err := p.RemoveAll(); err != nil {
		t.Fatalf("RemoveAll failed: %v", err)
	}
	for _, name := range PatchFiles() {
		if _, err := os.Stat(filepath.Join(gameDir, name)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed", name)
		}
	}
}

func TestValidateKeyName(t *testing.T) {
	valid := []string{"K_F5", "K_F9", "shift_K_s", "ctrl_K_F5", "a", "K_PLUS", "alt_K_1"}
	for _, k := range valid {
		if err := validateKeyName(k); err != nil {
			t.Errorf("expected valid key %q, got error: %v", k, err)
		}
	}
	invalid := []string{"", "K_F5 ", "K_F5' + os.system('id')", "K_F5{bad}", "K_F5\n", "K_F5;"}
	for _, k := range invalid {
		if err := validateKeyName(k); err == nil {
			t.Errorf("expected error for invalid key %q, got nil", k)
		}
	}
}
