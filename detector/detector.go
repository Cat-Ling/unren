package detector

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/unren/unren-go/utils"
)

// GameInfo contains detected information about a Ren'Py game.
type GameInfo struct {
	Name         string
	RootDir      string
	GameDir      string
	RenPyVersion int // Major version (e.g. 7 or 8); 0 if unknown.
	RPAFiles     []string
	RPYCFiles    []string // Includes both .rpyc and .rpymc files.
	HasLib       bool
	LibDir       string
	HasRenPy     bool
}

// DetectGame attempts to detect a Ren'Py game from the given directory.
// It can be called from the game root, the game/ subdirectory, or a macOS .app bundle.
func DetectGame(dir string) (*GameInfo, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}

	info := &GameInfo{}

	// Standard Ren'Py macOS bundles place game assets under Contents/Resources/autorun
	macAutorun := filepath.Join(absDir, "Contents", "Resources", "autorun")
	if utils.DirExists(macAutorun) {
		info.Name = filepath.Base(absDir)
		absDir = macAutorun
	}

	if filepath.Base(absDir) == "game" && utils.DirExists(absDir) {
		info.GameDir = absDir
		info.RootDir = filepath.Dir(absDir)
	} else if utils.DirExists(filepath.Join(absDir, "game")) {
		info.RootDir = absDir
		info.GameDir = filepath.Join(absDir, "game")
	} else {
		return nil, &GameNotFoundError{Dir: absDir}
	}

	if info.Name == "" {
		info.Name = filepath.Base(info.RootDir)
	}

	libDir := filepath.Join(info.RootDir, "lib")
	if utils.DirExists(libDir) {
		info.HasLib = true
		info.LibDir = libDir
	} else {
		// macOS bundles may place lib/ in Contents/Resources/lib alongside autorun/
		parentLib := filepath.Join(filepath.Dir(info.RootDir), "lib")
		if utils.DirExists(parentLib) {
			info.HasLib = true
			info.LibDir = parentLib
		}
	}

	info.HasRenPy = utils.DirExists(filepath.Join(info.RootDir, "renpy"))
	info.RenPyVersion = detectRenPyVersion(info)
	rpaFiles, err := utils.FindFilesWithExtension(info.GameDir, ".rpa")
	if err != nil {
		return nil, fmt.Errorf("failed to scan %s for .rpa files: %w", info.GameDir, err)
	}
	rpycFiles, err := utils.FindFilesWithExtensions(info.GameDir, ".rpyc", ".rpymc")
	if err != nil {
		return nil, fmt.Errorf("failed to scan %s for .rpyc files: %w", info.GameDir, err)
	}
	// Match Ren'Py's descending archive loader priority so higher-priority archives extract first.
	sort.Sort(sort.Reverse(sort.StringSlice(rpaFiles)))
	info.RPAFiles = rpaFiles
	info.RPYCFiles = rpycFiles

	return info, nil
}

var (
	vcVersionTupleRe     = regexp.MustCompile(`(?m)^\s*version_tuple\s*=\s*\(\s*(\d+)\s*,`)
	vcVersionStringRe    = regexp.MustCompile(`(?m)^\s*version\s*=\s*['"](\d+)\.`)
	scriptVersionTupleRe = regexp.MustCompile(`^\s*\(\s*(\d+)\s*,`)
)

// parseVCVersionMajor reads renpy/vc_version.py (when present) and extracts the Ren'Py major version.
func parseVCVersionMajor(rootDir string) int {
	vcPath := filepath.Join(rootDir, "renpy", "vc_version.py")
	f, err := os.Open(vcPath)
	if err != nil {
		return 0
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, 64*1024))
	if err != nil {
		return 0
	}
	text := string(raw)
	for _, re := range []*regexp.Regexp{vcVersionTupleRe, vcVersionStringRe} {
		if m := re.FindStringSubmatch(text); len(m) == 2 {
			if major, convErr := strconv.Atoi(m[1]); convErr == nil && major >= 6 {
				return major
			}
		}
	}
	return 0
}

// parseScriptVersionMajor reads game/script_version.txt (when present) and extracts the Ren'Py major version.
func parseScriptVersionMajor(gameDir string) int {
	svPath := filepath.Join(gameDir, "script_version.txt")
	f, err := os.Open(svPath)
	if err != nil {
		return 0
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return 0
	}
	if m := scriptVersionTupleRe.FindSubmatch(raw); len(m) == 2 {
		if major, convErr := strconv.Atoi(string(m[1])); convErr == nil && major >= 6 {
			return major
		}
	}
	return 0
}

// detectRenPyVersion attempts to infer the Ren'Py major version (8 for Python 3, 7 for Python 2).
func detectRenPyVersion(info *GameInfo) int {
	if major := parseVCVersionMajor(info.RootDir); major > 0 {
		return major
	}
	if major := parseScriptVersionMajor(info.GameDir); major > 0 {
		return major
	}

	if info.HasLib {
		entries, err := os.ReadDir(info.LibDir)
		if err == nil {
			foundPy2 := false
			for _, entry := range entries {
				name := strings.ToLower(entry.Name())
				if strings.Contains(name, "py3") || strings.Contains(name, "python3") {
					return 8
				}
				if strings.Contains(name, "py2") || strings.Contains(name, "python2") {
					foundPy2 = true
				}
			}
			if foundPy2 {
				return 7
			}
		}
	}

	// __pycache__ is a directory created only by Python 3 (Ren'Py 8+)
	if utils.DirExists(filepath.Join(info.RootDir, "renpy", "__pycache__")) {
		return 8
	}

	return 0
}

// HasRPAFiles returns true if the game has RPA archive files.
func (g *GameInfo) HasRPAFiles() bool {
	return len(g.RPAFiles) > 0
}

// HasRPYCFiles returns true if the game has compiled RPYC/RPYMC files.
func (g *GameInfo) HasRPYCFiles() bool {
	return len(g.RPYCFiles) > 0
}

// GameNotFoundError is returned when a valid Ren'Py game cannot be detected.
type GameNotFoundError struct {
	Dir string
}

func (e *GameNotFoundError) Error() string {
	return "could not detect Ren'Py game in directory: " + e.Dir
}
