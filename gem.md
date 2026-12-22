# Implementation Notes

Key workarounds and design decisions in `unren-go`:

## 1. macOS `.app` Bundle Detection (`detector/detector.go`)
Ren'Py macOS bundles store game data under `Contents/Resources/autorun/game` and libraries in either `autorun/lib` or `Contents/Resources/lib`. `DetectGame` checks for `Contents/Resources/autorun`, captures the `.app` directory name for display, and redirects `absDir` to `autorun` so the rest of the detection pipeline works identically across platforms.

## 2. Host-Compatible Python Resolution & Isolated Temp Staging (`runner/runner.go`)
`findPython` searches `lib/` using host-OS and architecture-specific Ren'Py directory names (`py3-linux-aarch64`, `py3-mac-universal`, `py3-windows-x86_64`, etc.), guards `Contents/MacOS/python` to `darwin`, and falls back to a compatible system Python on `PATH` when inspecting a cross-OS game bundle (such as a Windows or macOS build on Linux).

Embedded `unrpyc` scripts (`v2.0.4` for Python 3 / Ren'Py 8, `v1.3.2` for legacy Python 2 / Ren'Py 6–7: `unrpyc.py`, `deobfuscate.py`, `decompiler/`) are staged in an isolated `os.MkdirTemp("", "unren-*")` directory rather than the game root, so cleanup never touches pre-existing game directories (`__pycache__`, etc.). `PYTHONHOME` is only set when a bundled stdlib (`encodings/`) is verified under the interpreter's directory.

## 3. Pipeline State Refresh & Safe `--clean` (`main.go`, `runner/runner.go`)
When chaining `-e -d` or `--all`, `handleExtractRPA` re-scans `game/` for `.rpyc`/`.rpymc` files after extraction so decompilation sees newly unpacked scripts. `DecompileAllRPYC` returns the explicit `Cleanable` list of files verified to have a corresponding `.rpy`/`.rpym` output on disk, fails the entire batch if Python exits non-zero without per-file failure markers, and uses path-boundary + symlink-resolved matching so `--clean` never deletes skipped special files like `un.rpyc` or files from a crashed run.

## 4. Native Go RPA Extractor (`rpa/rpa.go`, `rpa/pickle.go`)
RPA-2.0, RPA-3.0, RPA-3.2, RPA-4.0 (legacy and sealed ChaCha20 + .rpyc slot unsealing), and ALT-1.0 extraction runs natively in pure Go with zero Python dependency. A bounded, data-only pickle decoder (protocols 0-5) parses the zlib-compressed index (capped at 256 MiB) while rejecting arbitrary `GLOBAL`/`REDUCE` callables. Every chunk offset, length, prefix, total extraction budget, path-traversal check, and symlink check is verified before writing any bytes to disk, using `io.SectionReader` + `io.CopyN` so corrupted archives can never loop infinitely or corrupt disk space.

## 5. Drag-and-Drop Quote Stripping & Flexible CLI Flag Order (`main.go`)
Positional paths and Recovery Menu inputs strip surrounding single/double quotes added by terminals during drag-and-drop. `reorderArgs` normalizes flag placement so `unren-go /path/to/game -e -d` and `unren-go -e -d /path/to/game` behave identically.
