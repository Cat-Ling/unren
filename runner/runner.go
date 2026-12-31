// Package runner executes embedded Python scripts (unrpyc) using
// either the game's bundled Python interpreter or a compatible system Python.
package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/unren/unren-go/detector"
	"github.com/unren/unren-go/files"
)

// Runner manages extraction and execution of embedded Python scripts.
type Runner struct {
	GameInfo  *detector.GameInfo
	TempDir   string
	PythonExe string
	PythonLib string
	IsPython3 bool
}

// DecompileResult summarizes a batch decompilation run.
type DecompileResult struct {
	Success   int
	Skipped   int
	Failed    int
	Cleanable []string // .rpyc/.rpymc paths verified to have a corresponding .rpy/.rpym on disk
}

// NewRunner creates a new runner for the detected game.
func NewRunner(gameInfo *detector.GameInfo) (*Runner, error) {
	r := &Runner{
		GameInfo: gameInfo,
	}

	pythonExe, pythonLib, isPy3, err := r.findPython()
	if err != nil {
		return nil, fmt.Errorf("failed to find Python: %w", err)
	}
	r.PythonExe = pythonExe
	r.PythonLib = pythonLib
	r.IsPython3 = isPy3

	if runtime.GOOS != "windows" && r.PythonExe != "" {
		if info, err := os.Stat(r.PythonExe); err == nil {
			if info.Mode()&0111 == 0 {
				if err := os.Chmod(r.PythonExe, info.Mode()|0111); err != nil {
					return nil, fmt.Errorf("failed to make Python executable: %w", err)
				}
			}
		}
	}

	return r, nil
}

// findPython locates a runnable Python interpreter for the current host OS.
// Order: bundled game interpreter matching host OS/arch -> OS-filtered walk of lib/ -> system Python fallback.
func (r *Runner) findPython() (string, string, bool, error) {
	if r.GameInfo.RootDir == "" {
		return "", "", false, fmt.Errorf("game root directory not set")
	}

	if r.GameInfo.HasLib && r.GameInfo.LibDir != "" {
		libDir := r.GameInfo.LibDir

		// macOS .app bundles may place the binary at Contents/MacOS/python
		if runtime.GOOS == "darwin" {
			for cur := libDir; cur != filepath.Dir(cur); cur = filepath.Dir(cur) {
				if filepath.Base(cur) == "Contents" {
					macExePath := filepath.Join(cur, "MacOS", "python")
					if info, err := os.Stat(macExePath); err == nil && !info.IsDir() {
						isPy3 := !(r.GameInfo.RenPyVersion > 0 && r.GameInfo.RenPyVersion < 8)
						pythonLib := r.findPythonLib(libDir, isPy3)
						return macExePath, pythonLib, isPy3, nil
					}
					break
				}
			}
		}

		osPrefix, archCandidates := hostPlatformTargets()

		// Prefer Python 3 (Ren'Py 8) unless Ren'Py <8 was explicitly detected
		checkOrder := []bool{true, false}
		if r.GameInfo.RenPyVersion > 0 && r.GameInfo.RenPyVersion < 8 {
			checkOrder = []bool{false, true}
		}

		for _, wantPy3 := range checkOrder {
			for _, arch := range archCandidates {
				var patterns []string
				if wantPy3 {
					patterns = []string{
						filepath.Join(libDir, fmt.Sprintf("py3-%s-%s", osPrefix, arch)),
						filepath.Join(libDir, fmt.Sprintf("python3-%s-%s", osPrefix, arch)),
					}
				} else {
					patterns = []string{
						filepath.Join(libDir, fmt.Sprintf("py2-%s-%s", osPrefix, arch)),
						filepath.Join(libDir, fmt.Sprintf("python2-%s-%s", osPrefix, arch)),
						filepath.Join(libDir, fmt.Sprintf("%s-%s", osPrefix, arch)),
					}
				}
				for _, pyDir := range patterns {
					if pythonExe := r.getPythonExe(pyDir); pythonExe != "" {
						pythonLib := r.findPythonLib(pyDir, wantPy3)
						return pythonExe, pythonLib, wantPy3, nil
					}
				}
			}
		}

		// Fallback: OS-filtered recursive search inside lib/
		if pythonExe, pythonLib, isPy3 := r.searchForPython(libDir); pythonExe != "" {
			return pythonExe, pythonLib, isPy3, nil
		}
	}

	// Final fallback: system Python on PATH (useful when inspecting cross-OS game builds)
	if pythonExe, isPy3 := findSystemPython(r.GameInfo.RenPyVersion); pythonExe != "" {
		return pythonExe, "", isPy3, nil
	}

	return "", "", false, fmt.Errorf("could not find a compatible Python interpreter in %s or on PATH", r.GameInfo.LibDir)
}

func hostPlatformTargets() (string, []string) {
	switch runtime.GOOS {
	case "windows":
		switch runtime.GOARCH {
		case "amd64":
			return "windows", []string{"x86_64", "i686"}
		case "arm64":
			return "windows", []string{"arm64", "x86_64", "i686"}
		default:
			return "windows", []string{"i686"}
		}
	case "darwin":
		switch runtime.GOARCH {
		case "arm64":
			return "mac", []string{"universal", "arm64", "x86_64"}
		default:
			return "mac", []string{"universal", "x86_64"}
		}
	default: // linux and other Unix-like
		switch runtime.GOARCH {
		case "amd64":
			return "linux", []string{"x86_64", "i686"}
		case "arm64":
			return "linux", []string{"aarch64", "arm64"}
		case "arm":
			return "linux", []string{"armv7l", "arm"}
		default:
			return "linux", []string{"i686"}
		}
	}
}

func findSystemPython(renpyVersion int) (string, bool) {
	if renpyVersion > 0 && renpyVersion < 8 {
		for _, name := range []string{"python2", "python2.7"} {
			if path, err := exec.LookPath(name); err == nil {
				out, err := exec.Command(path, "-c", "import sys; print(sys.version_info[0])").Output()
				if err == nil && strings.TrimSpace(string(out)) == "2" {
					return path, false
				}
			}
		}
	}
	for _, name := range []string{"python3", "python"} {
		if path, err := exec.LookPath(name); err == nil {
			// Verify interpreter is runnable (skips broken Windows Store stubs) and meets unrpyc v2 >=3.9 requirement
			out, err := exec.Command(path, "-c", "import sys; print('%d.%d' % sys.version_info[:2])").Output()
			if err != nil {
				continue
			}
			ver := strings.TrimSpace(string(out))
			parts := strings.Split(ver, ".")
			if len(parts) < 2 {
				continue
			}
			if parts[0] == "2" {
				return path, false
			}
			if parts[0] == "3" {
				minor := 0
				for _, ch := range parts[1] {
					if ch >= '0' && ch <= '9' {
						minor = minor*10 + int(ch-'0')
					}
				}
				if minor >= 9 {
					return path, true
				}
			}
		}
	}
	return "", false
}

// getPythonExe returns the python executable path if it exists in pyDir.
func (r *Runner) getPythonExe(pyDir string) string {
	var names []string
	if runtime.GOOS == "windows" {
		names = []string{"python.exe", "python3.exe"}
	} else {
		names = []string{"python", "python3"}
	}

	for _, exeName := range names {
		pythonPath := filepath.Join(pyDir, exeName)
		if info, err := os.Stat(pythonPath); err == nil && !info.IsDir() {
			return pythonPath
		}
	}
	return ""
}

// searchForPython recursively searches libDir for a host-OS-compatible python executable.
// When RenPyVersion is known, it prefers a matching major version instead of the first alphabetical hit.
func (r *Runner) searchForPython(libDir string) (string, string, bool) {
	var pythonNames []string
	if runtime.GOOS == "windows" {
		pythonNames = []string{"python.exe", "python3.exe"}
	} else {
		pythonNames = []string{"python", "python3"}
	}

	type candidate struct {
		path  string
		dir   string
		isPy3 bool
	}
	var candidates []candidate

	_ = filepath.Walk(libDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			lower := strings.ToLower(info.Name())
			if runtime.GOOS == "linux" && (strings.Contains(lower, "windows") || strings.Contains(lower, "-mac-") || strings.Contains(lower, "darwin")) {
				return filepath.SkipDir
			}
			if runtime.GOOS == "darwin" && (strings.Contains(lower, "windows") || strings.Contains(lower, "linux")) {
				return filepath.SkipDir
			}
			if runtime.GOOS == "windows" && (strings.Contains(lower, "linux") || strings.Contains(lower, "-mac-") || strings.Contains(lower, "darwin")) {
				return filepath.SkipDir
			}
			return nil
		}
		for _, name := range pythonNames {
			if strings.EqualFold(info.Name(), name) {
				lowerPath := strings.ToLower(path)
				isPy3 := strings.Contains(lowerPath, "py3") || strings.Contains(lowerPath, "python3")
				candidates = append(candidates, candidate{
					path:  path,
					dir:   filepath.Dir(path),
					isPy3: isPy3,
				})
				break
			}
		}
		return nil
	})

	if len(candidates) == 0 {
		return "", "", false
	}

	chosen := candidates[0]
	wantPy2 := r.GameInfo.RenPyVersion > 0 && r.GameInfo.RenPyVersion < 8
	wantPy3 := r.GameInfo.RenPyVersion >= 8
	if wantPy2 || wantPy3 {
		for _, c := range candidates {
			if (wantPy2 && !c.isPy3) || (wantPy3 && c.isPy3) {
				chosen = c
				break
			}
		}
	}

	pythonLib := r.findPythonLib(chosen.dir, chosen.isPy3)
	return chosen.path, pythonLib, chosen.isPy3
}

// findPythonLib locates the Python standard library matching the interpreter major version.
// Ren'Py 8 (and modern Ren'Py 7) keeps it beside the platform directory (e.g. lib/python3.9),
// while legacy builds place it inside the interpreter directory or as a .zip archive.
func (r *Runner) findPythonLib(pythonHome string, isPy3 bool) string {
	major := "2"
	if isPy3 {
		major = "3"
	}

	legacyLib := filepath.Join(pythonHome, "Lib")
	if info, err := os.Stat(filepath.Join(legacyLib, "encodings")); err == nil && info.IsDir() {
		return legacyLib
	}

	parent := filepath.Dir(pythonHome)
	patterns := [][2]string{
		{filepath.Join(pythonHome, "lib"), "python" + major + "*"},
		{pythonHome, "python" + major + "*"},
		{parent, "python" + major + "*"},
	}
	if !isPy3 {
		patterns = append(patterns, [2]string{parent, "pythonlib2*"})
	}

	// Use os.ReadDir + filepath.Match on entry names so "[" in game paths is never treated as a glob.
	for _, p := range patterns {
		dir, namePattern := p[0], strings.ToLower(p[1])
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			matched, err := filepath.Match(namePattern, strings.ToLower(entry.Name()))
			if err != nil || !matched {
				continue
			}
			candidate := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				if info, err := os.Stat(filepath.Join(candidate, "encodings")); err == nil && info.IsDir() {
					return candidate
				}
			} else if strings.EqualFold(filepath.Ext(candidate), ".zip") {
				return candidate
			}
		}
	}

	return ""
}

// SetupTempDir creates an isolated temporary directory for embedded decompiler scripts.
func (r *Runner) SetupTempDir() error {
	if r.TempDir == "" {
		tmpDir, err := os.MkdirTemp("", "unren-*")
		if err != nil {
			return fmt.Errorf("failed to create temp directory: %w", err)
		}
		r.TempDir = tmpDir
	}
	return nil
}

// SetupUnrpyc extracts the unrpyc decompiler into the isolated temp directory.
func (r *Runner) SetupUnrpyc() error {
	if r.TempDir == "" {
		if err := r.SetupTempDir(); err != nil {
			return err
		}
	}

	return files.ExtractUnrpyc(r.TempDir, r.IsPython3)
}

// Cleanup removes the isolated temporary directory without touching the game folder.
func (r *Runner) Cleanup() {
	if r.TempDir == "" {
		return
	}
	_ = os.RemoveAll(r.TempDir)
	r.TempDir = ""
}

// getPythonEnv returns a clean environment for running embedded Python scripts.
func (r *Runner) getPythonEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "PYTHONHOME=") ||
			strings.HasPrefix(upper, "PYTHONPATH=") ||
			strings.HasPrefix(upper, "PYTHONIOENCODING=") ||
			strings.HasPrefix(upper, "PYTHONUTF8=") {
			continue
		}
		env = append(env, kv)
	}

	var paths []string
	// Only override PYTHONHOME when a bundled stdlib was actually verified.
	if r.PythonLib != "" {
		exeDir := filepath.Dir(r.PythonExe)
		pythonHome := exeDir
		if r.IsPython3 || filepath.Base(exeDir) == "MacOS" {
			if libDir := filepath.Dir(r.PythonLib); strings.EqualFold(filepath.Base(libDir), "lib") {
				pythonHome = filepath.Dir(libDir)
			}
		}
		env = append(env, fmt.Sprintf("PYTHONHOME=%s", pythonHome))
		paths = append(paths, pythonHome)
		// Ren'Py 7 Windows splits stdlib across <exeDir>/Lib (site.pyo, os.pyo) and lib/pythonlib2.7 (encodings/).
		if !r.IsPython3 {
			exeLib := filepath.Join(exeDir, "Lib")
			if info, err := os.Stat(exeLib); err == nil && info.IsDir() && !strings.EqualFold(exeLib, r.PythonLib) {
				paths = append(paths, exeLib)
			}
		}
		paths = append(paths, r.PythonLib)
	}

	if r.TempDir != "" {
		paths = append(paths, r.TempDir, filepath.Join(r.TempDir, "decompiler"))
	}

	if len(paths) > 0 {
		sep := string(os.PathListSeparator)
		env = append(env, fmt.Sprintf("PYTHONPATH=%s", strings.Join(paths, sep)))
	}

	env = append(env, "PYTHONIOENCODING=utf-8:replace")
	if r.IsPython3 {
		env = append(env, "PYTHONUTF8=1")
	}

	return env
}

var globEscaper = strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]")

// escapeGlobPath escapes glob metacharacters because unrpyc expands CLI arguments with glob.glob().
func escapeGlobPath(p string) string {
	return globEscaper.Replace(p)
}

// expectedSourcePath maps foo.rpyc -> foo.rpy and foo.rpymc -> foo.rpym.
func expectedSourcePath(compiledPath string) string {
	ext := filepath.Ext(compiledPath)
	base := strings.TrimSuffix(compiledPath, ext)
	if strings.EqualFold(ext, ".rpymc") {
		return base + ".rpym"
	}
	return base + ".rpy"
}

// DecompileAllRPYC decompiles all .rpyc and .rpymc files in the game directory.
// It batches files per invocation for performance while verifying each output file individually.
func (r *Runner) DecompileAllRPYC(force bool) (*DecompileResult, error) {
	return r.DecompileAllRPYCContext(context.Background(), force)
}

// DecompileAllRPYCContext is like DecompileAllRPYC but terminates the Python subprocess
// cleanly if ctx is canceled (e.g. on SIGINT/SIGTERM).
func (r *Runner) DecompileAllRPYCContext(ctx context.Context, force bool) (*DecompileResult, error) {
	if err := r.SetupUnrpyc(); err != nil {
		return nil, fmt.Errorf("failed to setup unrpyc: %w", err)
	}

	unrpycPath := filepath.Join(r.TempDir, "unrpyc.py")
	env := r.getPythonEnv()
	gameDir := r.GameInfo.GameDir
	if resolved, err := filepath.EvalSymlinks(gameDir); err == nil {
		gameDir = resolved
	}

	res := &DecompileResult{}
	var pending []string
	lastDir := ""

	err := filepath.Walk(gameDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".rpyc" && ext != ".rpymc" {
			return nil
		}

		// Skip un.rpyc (special Ren'Py/unrpyc injector file)
		baseName := filepath.Base(path)
		nameWithoutExt := strings.TrimSuffix(baseName, filepath.Ext(baseName))
		if strings.EqualFold(nameWithoutExt, "un") {
			return nil
		}

		currentDir := filepath.Dir(path)
		if currentDir != lastDir {
			lastDir = currentDir
			relDir, _ := filepath.Rel(r.GameInfo.RootDir, currentDir)
			if relDir == "" {
				relDir = "."
			}
			fmt.Printf("  Working in: '%s'\n", relDir)
		}

		srcPath := expectedSourcePath(path)
		if !force {
			if _, err := os.Stat(srcPath); err == nil {
				fmt.Printf("    \"%s\" already exists - skipped\n", filepath.Base(srcPath))
				res.Skipped++
				res.Cleanable = append(res.Cleanable, path)
				return nil
			}
		}

		fmt.Printf("    + Queuing \"%s\" - %d bytes\n", baseName, info.Size())
		pending = append(pending, path)
		return nil
	})
	if err != nil {
		return res, err
	}

	// Process in chunks to avoid OS command-line length limits (e.g., 32KB on Windows)
	const chunkSize = 100
	for start := 0; start < len(pending); start += chunkSize {
		end := start + chunkSize
		if end > len(pending) {
			end = len(pending)
		}
		batch := pending[start:end]

		args := []string{"-O", unrpycPath}
		if force {
			args = append(args, "--clobber")
		}
		if !r.IsPython3 {
			args = append(args, "--init-offset")
		}
		for _, compiledPath := range batch {
			argPath := compiledPath
			if rel, relErr := filepath.Rel(gameDir, compiledPath); relErr == nil && rel != "" {
				argPath = rel
			}
			args = append(args, escapeGlobPath(argPath))
		}

		if err := ctx.Err(); err != nil {
			return res, err
		}
		cmd := exec.CommandContext(ctx, r.PythonExe, args...)
		configureProcessGroup(cmd)
		cmd.Dir = gameDir
		cmd.Env = env
		output, cmdErr := cmd.CombinedOutput()
		if ctx.Err() != nil {
			return res, ctx.Err()
		}

		batchFailures := 0
		outStr := string(output)
		lowerOut := strings.ToLower(outStr)
		failedSet := parseUnrpycFailures(outStr, batch, gameDir, force)
		// If unrpyc crashed or silently matched no files without attributing specific entries,
		// fail the whole batch so --force --clean never deletes .rpyc files against stale .rpy files.
		noFilesRan := len(batch) > 0 && (strings.Contains(lowerOut, "found no script files to decompile") ||
			strings.Contains(lowerOut, "no script files to decompile") ||
			strings.Contains(lowerOut, "0 files were successfully decompiled") ||
			strings.Contains(lowerOut, "0 file were successfully decompiled"))
		batchCrashed := (cmdErr != nil || noFilesRan) && len(failedSet) == 0
		for _, compiledPath := range batch {
			srcPath := expectedSourcePath(compiledPath)
			_, statErr := os.Stat(srcPath)
			failedInLog := batchCrashed || failedSet[compiledPath]
			if statErr == nil && !failedInLog {
				res.Success++
				res.Cleanable = append(res.Cleanable, compiledPath)
			} else {
				fmt.Fprintf(os.Stderr, "    - Failed \"%s\": %s missing or unrpyc reported an error\n", filepath.Base(compiledPath), filepath.Base(srcPath))
				res.Failed++
				batchFailures++
			}
		}

		if (cmdErr != nil || batchFailures > 0) && len(output) > 0 {
			fmt.Fprintf(os.Stderr, "    Output:\n%s\n", string(output))
		}
	}

	return res, nil
}

// parseUnrpycFailures scans unrpyc output (even when unrpyc exits 0) to detect
// per-file decompilation failures so -f -c never deletes .rpyc files on stale .rpy hits.
func parseUnrpycFailures(outStr string, batch []string, gameDir string, force bool) map[string]bool {
	failed := make(map[string]bool)
	if outStr == "" {
		return failed
	}
	isFailureLine := func(lower string) bool {
		if strings.Contains(lower, "error") ||
			strings.Contains(lower, "exception") ||
			strings.Contains(lower, "traceback") ||
			strings.Contains(lower, "failed") ||
			strings.Contains(lower, "not found") ||
			strings.Contains(lower, "did not have the correct header") ||
			strings.Contains(lower, "badrpycexception") {
			return true
		}
		return force && strings.Contains(lower, "skipping ")
	}
	if !isFailureLine(strings.ToLower(outStr)) {
		return failed
	}

	baseCount := make(map[string]int, len(batch))
	resolvedMap := make(map[string]string, len(batch))
	for _, p := range batch {
		baseCount[filepath.Base(p)]++
		if rp, err := filepath.EvalSymlinks(p); err == nil {
			resolvedMap[p] = rp
		}
	}

	matchPath := func(text, p string) bool {
		if containsPathToken(text, p) {
			return true
		}
		if rp := resolvedMap[p]; rp != "" && rp != p && containsPathToken(text, rp) {
			return true
		}
		if rel, err := filepath.Rel(gameDir, p); err == nil && rel != "" && containsPathToken(text, rel) {
			return true
		}
		base := filepath.Base(p)
		if baseCount[base] == 1 && containsPathToken(text, base) {
			return true
		}
		return false
	}

	lines := strings.Split(outStr, "\n")
	activeFile := ""
	inWarning := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		lowerTrimmed := strings.ToLower(trimmed)
		// Stop at the summary block so "> N files failed ... due to errors." cannot taint activeFile.
		if strings.Contains(lowerTrimmed, "results summary:") {
			break
		}
		if strings.HasPrefix(trimmed, "Decompiling ") {
			inWarning = false
			activeFile = ""
			for _, p := range batch {
				if matchPath(line, p) {
					activeFile = p
					break
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "Error while decompiling ") {
			inWarning = false
			activeFile = ""
			for _, p := range batch {
				if matchPath(line, p) {
					activeFile = p
					failed[p] = true
					break
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "Warning:") {
			inWarning = true
			continue
		}
		if inWarning {
			if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
				continue
			}
			inWarning = false
		}
		if !isFailureLine(lowerTrimmed) {
			continue
		}
		matchedAny := false
		for _, p := range batch {
			if matchPath(line, p) {
				failed[p] = true
				matchedAny = true
			}
		}
		if !matchedAny && activeFile != "" {
			failed[activeFile] = true
		}
	}
	return failed
}

// containsPathToken matches token in text only on path/delimiter boundaries so
// "extra_a.rpyc" never falsely matches "a.rpyc".
func containsPathToken(text, token string) bool {
	if token == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(text[start:], token)
		if idx < 0 {
			return false
		}
		abs := start + idx
		end := abs + len(token)
		leftOK := abs == 0 || isPathBoundary(text[abs-1], true)
		rightOK := end == len(text) || isPathBoundary(text[end], false)
		if leftOK && rightOK {
			return true
		}
		start = abs + 1
	}
}

func isPathBoundary(b byte, left bool) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '\'', '"', '(', ')', '[', ']', ',', ';', ':':
		return true
	case '/', '\\':
		return left
	case '.':
		return !left
	}
	return false
}
