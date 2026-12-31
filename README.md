# UnRen-Go

Cross-platform Go port of [UnRen 1.0.11d](https://f95zone.to/threads/unren-bat-v1-0-11d-rpa-extractor-rpyc-decompiler-console-developer-menu-enabler.3083/).

## Features

- **RPA archives**: Extract and list `.rpa` archives (RPA-2.0, RPA-3.0, RPA-3.2, legacy/sealed ChaCha20 RPA-4.0 + `.rpyc` slot unsealing, ALT-1.0) in pure Go. Preserves Ren'Py's descending archive priority and existing files unless `--force` is passed.
- **RPYC/RPYMC decompilation**: Decompile `.rpyc`/`.rpymc` files via embedded `unrpyc` (Python 2 and 3). Detects Ren'Py version from `renpy/vc_version.py`, then `game/script_version.txt`, then `lib/`.
- **Developer console**: Enable developer console (`SHIFT+O`) and dev menu (`SHIFT+D`).
- **Quick Save/Load**: Overlay key bindings (`K_F5`/`K_F9` by default).
- **Skip unseen text**: Force-enable skipping unseen dialogue.
- **Rollback**: Enable rollback (scroll wheel, Page Up) and bypass rollback blocks.
- **Game-local saves**: Redirect desktop saves to `game/saves` via `--save-local`.

## Build

```bash
go build -o unren-go .
```

Pre-built binaries are on the [releases page](https://github.com/Cat-Ling/unren/releases).

## Usage

Interactive mode:

```bash
./unren-go
```

CLI mode:

```bash
# Extract RPA archives and decompile .rpyc/.rpymc files
./unren-go -e -d /path/to/game

# List RPA archive contents
./unren-go -l /path/to/game

# Extract, decompile, overwrite existing files, remove processed files, apply standard patches
./unren-go -a -c -f /path/to/game

# Apply specific patches
./unren-go --console --skip --save-local /path/to/game
```

In non-interactive environments (`CI`, `GITHUB_ACTIONS`, or `/dev/null` stdin), action flags are required or the process exits with status `1`.

### Options

| Flag | Short | Description |
|------|-------|-------------|
| `--extract` | `-e` | Extract RPA archives |
| `--list` | `-l` | List RPA archive contents |
| `--decompile` | `-d` | Decompile `.rpyc`/`.rpymc` files |
| `--clean` | `-c` | Remove `.rpa`/`.rpyc`/`.rpymc` files after successful extraction/decompilation |
| `--force` | `-f` | Overwrite existing files during extraction/decompilation |
| `--all` | `-a` | Extract, decompile, and apply standard patches (excludes `--save-local`) |
| `--rpa-key` | | 64-hex-char ChaCha20 key for sealed RPA-4.0 archives |
| `--slot-key` | | 64-hex-char ChaCha20 key for unsealing encrypted `.rpyc`/`.rpymc` slots |
| `--console` | | Enable developer console (`SHIFT+O`) and dev menu (`SHIFT+D`) |
| `--quicksave` | | Enable Quick Save/Load |
| `--quicksave-key` | | Ren'Py key constant for Quick Save (default: `K_F5`) |
| `--quickload-key` | | Ren'Py key constant for Quick Load (default: `K_F9`) |
| `--skip` | | Skip unseen text |
| `--rollback` | | Enable rollback (scroll wheel) |
| `--save-local` | | Redirect desktop saves to `game/saves` |
| `--help` | `-h` | Show help |
| `--version` | `-v` | Show version |

## License

[0BSD](LICENSE). Bundled/adapted third-party code (`unrpyc`, `rpycdec`, `codegen.py`) retains its own licenses; see [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).

## Credits

- [Sam](https://f95zone.to/members/sam.7899/) - original UnRen.bat
- [CensoredUsername](https://github.com/CensoredUsername/unrpyc), Yuri K. Schlesner, Jackmcbarn - `unrpyc`
- [cnfatal](https://github.com/cnfatal/rpycdec) - `rpycdec` (RPA-4.0 and ChaCha20 format)
- Armin Ronacher - `codegen.py`
