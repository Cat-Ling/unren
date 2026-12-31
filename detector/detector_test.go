package detector

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectGameDescendingRPAOrderAndVCVersion(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "game")
	renpyDir := filepath.Join(root, "renpy")
	libDir := filepath.Join(root, "lib")
	for _, d := range []string{gameDir, renpyDir, filepath.Join(libDir, "py2-linux-x86_64"), filepath.Join(libDir, "py3-linux-x86_64")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	// Create archives out of order; Ren'Py loader expects descending order.
	for _, name := range []string{"archive.rpa", "scripts.rpa", "patch_02.rpa"} {
		if err := os.WriteFile(filepath.Join(gameDir, name), []byte("RPA-3.0 "), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// vc_version.py says Ren'Py 7 even though lib/ has both py2 and py3 dirs.
	vcPy := "branch = 'fix'\nnightly = False\nofficial = True\nversion_tuple = (7, 8, 2, 24090902)\nversion = '7.8.2.24090902'\n"
	if err := os.WriteFile(filepath.Join(renpyDir, "vc_version.py"), []byte(vcPy), 0644); err != nil {
		t.Fatal(err)
	}

	info, err := DetectGame(root)
	if err != nil {
		t.Fatalf("DetectGame failed: %v", err)
	}
	if info.RenPyVersion != 7 {
		t.Fatalf("expected RenPyVersion 7 from vc_version.py, got %d", info.RenPyVersion)
	}
	if len(info.RPAFiles) != 3 {
		t.Fatalf("expected 3 RPA files, got %d", len(info.RPAFiles))
	}
	gotNames := []string{
		filepath.Base(info.RPAFiles[0]),
		filepath.Base(info.RPAFiles[1]),
		filepath.Base(info.RPAFiles[2]),
	}
	wantNames := []string{"scripts.rpa", "patch_02.rpa", "archive.rpa"}
	for i := range wantNames {
		if gotNames[i] != wantNames[i] {
			t.Fatalf("RPAFiles[%d] = %q, want %q (full: %v)", i, gotNames[i], wantNames[i], gotNames)
		}
	}

	// Update vc_version.py to Ren'Py 8 using version string only.
	if err := os.WriteFile(filepath.Join(renpyDir, "vc_version.py"), []byte(`version = "8.3.4.24120703"`), 0644); err != nil {
		t.Fatal(err)
	}
	info8, err := DetectGame(root)
	if err != nil {
		t.Fatalf("DetectGame failed: %v", err)
	}
	if info8.RenPyVersion != 8 {
		t.Fatalf("expected RenPyVersion 8 from version string, got %d", info8.RenPyVersion)
	}
}

func TestDetectGameScriptVersionFallback(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "game")
	renpyDir := filepath.Join(root, "renpy")
	if err := os.MkdirAll(gameDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(renpyDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(gameDir, "script_version.txt"), []byte("(7, 8, 2)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info, err := DetectGame(root)
	if err != nil {
		t.Fatalf("DetectGame failed: %v", err)
	}
	if info.RenPyVersion != 7 {
		t.Fatalf("expected RenPyVersion 7 from script_version.txt fallback, got %d", info.RenPyVersion)
	}

	// vc_version.py takes precedence over script_version.txt when both exist.
	if err := os.WriteFile(filepath.Join(renpyDir, "vc_version.py"), []byte("version_tuple = (8, 3, 2, 0)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info2, err := DetectGame(root)
	if err != nil {
		t.Fatalf("DetectGame failed: %v", err)
	}
	if info2.RenPyVersion != 8 {
		t.Fatalf("expected RenPyVersion 8 from vc_version.py over script_version.txt, got %d", info2.RenPyVersion)
	}
}
