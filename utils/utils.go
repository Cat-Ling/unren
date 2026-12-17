package utils

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// IsTTY reports whether f is connected to an interactive terminal.
func IsTTY(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if runtime.GOOS != "windows" {
		// On Unix, /dev/null is also a char device; treat it as non-interactive.
		if nullInfo, err := os.Stat(os.DevNull); err == nil && os.SameFile(info, nullInfo) {
			return false
		}
	}
	return true
}

// ClearTerminal clears the terminal screen when stdout is an interactive terminal.
func ClearTerminal() {
	if !IsTTY(os.Stdout) || os.Getenv("TERM") == "dumb" {
		return
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/c", "cls")
	} else {
		cmd = exec.Command("clear")
	}
	cmd.Stdout = os.Stdout
	_ = cmd.Run()
}

// FileExists reports whether path exists and is a regular (non-directory) entry.
func FileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

// DirExists reports whether path exists and is a directory.
func DirExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.IsDir()
}

// FindFilesWithExtension finds all files with a given extension in a directory (recursive).
func FindFilesWithExtension(dir, ext string) ([]string, error) {
	return FindFilesWithExtensions(dir, ext)
}

// FindFilesWithExtensions finds all files matching any of the given extensions (case-insensitive, recursive).
func FindFilesWithExtensions(dir string, exts ...string) ([]string, error) {
	allowed := make(map[string]bool, len(exts))
	for _, ext := range exts {
		ext = strings.ToLower(ext)
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		allowed[ext] = true
	}

	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	var matched []string
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() && allowed[strings.ToLower(filepath.Ext(path))] {
			matched = append(matched, path)
		}
		return nil
	})

	return matched, err
}

// FormatBytes formats bytes into a human-readable string.
func FormatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
