// UnRen-Go: Cross-platform Ren'Py game utility
// Ported from the original UnRen Windows batch script
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/unren/unren-go/detector"
	"github.com/unren/unren-go/patcher"
	"github.com/unren/unren-go/rpa"
	"github.com/unren/unren-go/runner"
	"github.com/unren/unren-go/utils"
)

var version = "1.0.0"

var stdinReader = bufio.NewReader(os.Stdin)

var runCtx = context.Background()

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runCtx = ctx
	code := run(os.Args[1:])
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "\n  Interrupted.")
		os.Exit(130)
	}
	os.Exit(code)
}

func run(rawArgs []string) int {
	var (
		showVersion  bool
		gameDir      string
		extract      bool
		listRPA      bool
		rpaKeyHex    string
		slotKeyHex   string
		decompile    bool
		console      bool
		quicksave    bool
		skip         bool
		rollback     bool
		saveLocal    bool
		all          bool
		clean        bool
		force        bool
		quickSaveKey string
		quickLoadKey string
	)

	prog := filepath.Base(os.Args[0])
	printUsage := func(w io.Writer) {
		fmt.Fprintf(w, "UnRen-Go v%s\n", version)
		fmt.Fprintf(w, "Usage: %s [options] [game_directory]\n\n", prog)

		fmt.Fprintln(w, "General:")
		fmt.Fprintln(w, "  -h, --help             Show help")
		fmt.Fprintln(w, "  -v, --version          Show version")

		fmt.Fprintln(w, "\nActions:")
		fmt.Fprintln(w, "  -e, --extract          Extract RPA archives")
		fmt.Fprintln(w, "  -l, --list             List RPA archive contents")
		fmt.Fprintln(w, "  -d, --decompile        Decompile .rpyc/.rpymc files")
		fmt.Fprintln(w, "  -a, --all              Extract, decompile, and apply standard patches (excludes --save-local)")

		fmt.Fprintln(w, "\nPatches:")
		fmt.Fprintln(w, "  --console              Enable developer console (SHIFT+O) and dev menu (SHIFT+D)")
		fmt.Fprintln(w, "  --quicksave            Enable Quick Save/Load")
		fmt.Fprintln(w, "  --quicksave-key KEY    Ren'Py key constant for Quick Save (default: K_F5)")
		fmt.Fprintln(w, "  --quickload-key KEY    Ren'Py key constant for Quick Load (default: K_F9)")
		fmt.Fprintln(w, "  --skip                 Skip unseen text")
		fmt.Fprintln(w, "  --rollback             Enable rollback (scroll wheel)")
		fmt.Fprintln(w, "  --save-local           Redirect desktop saves to game/saves")

		fmt.Fprintln(w, "\nOptions:")
		fmt.Fprintln(w, "  -c, --clean            Remove .rpa/.rpyc/.rpymc files after successful extraction/decompilation")
		fmt.Fprintln(w, "  -f, --force            Overwrite existing files during extraction/decompilation")
		fmt.Fprintln(w, "  --rpa-key HEX          64-hex-char ChaCha20 key for sealed RPA-4.0 archives")
		fmt.Fprintln(w, "  --slot-key HEX         64-hex-char ChaCha20 key for unsealing encrypted .rpyc/.rpymc slots")

		fmt.Fprintln(w, "\nExamples:")
		fmt.Fprintf(w, "  %s -e -d /path/to/game\n", prog)
		fmt.Fprintf(w, "  %s --all .\n", prog)
	}

	fs := flag.NewFlagSet(prog, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	// Suppress automatic FlagSet.Usage on Parse so explicit -h/--help goes to stdout and errors go to stderr.
	fs.Usage = func() {}

	fs.BoolVar(&showVersion, "version", false, "Show version")
	fs.BoolVar(&showVersion, "v", false, "Show version (short)")
	fs.BoolVar(&extract, "extract", false, "Extract RPA")
	fs.BoolVar(&extract, "e", false, "Extract RPA (short)")
	fs.BoolVar(&listRPA, "list", false, "List RPA contents")
	fs.BoolVar(&listRPA, "l", false, "List RPA contents (short)")
	fs.StringVar(&rpaKeyHex, "rpa-key", "", "Hex ChaCha20 key for sealed RPA-4.0 archives")
	fs.StringVar(&slotKeyHex, "slot-key", "", "Hex ChaCha20 key for sealed .rpyc/.rpymc slots")
	fs.BoolVar(&decompile, "decompile", false, "Decompile RPYC")
	fs.BoolVar(&decompile, "d", false, "Decompile RPYC (short)")
	fs.BoolVar(&all, "all", false, "Do everything")
	fs.BoolVar(&all, "a", false, "Do everything (short)")
	fs.BoolVar(&console, "console", false, "Enable console")
	fs.BoolVar(&quicksave, "quicksave", false, "Enable quicksave")
	fs.StringVar(&quickSaveKey, "quicksave-key", "K_F5", "Quick Save key")
	fs.StringVar(&quickLoadKey, "quickload-key", "K_F9", "Quick Load key")
	fs.BoolVar(&skip, "skip", false, "Enable skip")
	fs.BoolVar(&rollback, "rollback", false, "Enable rollback")
	fs.BoolVar(&saveLocal, "save-local", false, "Redirect desktop saves to game/saves")
	fs.BoolVar(&clean, "clean", false, "Remove source files on success")
	fs.BoolVar(&clean, "c", false, "Remove source files on success (short)")
	fs.BoolVar(&force, "force", false, "Overwrite existing files during extraction and decompilation")
	fs.BoolVar(&force, "f", false, "Overwrite existing files during extraction and decompilation (short)")

	// Reorder args so flags placed after the game path (e.g. `unren-go /path --console`) are still parsed.
	reordered, err := reorderArgs(rawArgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		printUsage(os.Stderr)
		return 2
	}
	if err := fs.Parse(reordered); err != nil {
		if err == flag.ErrHelp {
			printUsage(os.Stdout)
			return 0
		}
		printUsage(os.Stderr)
		return 2
	}

	if showVersion {
		fmt.Printf("UnRen-Go v%s\n", version)
		return 0
	}

	if fs.NArg() > 1 {
		fmt.Fprintf(os.Stderr, "unexpected extra arguments: %s\n", strings.Join(fs.Args()[1:], " "))
		printUsage(os.Stderr)
		return 2
	}
	if fs.NArg() == 1 {
		gameDir = strings.Trim(fs.Arg(0), "\"'")
	} else {
		gameDir = "."
	}

	patchCfg := &patcher.Config{
		QuickSaveKey: quickSaveKey,
		QuickLoadKey: quickLoadKey,
	}

	rpaKey, keyErr := rpa.ParseHexKey(rpaKeyHex)
	if keyErr != nil {
		fmt.Fprintf(os.Stderr, "invalid --rpa-key: %v\n", keyErr)
		return 2
	}
	slotKey, slotKeyErr := rpa.ParseHexKey(slotKeyHex)
	if slotKeyErr != nil {
		fmt.Fprintf(os.Stderr, "invalid --slot-key: %v\n", slotKeyErr)
		return 2
	}
	automationMode := extract || listRPA || decompile || console || quicksave || skip || rollback || saveLocal || all

	var game *detector.GameInfo
	for {
		var err error
		game, err = detector.DetectGame(gameDir)
		if err == nil {
			break
		}

		if automationMode || isHeadless() {
			fmt.Fprintln(os.Stderr)
			if _, isNotFound := err.(*detector.GameNotFoundError); isNotFound {
				fmt.Fprintf(os.Stderr, "   ! Error: No Ren'Py game found.\n")
			} else {
				fmt.Fprintf(os.Stderr, "   ! Error: %v\n", err)
			}
			fmt.Fprintf(os.Stderr, "     Path: %s\n", gameDir)
			if !automationMode {
				fmt.Fprintln(os.Stderr, "     Non-interactive mode requires action flags (e.g. --all /path/to/game).")
			}
			fmt.Fprintln(os.Stderr)
			return 1
		}

		utils.ClearTerminal()
		fmt.Println()
		fmt.Printf("   ! Error: No Ren'Py game found in: %s\n", gameDir)
		fmt.Println()

		fmt.Println("  Options:")
		fmt.Println("    1) Browse for game directory")
		fmt.Println("    2) Show help")
		fmt.Println("    3) Exit")
		fmt.Println()

		option, ok := readInput("Select 1-3 (or paste game directory path): ")
		if !ok {
			return 1
		}
		fmt.Println()

		switch option {
		case "1":
			newDir := browseDirectory(gameDir)
			if newDir != "" {
				gameDir = newDir
				continue
			}
			return 0
		case "2":
			printUsage(os.Stdout)
			waitForKey()
			return 0
		case "3":
			return 0
		}

		cleanedPath := strings.Trim(option, "\"'")
		if cleanedPath != "" && utils.DirExists(cleanedPath) {
			gameDir = cleanedPath
			continue
		}

		fmt.Printf("   ! Invalid option: %s\n", option)
		fmt.Println("     Please enter 1, 2, 3, or a valid path.")
		continue
	}

	printGameInfo(game)

	if automationMode {
		if all {
			extract, decompile, console, quicksave, skip, rollback = true, true, true, true, true, true
		}

		ok := true
		if listRPA {
			if !handleListRPA(game) {
				ok = false
			}
			fmt.Println()
		}
		if extract {
			if !handleExtractRPAWithKeys(game, clean, force, rpaKey, slotKey) {
				ok = false
			}
			fmt.Println()
		}
		if decompile {
			if !handleDecompileRPYC(game, clean, force) {
				ok = false
			}
			fmt.Println()
		}
		if console {
			if !handleEnableConsole(game, patchCfg) {
				ok = false
			}
		}
		if quicksave {
			if !handleEnableQuickSave(game, patchCfg) {
				ok = false
			}
		}
		if skip {
			if !handleEnableSkip(game, patchCfg) {
				ok = false
			}
		}
		if rollback {
			if !handleEnableRollback(game, patchCfg) {
				ok = false
			}
		}
		if saveLocal {
			if !handleEnableSaveLocation(game, patchCfg) {
				ok = false
			}
		}
		if !ok {
			return 1
		}
		return 0
	}

	if isHeadless() {
		fmt.Fprintln(os.Stderr, "   ! Error: Non-interactive mode requires action flags (e.g. -e, -d, --all, --console).")
		return 1
	}

	// Interactive Mode
	for {
		utils.ClearTerminal()
		printBanner()
		printGameInfo(game)
		printMenu()
		option, ok := readInput("Select 1-9 (other key to exit): ")
		if !ok {
			return 0
		}
		fmt.Println()
		printSeparator()
		fmt.Println()

		switch option {
		case "1":
			handleExtractRPAWithKeys(game, false, force, rpaKey, slotKey)
		case "2":
			handleDecompileRPYC(game, false, force)
		case "3":
			handleEnableConsole(game, patchCfg)
		case "4":
			handleEnableQuickSave(game, patchCfg)
		case "5":
			handleEnableSkip(game, patchCfg)
		case "6":
			handleEnableRollback(game, patchCfg)
		case "7":
			handleOptionsGroup1(game, patchCfg)
		case "8":
			handleAllOptionsWithKeys(game, false, force, patchCfg, rpaKey, slotKey)
		case "9":
			handleEnableSaveLocation(game, patchCfg)
		default:
			return 0
		}

		fmt.Println()
		printSeparator()
		fmt.Println()
		fmt.Println("  Done.")
		fmt.Println()

		again, ok := readInput("1 for menu, any other key to exit: ")
		if !ok || again != "1" {
			return 0
		}
		fmt.Println()
	}
}

// reorderArgs moves flag tokens before positional arguments so Go's flag package
// accepts both `unren-go -e /path` and `unren-go /path -e`.
func reorderArgs(args []string) ([]string, error) {
	valueFlags := map[string]bool{
		"--quicksave-key": true,
		"-quicksave-key":  true,
		"--quickload-key": true,
		"-quickload-key":  true,
		"--rpa-key":       true,
		"-rpa-key":        true,
		"--slot-key":      true,
		"-slot-key":       true,
	}

	var flags, positional []string
	sawDoubleDash := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			sawDoubleDash = true
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			if valueFlags[arg] {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("flag needs an argument: %s", arg)
				}
				flags = append(flags, arg, args[i+1])
				i++
			} else {
				flags = append(flags, arg)
			}
		} else {
			positional = append(positional, arg)
		}
	}
	if sawDoubleDash {
		flags = append(flags, "--")
	}
	return append(flags, positional...), nil
}

func isHeadless() bool {
	if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		return true
	}
	// Treat /dev/null stdin (cron, systemd, background jobs) as headless.
	if runtime.GOOS != "windows" {
		if info, err := os.Stdin.Stat(); err == nil {
			if nullInfo, err := os.Stat(os.DevNull); err == nil && os.SameFile(info, nullInfo) {
				return true
			}
		}
	}
	return false
}

func printBanner() {
	fmt.Println()
	fmt.Println("     __  __      ____                 ______")
	fmt.Println("    / / / /___  / __ \\___  ____      / ____/___")
	fmt.Println("   / / / / __ \\/ /_/ / _ \\/ __ \\____/ / __/ __ \\")
	fmt.Println("  / /_/ / / / / _, _/  __/ / / /___/ /_/ / /_/ /")
	fmt.Println("  \\____/_/ /_/_/ |_|\\___/_/ /_/    \\____/\\____/  v" + version)
	fmt.Println("   Ported from Sam's script @ f95zone.to/members/sam.7899/")
	fmt.Println()
	printSeparator()
	fmt.Println()
}

func printSeparator() {
	fmt.Println("  ----------------------------------------------------")
}

func printGameInfo(game *detector.GameInfo) {
	fmt.Printf("  Game:         %s\n", game.Name)
	if game.RenPyVersion > 0 {
		fmt.Printf("  Ren'Py:       %d.x (", game.RenPyVersion)
		if game.RenPyVersion >= 8 {
			fmt.Print("Python 3")
		} else {
			fmt.Print("Python 2")
		}
		fmt.Println(")")
	}
	fmt.Printf("  RPA Archives: %d\n", len(game.RPAFiles))
	fmt.Printf("  RPYC/RPYMC:   %d\n", len(game.RPYCFiles))
	fmt.Println()
	printSeparator()
	fmt.Println()
}

func printMenu() {
	fmt.Println("  Options:")
	fmt.Println("    1) Extract RPA archives")
	fmt.Println("    2) Decompile .rpyc/.rpymc files")
	fmt.Println()
	fmt.Println("    3) Enable developer console and dev menu")
	fmt.Println("    4) Enable Quick Save/Load")
	fmt.Println("    5) Skip unseen text")
	fmt.Println("    6) Enable rollback (scroll wheel)")
	fmt.Println()
	fmt.Println("    7) Standard patches (options 3-6)")
	fmt.Println("    8) Extract, decompile, and standard patches (options 1-6)")
	fmt.Println("    9) Redirect desktop saves to game/saves")
	fmt.Println()
}

func handleListRPA(game *detector.GameInfo) bool {
	if !game.HasRPAFiles() {
		fmt.Println("  No .rpa archives found.")
		return true
	}
	totalErrors := 0
	for _, rpaPath := range game.RPAFiles {
		if runCtx.Err() != nil {
			return false
		}
		relPath, _ := filepath.Rel(game.GameDir, rpaPath)
		listing, err := rpa.List(rpaPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "    ! Failed to list %s: %v\n", relPath, err)
			totalErrors++
			continue
		}
		fmt.Printf("  Archive: %s (%s, %d file(s))\n", relPath, listing.Version, len(listing.Entries))
		for _, e := range listing.Entries {
			sealedTag := ""
			if e.Sealed {
				sealedTag = " [sealed]"
			}
			fmt.Printf("    %10s  %s%s\n", utils.FormatBytes(e.Size), e.Name, sealedTag)
		}
	}
	return totalErrors == 0
}

func handleExtractRPAWithKeys(game *detector.GameInfo, clean bool, force bool, key, slotKey []byte) bool {
	if !game.HasRPAFiles() {
		fmt.Println("  No .rpa archives found.")
		return true
	}

	fmt.Println("  Extracting RPA archives...")
	fmt.Println()

	totalErrors := 0
	for _, rpaPath := range game.RPAFiles {
		if runCtx.Err() != nil {
			return false
		}
		relPath, _ := filepath.Rel(game.GameDir, rpaPath)
		sizeStr := "unknown size"
		if info, statErr := os.Stat(rpaPath); statErr == nil {
			sizeStr = utils.FormatBytes(info.Size())
		}
		fmt.Printf("    + Extracting \"%s\" (%s)\n", relPath, sizeStr)

		opts := rpa.ExtractOptions{
			Key:            key,
			SlotKey:        slotKey,
			ProtectedPaths: game.RPAFiles,
			SkipExisting:   !force,
		}
		if err := rpa.ExtractContext(runCtx, rpaPath, filepath.Dir(rpaPath), opts); err != nil {
			fmt.Fprintf(os.Stderr, "    ! Failed to extract %s: %v\n", relPath, err)
			totalErrors++
		}
	}

	fmt.Println()
	if totalErrors > 0 {
		fmt.Fprintf(os.Stderr, "  Extraction finished with %d error(s).\n", totalErrors)
	} else {
		fmt.Println("  Extraction complete.")

		if clean {
			fmt.Println()
			fmt.Println("  Removing .rpa archives...")
			cleaned := 0
			var remaining []string
			for _, rpaPath := range game.RPAFiles {
				if err := os.Remove(rpaPath); err == nil {
					cleaned++
				} else {
					fmt.Fprintf(os.Stderr, "    ! Failed to remove %s: %v\n", filepath.Base(rpaPath), err)
					remaining = append(remaining, rpaPath)
					totalErrors++
				}
			}
			game.RPAFiles = remaining
			fmt.Printf("    Removed %d .rpa archive(s).\n", cleaned)
		}
	}

	// Refresh compiled script list so chained `-e -d` / `--all` sees newly extracted files.
	if found, err := utils.FindFilesWithExtensions(game.GameDir, ".rpyc", ".rpymc"); err == nil {
		game.RPYCFiles = found
	} else {
		fmt.Fprintf(os.Stderr, "    ! Failed to refresh .rpyc/.rpymc list: %v\n", err)
		totalErrors++
	}

	return totalErrors == 0
}

func handleDecompileRPYC(game *detector.GameInfo, clean bool, force bool) bool {
	if !game.HasRPYCFiles() {
		fmt.Println("  No .rpyc/.rpymc files found.")
		return true
	}

	fmt.Println("  Setting up decompiler...")

	r, err := runner.NewRunner(game)
	if err != nil {
		fmt.Fprintf(os.Stderr, "    ! Failed to find Python interpreter: %v\n", err)
		fmt.Fprintln(os.Stderr, "    ! Decompilation requires the game's bundled Python or Python on PATH.")
		return false
	}
	defer r.Cleanup()

	pyVersion := "Python 2"
	if r.IsPython3 {
		pyVersion = "Python 3"
	}
	fmt.Printf("    Using %s\n", pyVersion)
	fmt.Println()

	fmt.Println("  Decompiling .rpyc/.rpymc files...")
	fmt.Println()

	res, err := r.DecompileAllRPYCContext(runCtx, force)
	if err != nil {
		fmt.Fprintf(os.Stderr, "    ! Decompilation error: %v\n", err)
		return false
	}

	fmt.Println()
	fmt.Print("  Summary: ")
	var parts []string
	if res.Success > 0 {
		parts = append(parts, fmt.Sprintf("%d decompiled", res.Success))
	}
	if res.Skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", res.Skipped))
	}
	if res.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", res.Failed))
	}
	if len(parts) == 0 {
		fmt.Println("No files processed")
	} else {
		fmt.Println(strings.Join(parts, ", "))
	}

	cleanErrors := 0
	if clean && res.Failed == 0 {
		fmt.Println()
		fmt.Println("  Removing .rpyc/.rpymc files...")
		cleaned := 0
		removed := make(map[string]bool, len(res.Cleanable))
		for _, rpycPath := range res.Cleanable {
			if err := os.Remove(rpycPath); err == nil {
				cleaned++
				removed[rpycPath] = true
			} else {
				fmt.Fprintf(os.Stderr, "    ! Failed to remove %s: %v\n", filepath.Base(rpycPath), err)
				cleanErrors++
			}
		}
		if len(removed) > 0 {
			remaining := make([]string, 0, len(game.RPYCFiles))
			for _, p := range game.RPYCFiles {
				if !removed[p] {
					remaining = append(remaining, p)
				}
			}
			game.RPYCFiles = remaining
		}
		fmt.Printf("    Removed %d .rpyc/.rpymc file(s).\n", cleaned)
	} else if clean && res.Failed > 0 {
		fmt.Fprintln(os.Stderr)
		fmt.Fprintf(os.Stderr, "  ! Skipping cleanup: %d file(s) failed to decompile.\n", res.Failed)
	}

	return res.Failed == 0 && cleanErrors == 0
}

func handleEnableConsole(game *detector.GameInfo, cfg *patcher.Config) bool {
	fmt.Println("  Writing unren-dev.rpy...")

	p := patcher.New(game.GameDir, cfg)
	if err := p.EnableConsole(); err != nil {
		fmt.Fprintf(os.Stderr, "    ! Failed: %v\n", err)
		return false
	}

	fmt.Println("    + Developer console: SHIFT+O")
	fmt.Println("    + Dev menu: SHIFT+D")
	return true
}

func handleEnableQuickSave(game *detector.GameInfo, cfg *patcher.Config) bool {
	fmt.Println("  Writing unren-quick.rpy...")

	p := patcher.New(game.GameDir, cfg)
	if err := p.EnableQuickSave(); err != nil {
		fmt.Fprintf(os.Stderr, "    ! Failed: %v\n", err)
		return false
	}

	fmt.Printf("    + Quick Save: %s\n", cfg.QuickSaveKey)
	fmt.Printf("    + Quick Load: %s\n", cfg.QuickLoadKey)
	return true
}

func handleEnableSkip(game *detector.GameInfo, cfg *patcher.Config) bool {
	fmt.Println("  Writing unren-skip.rpy...")

	p := patcher.New(game.GameDir, cfg)
	if err := p.EnableSkip(); err != nil {
		fmt.Fprintf(os.Stderr, "    ! Failed: %v\n", err)
		return false
	}

	fmt.Println("    + Skip unseen text: TAB (hold), CTRL (toggle)")
	return true
}

func handleEnableSaveLocation(game *detector.GameInfo, cfg *patcher.Config) bool {
	fmt.Println("  Writing unren-save-location.rpy...")

	p := patcher.New(game.GameDir, cfg)
	if err := p.EnableSaveLocation(); err != nil {
		fmt.Fprintf(os.Stderr, "    ! Failed: %v\n", err)
		return false
	}

	fmt.Println("    + Desktop saves: game/saves")
	return true
}

func handleEnableRollback(game *detector.GameInfo, cfg *patcher.Config) bool {
	fmt.Println("  Writing unren-rollback.rpy...")

	p := patcher.New(game.GameDir, cfg)
	if err := p.EnableRollback(); err != nil {
		fmt.Fprintf(os.Stderr, "    ! Failed: %v\n", err)
		return false
	}

	fmt.Println("    + Rollback: scroll wheel, Page Up")
	return true
}

func handleOptionsGroup1(game *detector.GameInfo, cfg *patcher.Config) bool {
	ok := handleEnableConsole(game, cfg)
	fmt.Println()
	ok = handleEnableQuickSave(game, cfg) && ok
	fmt.Println()
	ok = handleEnableSkip(game, cfg) && ok
	fmt.Println()
	ok = handleEnableRollback(game, cfg) && ok
	return ok
}

func handleAllOptionsWithKeys(game *detector.GameInfo, clean bool, force bool, cfg *patcher.Config, rpaKey, slotKey []byte) bool {
	ok := handleExtractRPAWithKeys(game, clean, force, rpaKey, slotKey)
	fmt.Println()
	ok = handleDecompileRPYC(game, clean, force) && ok
	fmt.Println()
	ok = handleOptionsGroup1(game, cfg) && ok
	return ok
}

func readInput(prompt string) (string, bool) {
	fmt.Print("  " + prompt)
	input, err := stdinReader.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", false
	}
	if err == io.EOF && strings.TrimSpace(input) == "" {
		return "", false
	}
	return strings.TrimSpace(input), true
}

func waitForKey() {
	fmt.Print("  Press Enter to exit...")
	_, _ = stdinReader.ReadString('\n')
}

func browseDirectory(startPath string) string {
	currentPath, err := filepath.Abs(startPath)
	if err != nil {
		currentPath, _ = os.Getwd()
	}

	for {
		fmt.Println("  ----------------------------------------------------")
		fmt.Printf("  Browsing: %s\n", currentPath)
		fmt.Println("  ----------------------------------------------------")

		dirs, err := listSubdirectories(currentPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  Error listing directory: %v\n", err)
			waitForKey()
			return ""
		}

		fmt.Println("  [..]  Go Up")
		fmt.Println("  [.]   SELECT CURRENT DIRECTORY")
		fmt.Println()

		for i, dir := range dirs {
			fmt.Printf("  [%d]   %s\n", i+1, dir)
		}

		fmt.Println()
		fmt.Println("  Enter number to navigate, 'u' to go Up, 's' to Select, or 'q' to Quit")
		input, ok := readInput("Selection: ")
		if !ok {
			return ""
		}

		switch strings.ToLower(input) {
		case "u", "..":
			currentPath = filepath.Dir(currentPath)
		case "s", ".":
			return currentPath
		case "q":
			return ""
		default:
			var selection int
			if _, err := fmt.Sscanf(input, "%d", &selection); err == nil {
				if selection > 0 && selection <= len(dirs) {
					currentPath = filepath.Join(currentPath, dirs[selection-1])
					continue
				}
			}
			fmt.Println("  Invalid selection.")
		}
	}
}

func listSubdirectories(path string) ([]string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}

	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}
	return dirs, nil
}
