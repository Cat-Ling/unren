# UnRen-Go

Cross-platform Ren'Py game utility ported from [UnRen 1.0.11d](https://f95zone.to/threads/unren-bat-v1-0-11d-rpa-extractor-rpyc-decompiler-console-developer-menu-enabler.3083/).

## Features

- **RPA Extraction & Listing**: Native Go `.rpa` extractor and `--list` inspector (RPA-2.0, RPA-3.0, RPA-3.2, legacy/sealed ChaCha20 RPA-4.0 + `.rpyc` slot unsealing, and ALT-1.0; no Python required). Preserves Ren'Py's descending archive priority and existing loose files unless `--force` is passed.
- **RPYC/RPYMC Decompilation**: Batch-decompile `.rpyc` and `.rpymc` files via embedded `unrpyc` (Python 2 and Python 3), detecting Ren'Py versions from `renpy/vc_version.py` before falling back to `lib/`.
- **Enable Console**: Developer console (`SHIFT+O`) and dev menu (`SHIFT+D`).
- **Quick Save/Load**: Configurable hotkeys (`F5`/`F9` by default).
- **Skip Unseen**: Force-enable skipping of unseen text.
- **Rollback**: Enable rollback with scroll wheel.
- **Game-Local Saves**: Optional `--save-local` patch redirecting desktop saves to `game/saves`.

## Installation

### Build from source
```bash
go build -o unren-go .
```

### Pre-built binaries
Download a release binary for your platform from the [releases page](https://github.com/Cat-Ling/unren/releases).

## Usage

### Interactive Mode
Run without flags to launch the interactive menu:
```bash
./unren-go
```

If no game is detected in the current directory, the Recovery Menu lets you browse for or drag-and-drop a game folder. In headless environments (`CI`, `GITHUB_ACTIONS`, or `/dev/null` stdin), passing no flags exits with status `1`.

### CLI Mode
Run with flags to execute actions directly:
```bash
# Extract RPA and decompile RPYC/RPYMC
./unren-go -e -d /path/to/game

# List archive contents without extracting
./unren-go -l /path/to/game

# Extract, force-overwrite, clean up source archives/bytecode, and apply all standard patches
./unren-go -a -c -f /path/to/game

# Enable specific patches
./unren-go --console --skip --save-local /path/to/game
```

### Options

| Flag | Short | Description |
|------|-------|-------------|
| `--extract` | `-e` | Extract RPA packages |
| `--list` | `-l` | List contents of RPA packages without extracting |
| `--decompile` | `-d` | Decompile `.rpyc`/`.rpymc` files |
| `--clean` | `-c` | Remove `.rpa`/`.rpyc`/`.rpymc` files after successful processing |
| `--force` | `-f` | Overwrite existing files during extraction and decompilation |
| `--all` | `-a` | Run extract, decompile, and standard patches (console, quicksave, skip, rollback) |
| `--rpa-key` | | 64-hex-char ChaCha20 key for sealed RPA-4.0 archives |
| `--slot-key` | | 64-hex-char ChaCha20 key for unsealing encrypted `.rpyc`/`.rpymc` slots |
| `--console` | | Enable Developer Console and Dev Menu |
| `--quicksave` | | Enable Quick Save and Quick Load |
| `--quicksave-key` | | Ren'Py key constant for Quick Save (default: `K_F5`) |
| `--quickload-key` | | Ren'Py key constant for Quick Load (default: `K_F9`) |
| `--skip` | | Force-enable skipping unseen content |
| `--rollback` | | Force-enable rollback |
| `--save-local` | | Redirect desktop saves to `game/saves` |
| `--help` | `-h` | Show help message |
| `--version` | `-v` | Show version info |

## License

UnRen-Go is licensed under the [BSD Zero Clause License (0BSD)](LICENSE).

Third-party components bundled or adapted in this repository (`unrpyc` under the MIT License, `rpycdec` under the MIT License, and `codegen.py` under the BSD 3-Clause License) retain their respective licenses; see [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).

## Credits

- [Sam](https://f95zone.to/members/sam.7899/) - original UnRen.bat utility
- [CensoredUsername](https://github.com/CensoredUsername/unrpyc), Yuri K. Schlesner, and Jackmcbarn - `unrpyc`
- [cnfatal](https://github.com/cnfatal/rpycdec) - `rpycdec` (RPA-4.0 and ChaCha20 specification)
- Armin Ronacher - `codegen.py`
