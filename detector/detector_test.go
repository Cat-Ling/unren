package detector

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectGameLayouts(t *testing.T) {
	t.Run("root and game subdir with pycache fallback", func(t *testing.T) {
		root := t.TempDir()
		gameDir := filepath.Join(root, "game")
		if err := os.MkdirAll(gameDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "renpy", "__pycache__"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(gameDir, "mod.rpymc"), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}

		info, err := DetectGame(root)
		if err != nil {
			t.Fatalf("DetectGame(root) failed: %v", err)
		}
		if info.RenPyVersion != 8 {
			t.Fatalf("expected RenPyVersion 8 via __pycache__, got %d", info.RenPyVersion)
		}
		if len(info.RPYCFiles) != 1 {
			t.Fatalf("expected 1 .rpymc file, got %d", len(info.RPYCFiles))
		}

		fromGame, err := DetectGame(gameDir)
		if err != nil {
			t.Fatalf("DetectGame(gameDir) failed: %v", err)
		}
		if fromGame.RootDir != root || fromGame.GameDir != gameDir {
			t.Fatalf("unexpected paths: root=%s game=%s", fromGame.RootDir, fromGame.GameDir)
		}
	})

	t.Run("macOS app bundle", func(t *testing.T) {
		app := filepath.Join(t.TempDir(), "Sample.app")
		gameDir := filepath.Join(app, "Contents", "Resources", "autorun", "game")
		libDir := filepath.Join(app, "Contents", "Resources", "lib", "py3-mac-universal")
		if err := os.MkdirAll(gameDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(libDir, 0755); err != nil {
			t.Fatal(err)
		}

		info, err := DetectGame(app)
		if err != nil {
			t.Fatalf("DetectGame(.app) failed: %v", err)
		}
		if info.Name != "Sample.app" {
			t.Fatalf("expected Name Sample.app, got %q", info.Name)
		}
		if !info.HasLib || info.RenPyVersion != 8 {
			t.Fatalf("expected HasLib=true and RenPyVersion=8, got HasLib=%v ver=%d", info.HasLib, info.RenPyVersion)
		}
	})
}
