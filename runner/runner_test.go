package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/unren/unren-go/detector"
)

func TestTempDirIsolationAndCleanup(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "game")
	pycache := filepath.Join(root, "__pycache__")
	if err := os.MkdirAll(gameDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pycache, 0755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(pycache, "keep.pyc")
	if err := os.WriteFile(sentinel, []byte("keep"), 0644); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		GameInfo:  &detector.GameInfo{RootDir: root, GameDir: gameDir},
		IsPython3: true,
	}
	if err := r.SetupUnrpyc(); err != nil {
		t.Fatalf("SetupUnrpyc failed: %v", err)
	}
	if r.TempDir == root {
		t.Fatal("TempDir must not be GameInfo.RootDir")
	}
	tmpDir := r.TempDir
	r.Cleanup()

	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Fatalf("expected TempDir %s to be removed", tmpDir)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("Cleanup deleted pre-existing game __pycache__ file: %v", err)
	}
}

func TestGetPythonEnvDeduplicatesAndRespectsPythonLib(t *testing.T) {
	t.Setenv("PYTHONHOME", "/stale/home")
	t.Setenv("PYTHONPATH", "/stale/path")

	r := &Runner{
		PythonExe: "/usr/bin/python3",
		PythonLib: "",
		TempDir:   "/tmp/unren-test",
	}
	env := r.getPythonEnv()
	for _, kv := range env {
		if strings.HasPrefix(kv, "PYTHONHOME=") {
			t.Fatalf("PYTHONHOME should not be set when PythonLib is empty, got %s", kv)
		}
		if strings.HasPrefix(kv, "PYTHONPATH=") && strings.Contains(kv, "/stale/path") {
			t.Fatalf("stale PYTHONPATH leaked into env: %s", kv)
		}
	}
}

func TestParseUnrpycFailuresBoundaryAndMultiLineTraceback(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.rpyc")
	extraA := filepath.Join(dir, "extra_a.rpyc")
	for _, f := range []string{a, extraA} {
		if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	output := strings.Join([]string{
		"Decompiling " + extraA + " to " + filepath.Join(dir, "extra_a.rpy") + "...",
		"Traceback (most recent call last):",
		"  File 'unrpyc.py', line 10, in decompile_rpyc",
		"  File 'decompiler/__init__.py', line 20, in pprint",
		"  File 'decompiler/ast.py', line 30, in visit",
		"ValueError: synthetic failure",
		"Error while decompiling " + extraA + ":",
	}, "\n")

	failed := parseUnrpycFailures(output, []string{a, extraA}, dir, false)
	if failed[a] {
		t.Fatalf("a.rpyc must not be marked failed when only extra_a.rpyc failed")
	}
	if !failed[extraA] {
		t.Fatalf("extra_a.rpyc should be marked failed across >2-line traceback")
	}
}

func TestDecompileAllRPYCCrashDoesNotMarkCleanable(t *testing.T) {
	root := t.TempDir()
	gameDir := filepath.Join(root, "game")
	if err := os.MkdirAll(gameDir, 0755); err != nil {
		t.Fatal(err)
	}
	rpyc := filepath.Join(gameDir, "script.rpyc")
	rpy := filepath.Join(gameDir, "script.rpy")
	if err := os.WriteFile(rpyc, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rpy, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	crashPy := filepath.Join(root, "fake_python.sh")
	if err := os.WriteFile(crashPy, []byte("#!/bin/sh\necho 'SyntaxError: boom' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		GameInfo:  &detector.GameInfo{RootDir: root, GameDir: gameDir, RPYCFiles: []string{rpyc}},
		PythonExe: crashPy,
		IsPython3: true,
	}
	defer r.Cleanup()

	res, _ := r.DecompileAllRPYC(true)
	if len(res.Cleanable) != 0 {
		t.Fatalf("expected 0 cleanable files on python crash, got %d", len(res.Cleanable))
	}
	if res.Failed != 1 {
		t.Fatalf("expected 1 failed file on python crash, got %d", res.Failed)
	}
}

func TestFindPythonLibAndEnvLayouts(t *testing.T) {
	t.Setenv("PYTHONIOENCODING", "cp1252")
	t.Setenv("PYTHONUTF8", "0")

	root := filepath.Join(t.TempDir(), "MyGame [v1.0]")
	libDir := filepath.Join(root, "lib")
	py3Dir := filepath.Join(libDir, "py3-linux-x86_64")
	py3Std := filepath.Join(libDir, "python3.9")
	py2Dir := filepath.Join(libDir, "py2-linux-x86_64")
	py2Std := filepath.Join(libDir, "pythonlib2.7")
	for _, d := range []string{
		py3Dir,
		filepath.Join(py3Std, "encodings"),
		py2Dir,
		filepath.Join(py2Std, "encodings"),
	} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	r := &Runner{
		GameInfo:  &detector.GameInfo{RootDir: root, LibDir: libDir, HasLib: true, RenPyVersion: 8},
		PythonExe: filepath.Join(py3Dir, "python"),
		IsPython3: true,
	}

	gotPy3Lib := r.findPythonLib(py3Dir, true)
	if gotPy3Lib != py3Std {
		t.Fatalf("findPythonLib(py3) = %q, want %q", gotPy3Lib, py3Std)
	}
	r.PythonLib = gotPy3Lib
	env := r.getPythonEnv()
	envMap := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if envMap["PYTHONHOME"] != root {
		t.Fatalf("PYTHONHOME = %q, want game root %q", envMap["PYTHONHOME"], root)
	}
	if envMap["PYTHONIOENCODING"] != "utf-8:replace" {
		t.Fatalf("PYTHONIOENCODING = %q, want utf-8:replace", envMap["PYTHONIOENCODING"])
	}
	if envMap["PYTHONUTF8"] != "1" {
		t.Fatalf("PYTHONUTF8 = %q, want 1", envMap["PYTHONUTF8"])
	}

	gotPy2Lib := r.findPythonLib(py2Dir, false)
	if gotPy2Lib != py2Std {
		t.Fatalf("findPythonLib(py2) = %q, want %q", gotPy2Lib, py2Std)
	}

	// Ren'Py 7 Windows split stdlib: <exeDir>/Lib (site.pyo, os.pyo) + sibling lib/pythonlib2.7 (encodings/).
	py7Root := t.TempDir()
	py7ExeDir := filepath.Join(py7Root, "lib", "windows-i686")
	py7ExeLib := filepath.Join(py7ExeDir, "Lib")
	py7Std := filepath.Join(py7Root, "lib", "pythonlib2.7")
	for _, d := range []string{py7ExeLib, filepath.Join(py7Std, "encodings")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	r7 := &Runner{
		GameInfo:  &detector.GameInfo{RootDir: py7Root, LibDir: filepath.Join(py7Root, "lib"), HasLib: true, RenPyVersion: 7},
		PythonExe: filepath.Join(py7ExeDir, "python.exe"),
		PythonLib: py7Std,
		IsPython3: false,
	}
	env7 := make(map[string]string)
	for _, kv := range r7.getPythonEnv() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env7[k] = v
		}
	}
	if env7["PYTHONHOME"] != py7ExeDir {
		t.Fatalf("Ren'Py 7 PYTHONHOME = %q, want exe dir %q", env7["PYTHONHOME"], py7ExeDir)
	}
	if !strings.Contains(env7["PYTHONPATH"], py7ExeLib) || !strings.Contains(env7["PYTHONPATH"], py7Std) {
		t.Fatalf("Ren'Py 7 PYTHONPATH = %q, want both %q and %q", env7["PYTHONPATH"], py7ExeLib, py7Std)
	}

	// Zipped stdlib fallback.
	zipRoot := t.TempDir()
	zipLib := filepath.Join(zipRoot, "lib")
	zipPyDir := filepath.Join(zipLib, "py3-linux-x86_64")
	zipPath := filepath.Join(zipLib, "python39.zip")
	if err := os.MkdirAll(zipPyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zipPath, []byte("PK"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := r.findPythonLib(zipPyDir, true); got != zipPath {
		t.Fatalf("findPythonLib(zip) = %q, want %q", got, zipPath)
	}
}

func TestSearchForPythonPrefersMatchingMajorVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable names")
	}
	root := t.TempDir()
	libDir := filepath.Join(root, "lib")
	var py2Dir, py3Dir string
	if runtime.GOOS == "darwin" {
		py2Dir = filepath.Join(libDir, "py2-mac-x86_64")
		py3Dir = filepath.Join(libDir, "py3-mac-x86_64")
	} else {
		py2Dir = filepath.Join(libDir, "py2-linux-x86_64")
		py3Dir = filepath.Join(libDir, "py3-linux-x86_64")
	}
	for _, d := range []string{py2Dir, py3Dir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "python"), []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}

	r := &Runner{GameInfo: &detector.GameInfo{RootDir: root, LibDir: libDir, HasLib: true, RenPyVersion: 8}}
	gotExe, _, gotIsPy3 := r.searchForPython(libDir)
	if !gotIsPy3 || gotExe != filepath.Join(py3Dir, "python") {
		t.Fatalf("Ren'Py 8 searchForPython = (%q, %v), want py3", gotExe, gotIsPy3)
	}

	r.GameInfo.RenPyVersion = 6
	gotExe2, _, gotIsPy32 := r.searchForPython(libDir)
	if gotIsPy32 || gotExe2 != filepath.Join(py2Dir, "python") {
		t.Fatalf("Ren'Py 6 searchForPython = (%q, %v), want py2", gotExe2, gotIsPy32)
	}
}

func TestDecompileAllRPYCEscapesGlobCharsAndCatchesSilentFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell script stub")
	}
	root := filepath.Join(t.TempDir(), "MyGame [v1.0]")
	gameDir := filepath.Join(root, "game")
	if err := os.MkdirAll(gameDir, 0755); err != nil {
		t.Fatal(err)
	}
	rpyc := filepath.Join(gameDir, "ch[1].rpyc")
	rpy := filepath.Join(gameDir, "ch[1].rpy")
	if err := os.WriteFile(rpyc, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rpy, []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}

	// Capture args passed to unrpyc and simulate silent "Found no script files" exit 0.
	argsFile := filepath.Join(root, "args.txt")
	stubPy := filepath.Join(root, "stub_python.sh")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + strings.ReplaceAll(argsFile, "'", "'\"'\"'") + "'\necho 'Found no script files to decompile.'\nexit 0\n"
	if err := os.WriteFile(stubPy, []byte(stub), 0755); err != nil {
		t.Fatal(err)
	}

	r := &Runner{
		GameInfo:  &detector.GameInfo{RootDir: root, GameDir: gameDir, RPYCFiles: []string{rpyc}},
		PythonExe: stubPy,
		IsPython3: true,
	}
	defer r.Cleanup()

	res, err := r.DecompileAllRPYC(true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Failed != 1 || len(res.Cleanable) != 0 {
		t.Fatalf("expected silent no-files failure to fail batch (failed=%d cleanable=%d)", res.Failed, len(res.Cleanable))
	}

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("failed reading captured args: %v", err)
	}
	wantEscaped := escapeGlobPath("ch[1].rpyc")
	if wantEscaped != "ch[[]1].rpyc" {
		t.Fatalf("escapeGlobPath = %q, want ch[[]1].rpyc", wantEscaped)
	}
	if !strings.Contains(string(rawArgs), wantEscaped) {
		t.Fatalf("expected escaped relative arg %q in %q", wantEscaped, string(rawArgs))
	}

	// Verify real Python glob resolves the escaped relative path when python3 is installed.
	if py3, lookErr := exec.LookPath("python3"); lookErr == nil {
		cmd := exec.Command(py3, "-c", "import glob, sys; print('\\n'.join(glob.glob(sys.argv[1])))", wantEscaped)
		cmd.Dir = gameDir
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("python3 glob check failed: %v", err)
		}
		if strings.TrimSpace(string(out)) != "ch[1].rpyc" {
			t.Fatalf("python3 glob.glob(%q) = %q, want ch[1].rpyc", wantEscaped, strings.TrimSpace(string(out)))
		}
	}
}

func TestParseUnrpycFailuresAdditionalMarkers(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "bad.rpyc")
	if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		out   string
		force bool
		want  bool
	}{
		{"bad_header", "Decompiling " + f + "\nBadRpycException: bad header", false, true},
		{"not_found", "Input path not found: bad.rpyc", false, true},
		{"skip_with_force", "Skipping bad.rpyc. bad.rpy already exists.", true, true},
		{"skip_without_force", "Skipping bad.rpyc. bad.rpy already exists.", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			failed := parseUnrpycFailures(tc.out, []string{f}, dir, tc.force)
			if failed[f] != tc.want {
				t.Fatalf("got failed=%v, want %v for output %q", failed[f], tc.want, tc.out)
			}
		})
	}
}

func TestParseUnrpycFailuresIgnoresWarningsStatusFilenamesAndSummary(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "script.rpyc")
	errFile := filepath.Join(dir, "error.rpyc")
	failedScreen := filepath.Join(dir, "failed_screen.rpyc")
	bad := filepath.Join(dir, "bad.rpyc")
	good := filepath.Join(dir, "good.rpyc")
	for _, f := range []string{script, errFile, failedScreen, bad, good} {
		if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Ren'Py 7 compatibility warning containing "errors" must not mark script.rpyc failed.
	warnOut := strings.Join([]string{
		"Decompiling " + script + " to script.rpy ...",
		"Warning: analysis found signs that this .rpyc file was generated by ren'py",
		"    version 7 or below, while this unrpyc version targets ren'py",
		"    version 8. Decompilation will still be attempted, but errors or incorrect",
		"    decompilation might occur.",
		"Decompiling " + errFile + " to error.rpy ...",
		"Decompiling " + failedScreen + " to failed_screen.rpy ...",
	}, "\n")
	if got := parseUnrpycFailures(warnOut, []string{script, errFile, failedScreen}, dir, false); len(got) != 0 {
		t.Fatalf("expected no false failures from warning/status lines, got %v", got)
	}

	// 2. Summary banner must not taint the last succeeded file in the batch.
	summaryOut := strings.Join([]string{
		"Decompiling " + bad + " to bad.rpy ...",
		"Error while decompiling " + bad + ":",
		"Traceback (most recent call last):",
		"ValueError: boom",
		"Decompiling " + good + " to good.rpy ...",
		"-------------------------------------------------------",
		"Unrpyc v2.0.3 results summary:",
		"-------------------------------------------------------",
		"Processed 2 files.",
		"> 1 file were successfully decompiled.",
		"> 1 file failed to decompile due to errors.",
	}, "\n")
	got := parseUnrpycFailures(summaryOut, []string{bad, good}, dir, false)
	if !got[bad] {
		t.Fatalf("expected bad.rpyc to be marked failed, got %v", got)
	}
	if got[good] {
		t.Fatalf("expected good.rpyc NOT to be marked failed by summary block, got %v", got)
	}
}
