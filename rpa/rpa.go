// Package rpa extracts and lists Ren'Py RPA-2.0, RPA-3.0, RPA-3.2, RPA-4.0, and ALT-1.0 archives in pure Go.
// All headers, offsets, lengths, paths, and sealed member digests are validated before writing to disk.
package rpa

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const (
	// MaxHeaderBytes bounds the RPA magic/header line read so binary garbage cannot OOM.
	MaxHeaderBytes = 1024
	// MaxIndexBytes bounds the decompressed zlib index size to block decompression bombs.
	MaxIndexBytes = 256 << 20 // 256 MiB
	// MaxFileCount bounds total files in a single archive.
	MaxFileCount = 500_000
	// MaxTotalChunks bounds total chunks across all entries to block memo-aliased chunk bombs.
	MaxTotalChunks = 1_000_000
	// MaxPrefixBytes bounds inline prefix data per chunk.
	MaxPrefixBytes = 64 << 20 // 64 MiB
	// MaxTotalPrefixBytes bounds total materialized inline prefix bytes across an archive.
	MaxTotalPrefixBytes = 256 << 20 // 256 MiB
	// minExtractBudget is the floor for total extracted bytes on small deduplicated archives.
	minExtractBudget = 64 << 20 // 64 MiB
	// maxArchiveAmplification caps total extracted bytes relative to archive size to block overlap bombs.
	maxArchiveAmplification = 10
	// alt1ExtraKey is XORed with the header key in ALT-1.0 archives.
	alt1ExtraKey = uint64(0xDABE8DF0)
)

// Chunk describes one contiguous byte range (plus optional inline prefix) of an archived file.
type Chunk struct {
	Offset int64
	Length int64
	Prefix []byte
}

// Entry is a validated file entry inside an RPA archive.
type Entry struct {
	Name   string
	Sealed bool
	SHA256 string
	Chunks []Chunk
}

// ExtractOptions configures optional archive extraction behavior.
type ExtractOptions struct {
	// Key is an optional 32-byte ChaCha20 key for decrypting sealed RPA-4.0 archives.
	Key []byte
	// SlotKey is an optional 32-byte ChaCha20 key for unsealing encrypted .rpyc/.rpymc slots into RENPY RPC2.
	SlotKey []byte
	// ProtectedPaths are additional filesystem paths (e.g. sibling .rpa archives) that extraction must not overwrite.
	ProtectedPaths []string
	// SkipExisting preserves existing regular files on disk instead of overwriting them
	// (matching Ren'Py's loose-file and descending archive loader precedence).
	SkipExisting bool
}

// ListEntry describes one archive member returned by List.
type ListEntry struct {
	Name   string
	Size   int64
	Sealed bool
	SHA256 string
}

// ArchiveList holds validated metadata for an archive without extracting any files.
type ArchiveList struct {
	Version string
	Size    int64
	Entries []ListEntry
}

// Archive represents a parsed and pre-validated RPA archive.
type Archive struct {
	Version string
	Size    int64
	Entries []Entry
}

// Extract validates and extracts all files from rpaPath into outDir.
// If any header, index, offset, length, path, or sealed digest check fails, no files are written.
func Extract(rpaPath, outDir string) error {
	return ExtractContext(context.Background(), rpaPath, outDir, ExtractOptions{})
}

// ExtractWithOptions validates and extracts all files from rpaPath into outDir.
// If any header, index, offset, length, path, or sealed digest check fails, no files are written.
func ExtractWithOptions(rpaPath, outDir string, opts ExtractOptions) error {
	return ExtractContext(context.Background(), rpaPath, outDir, opts)
}

// ExtractContext is like ExtractWithOptions but aborts promptly when ctx is canceled.
func ExtractContext(ctx context.Context, rpaPath, outDir string, opts ExtractOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	absRpaPath, err := filepath.Abs(rpaPath)
	if err != nil {
		return fmt.Errorf("resolve archive path: %w", err)
	}
	f, archiveSize, archiveInfo, err := openRegularArchive(absRpaPath)
	if err != nil {
		return err
	}
	defer f.Close()

	archive, err := parseArchive(f, archiveSize)
	if err != nil {
		return err
	}
	return extractParsedArchive(ctx, f, absRpaPath, archiveInfo, archive, outDir, opts)
}

// List validates and returns the file listing of rpaPath without writing any files.
func List(rpaPath string) (*ArchiveList, error) {
	f, archiveSize, _, err := openRegularArchive(rpaPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	archive, err := parseArchive(f, archiveSize)
	if err != nil {
		return nil, err
	}

	entries := make([]ListEntry, len(archive.Entries))
	for i, e := range archive.Entries {
		if _, err := validateMemberPath(e.Name); err != nil {
			return nil, err
		}
		var size int64
		for _, ch := range e.Chunks {
			if err := validateChunkBounds(e.Name, ch, archiveSize); err != nil {
				return nil, err
			}
			if ch.Length > math.MaxInt64-size {
				return nil, fmt.Errorf("entry %q has overflowing size", e.Name)
			}
			size += ch.Length
		}
		if e.Sealed {
			if size < rpa4MemberHdrBytes {
				return nil, fmt.Errorf("sealed entry %q is too short (%d bytes)", e.Name, size)
			}
			size -= rpa4MemberHdrBytes
		}
		entries[i] = ListEntry{
			Name:   e.Name,
			Size:   size,
			Sealed: e.Sealed,
			SHA256: e.SHA256,
		}
	}
	return &ArchiveList{
		Version: archive.Version,
		Size:    archive.Size,
		Entries: entries,
	}, nil
}

func openRegularArchive(rpaPath string) (*os.File, int64, os.FileInfo, error) {
	// Stat before Open so FIFOs/named pipes cannot block indefinitely on open.
	lstatInfo, err := os.Lstat(rpaPath)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("stat archive: %w", err)
	}
	if lstatInfo.IsDir() {
		return nil, 0, nil, fmt.Errorf("archive path is a directory: %s", rpaPath)
	}
	if !lstatInfo.Mode().IsRegular() && lstatInfo.Mode()&os.ModeSymlink == 0 {
		return nil, 0, nil, fmt.Errorf("archive path is not a regular file (%s): %s", lstatInfo.Mode().Type(), rpaPath)
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		resolved, statErr := os.Stat(rpaPath)
		if statErr != nil {
			return nil, 0, nil, fmt.Errorf("stat archive target: %w", statErr)
		}
		if !resolved.Mode().IsRegular() {
			return nil, 0, nil, fmt.Errorf("archive symlink target is not a regular file (%s): %s", resolved.Mode().Type(), rpaPath)
		}
	}

	f, err := os.Open(rpaPath)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("open archive: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, nil, fmt.Errorf("stat archive: %w", err)
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, 0, nil, fmt.Errorf("archive path is a directory: %s", rpaPath)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, nil, fmt.Errorf("archive path is not a regular file (%s): %s", info.Mode().Type(), rpaPath)
	}
	return f, info.Size(), info, nil
}

func validateChunkBounds(entryName string, ch Chunk, archiveSize int64) error {
	if ch.Length < 0 || ch.Offset < 0 {
		return fmt.Errorf("entry %q has negative offset/length (%d, %d)", entryName, ch.Offset, ch.Length)
	}
	if int64(len(ch.Prefix)) > ch.Length {
		return fmt.Errorf("entry %q prefix (%d) exceeds chunk length (%d)", entryName, len(ch.Prefix), ch.Length)
	}
	readLen := ch.Length - int64(len(ch.Prefix))
	if readLen > 0 && (ch.Offset > archiveSize || readLen > archiveSize-ch.Offset) {
		return fmt.Errorf("entry %q chunk offset=%d len=%d exceeds archive size (%d)", entryName, ch.Offset, readLen, archiveSize)
	}
	return nil
}

type protectedTarget struct {
	absPath string
	canon   string
	info    os.FileInfo
}

func buildProtectedTargets(absRpaPath string, archiveInfo os.FileInfo, extra []string) []protectedTarget {
	targets := make([]protectedTarget, 0, 1+len(extra))
	cleanRpa := filepath.Clean(absRpaPath)
	targets = append(targets, protectedTarget{
		absPath: cleanRpa,
		canon:   canonicalPathKey(cleanRpa),
		info:    archiveInfo,
	})
	for _, p := range extra {
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		info, _ := os.Stat(abs)
		targets = append(targets, protectedTarget{
			absPath: abs,
			canon:   canonicalPathKey(abs),
			info:    info,
		})
	}
	return targets
}

func matchesProtectedTarget(dest, destCanon string, destInfo os.FileInfo, targets []protectedTarget) (string, bool) {
	cleanDest := filepath.Clean(dest)
	for _, t := range targets {
		if cleanDest == t.absPath || destCanon == t.canon {
			return t.absPath, true
		}
		if destInfo != nil && t.info != nil && os.SameFile(destInfo, t.info) {
			return t.absPath, true
		}
	}
	return "", false
}

func extractParsedArchive(ctx context.Context, f *os.File, absRpaPath string, archiveInfo os.FileInfo, archive *Archive, outDir string, opts ExtractOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(opts.SlotKey) != 0 && len(opts.SlotKey) != chacha20KeySize {
		return fmt.Errorf("slot key must be %d bytes (%d hex chars)", chacha20KeySize, chacha20KeySize*2)
	}

	archiveSize := archive.Size
	absOutDir, err := filepath.Abs(outDir)
	if err != nil {
		return fmt.Errorf("resolve output directory: %w", err)
	}
	protected := buildProtectedTargets(absRpaPath, archiveInfo, opts.ProtectedPaths)

	destPaths := make([]string, len(archive.Entries))
	fileSet := make(map[string]struct{}, len(archive.Entries))
	canonFileSet := make(map[string]struct{}, len(archive.Entries))
	dirSet := make(map[string]struct{})
	canonDirSet := make(map[string]struct{})
	var totalBytes int64
	maxBudget := maxExtractBudget(archiveSize)

	for i, entry := range archive.Entries {
		dest, err := safeJoin(absOutDir, entry.Name)
		if err != nil {
			return err
		}
		canonDest := canonicalPathKey(dest)
		if _, dup := fileSet[dest]; dup {
			return fmt.Errorf("duplicate normalized destination path in archive: %q", entry.Name)
		}
		if _, dup := canonFileSet[canonDest]; dup {
			return fmt.Errorf("case-insensitive duplicate destination path in archive: %q", entry.Name)
		}
		destPaths[i] = dest
		fileSet[dest] = struct{}{}
		canonFileSet[canonDest] = struct{}{}
		for p := filepath.Dir(dest); p != absOutDir && p != filepath.Dir(p); p = filepath.Dir(p) {
			dirSet[p] = struct{}{}
			canonDirSet[canonicalPathKey(p)] = struct{}{}
		}
		if err := ensureNoSymlinks(absOutDir, dest); err != nil {
			return err
		}
		destInfo, statErr := os.Lstat(dest)
		if statErr != nil && !os.IsNotExist(statErr) {
			return fmt.Errorf("stat destination %q: %w", entry.Name, statErr)
		}
		if statErr == nil && !destInfo.Mode().IsRegular() {
			return fmt.Errorf("destination %q is an existing non-regular file (%s)", entry.Name, destInfo.Mode().Type())
		}
		if hit, blocked := matchesProtectedTarget(dest, canonDest, destInfo, protected); blocked {
			return fmt.Errorf("refusing to overwrite protected archive %q via entry %q", filepath.Base(hit), entry.Name)
		}

		for _, ch := range entry.Chunks {
			if err := validateChunkBounds(entry.Name, ch, archiveSize); err != nil {
				return err
			}
			if ch.Length > maxBudget-totalBytes {
				return fmt.Errorf("archive total extracted size exceeds safety limit (%d bytes)", maxBudget)
			}
			totalBytes += ch.Length
		}
	}

	for _, dest := range destPaths {
		if _, collides := dirSet[dest]; collides {
			return fmt.Errorf("archive path collision: %q is both a file and a directory", dest)
		}
		if _, collides := canonDirSet[canonicalPathKey(dest)]; collides {
			return fmt.Errorf("archive case-insensitive path collision: %q collides with a directory", dest)
		}
	}

	hasSealed := false
	for _, entry := range archive.Entries {
		if entry.Sealed {
			hasSealed = true
			if len(opts.Key) != chacha20KeySize {
				return fmt.Errorf("sealed RPA-4.0 archive requires a 32-byte --rpa-key (64 hex chars)")
			}
		}
	}
	if hasSealed {
		if err := verifySealedMembersPreFlight(ctx, f, archive.Entries); err != nil {
			return err
		}
		if err := verifySealedKeySanity(f, archive.Entries, opts.Key); err != nil {
			return err
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(absOutDir, 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	for i, entry := range archive.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if opts.SkipExisting {
			if info, statErr := os.Lstat(destPaths[i]); statErr == nil {
				if info.Mode().IsRegular() {
					continue
				}
				return fmt.Errorf("extract %q: destination is an existing non-regular file (%s)", entry.Name, info.Mode().Type())
			} else if !os.IsNotExist(statErr) {
				return fmt.Errorf("extract %q: stat destination: %w", entry.Name, statErr)
			}
		}
		if err := extractEntry(ctx, f, absOutDir, destPaths[i], entry, opts.Key, opts.SlotKey); err != nil {
			return fmt.Errorf("extract %q: %w", entry.Name, err)
		}
	}

	return nil
}

func maxExtractBudget(archiveSize int64) int64 {
	var scaled int64
	if archiveSize > math.MaxInt64/maxArchiveAmplification {
		scaled = math.MaxInt64
	} else {
		scaled = archiveSize * maxArchiveAmplification
	}
	if scaled < minExtractBudget {
		return minExtractBudget
	}
	return scaled
}

func parseXORKeys(fields []string, version string) (uint64, error) {
	var key uint64
	for _, sub := range fields {
		v, err := strconv.ParseUint(stripHexPrefix(sub), 16, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid %s key %q: %w", version, sub, err)
		}
		key ^= v
	}
	return key, nil
}

func parseArchive(f *os.File, archiveSize int64) (*Archive, error) {
	if archiveSize < 16 {
		return nil, errors.New("file too small to be a valid RPA archive")
	}

	// Check binary sealed RPA-4.0 header before line-scanning (header carries raw uint64be offsets).
	if archiveSize >= rpa4HeaderSize {
		var peek [rpa4LegacyHdrSize]byte
		n, readErr := f.ReadAt(peek[:], 0)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("read RPA header: %w", readErr)
		}
		if n >= rpa4HeaderSize && isRPA4SealedHeader(peek[:n], archiveSize) {
			return parseSealedRPA4(f, peek[:rpa4HeaderSize], archiveSize)
		}
	}

	br := bufio.NewReader(io.LimitReader(f, MaxHeaderBytes))
	headerLine, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read RPA header: %w", err)
	}
	if !strings.HasSuffix(headerLine, "\n") {
		return nil, errors.New("invalid RPA header: missing newline within header limit")
	}
	headerLen := int64(len(headerLine))
	trimmed := strings.TrimRight(headerLine, "\r\n")
	fields := strings.Fields(trimmed)
	if len(fields) < 2 {
		return nil, errors.New("invalid RPA header: not a Ren'Py archive")
	}

	version := fields[0]
	var offsetField string
	var key uint64
	var useKey bool

	switch version {
	case "RPA-2.0":
		if len(fields) != 2 {
			return nil, fmt.Errorf("invalid RPA-2.0 header fields: %d", len(fields))
		}
		offsetField = fields[1]
	case "RPA-3.0", "RPA-4.0":
		if len(fields) < 3 {
			return nil, fmt.Errorf("invalid %s header fields: %d", version, len(fields))
		}
		offsetField = fields[1]
		useKey = true
		key, err = parseXORKeys(fields[2:], version)
		if err != nil {
			return nil, err
		}
	case "RPA-3.2":
		if len(fields) < 3 {
			return nil, fmt.Errorf("invalid RPA-3.2 header fields: %d", len(fields))
		}
		offsetField = fields[1]
		useKey = true
		// 3-field RPA-3.2 (unrpa format) stores key in fields[2]; 4+ field variants store keys in fields[3:].
		keyFields := fields[2:]
		if len(fields) >= 4 {
			keyFields = fields[3:]
		}
		key, err = parseXORKeys(keyFields, version)
		if err != nil {
			return nil, err
		}
	case "ALT-1.0":
		if len(fields) != 3 {
			return nil, fmt.Errorf("invalid ALT-1.0 header fields: %d", len(fields))
		}
		rawKey, parseErr := strconv.ParseUint(stripHexPrefix(fields[1]), 16, 64)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid ALT-1.0 key %q: %w", fields[1], parseErr)
		}
		key = rawKey ^ alt1ExtraKey
		useKey = true
		offsetField = fields[2]
	default:
		return nil, fmt.Errorf("unsupported RPA version %q", version)
	}

	offVal, err := strconv.ParseUint(stripHexPrefix(offsetField), 16, 64)
	if err != nil || offVal > uint64(math.MaxInt64) || int64(offVal) < headerLen || int64(offVal) >= archiveSize {
		return nil, fmt.Errorf("invalid RPA index offset %q for archive size %d", offsetField, archiveSize)
	}
	indexOffset := int64(offVal)

	idxSection := io.NewSectionReader(f, indexOffset, archiveSize-indexOffset)
	zr, err := zlib.NewReader(idxSection)
	if err != nil {
		return nil, fmt.Errorf("open zlib index: %w", err)
	}
	defer zr.Close()

	rawIndex, err := readBounded(zr, MaxIndexBytes)
	if err != nil {
		return nil, err
	}

	decoded, err := unpickleData(rawIndex)
	if err != nil {
		return nil, fmt.Errorf("decode RPA index pickle: %w", err)
	}

	indexMap, ok := decoded.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("RPA index root is %T, expected dict", decoded)
	}
	if len(indexMap) > MaxFileCount {
		return nil, fmt.Errorf("RPA contains %d entries, exceeding safety limit (%d)", len(indexMap), MaxFileCount)
	}

	names := make([]string, 0, len(indexMap))
	for name := range indexMap {
		names = append(names, name)
	}
	sort.Strings(names)

	entries := make([]Entry, 0, len(names))
	totalChunks := 0
	var totalPrefixBytes int64
	prefixCache := make(map[string][]byte)
	for _, name := range names {
		chunks, err := decodeChunks(indexMap[name], useKey, key, &totalChunks, &totalPrefixBytes, prefixCache)
		if err != nil {
			return nil, fmt.Errorf("invalid index entry %q: %w", name, err)
		}
		entries = append(entries, Entry{Name: name, Chunks: chunks})
	}

	return &Archive{
		Version: version,
		Size:    archiveSize,
		Entries: entries,
	}, nil
}

func stripHexPrefix(s string) string {
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		return s[2:]
	}
	return s
}

func asUint64(v any) (uint64, error) {
	switch n := v.(type) {
	case int64:
		if n < 0 {
			return 0, fmt.Errorf("negative encoded integer %d", n)
		}
		return uint64(n), nil
	case uint64:
		return n, nil
	default:
		return 0, fmt.Errorf("expected integer, got %T", v)
	}
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	const chunkSize = 64 * 1024
	var buf []byte
	scratch := make([]byte, chunkSize)
	for {
		n, err := r.Read(scratch)
		if n > 0 {
			if int64(len(buf))+int64(n) > limit {
				return nil, fmt.Errorf("RPA index exceeds safety limit of %d bytes", limit)
			}
			nextCap := cap(buf) * 2
			if nextCap < 4096 {
				nextCap = 4096
			}
			if int64(nextCap) > limit {
				nextCap = int(limit)
			}
			if len(buf)+n > cap(buf) {
				if nextCap < len(buf)+n {
					nextCap = len(buf) + n
				}
				grown := make([]byte, len(buf), nextCap)
				copy(grown, buf)
				buf = grown
			}
			buf = append(buf, scratch[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return nil, fmt.Errorf("decompress RPA index: %w", err)
		}
	}
}

func decodeChunks(raw any, useKey bool, key uint64, totalChunks *int, totalPrefixBytes *int64, prefixCache map[string][]byte) ([]Chunk, error) {
	var list []any
	switch v := raw.(type) {
	case *[]any:
		list = *v
	case []any:
		list = v
	default:
		return nil, fmt.Errorf("expected chunk list, got %T", raw)
	}
	if len(list) == 0 {
		return nil, errors.New("empty chunk list")
	}
	if *totalChunks+len(list) > MaxTotalChunks {
		return nil, fmt.Errorf("archive exceeds safety limit of %d total chunks", MaxTotalChunks)
	}
	*totalChunks += len(list)

	chunks := make([]Chunk, 0, len(list))
	for _, item := range list {
		var tuple []any
		switch t := item.(type) {
		case []any:
			tuple = t
		case *[]any:
			tuple = *t
		default:
			return nil, fmt.Errorf("expected chunk tuple, got %T", item)
		}
		if len(tuple) != 2 && len(tuple) != 3 {
			return nil, fmt.Errorf("expected 2- or 3-tuple for chunk, got %d elements", len(tuple))
		}

		rawOffset, err := asUint64(tuple[0])
		if err != nil {
			return nil, fmt.Errorf("chunk offset: %w", err)
		}
		rawLength, err := asUint64(tuple[1])
		if err != nil {
			return nil, fmt.Errorf("chunk length: %w", err)
		}

		uOffset := rawOffset
		uLength := rawLength
		if useKey {
			uOffset ^= key
			uLength ^= key
		}
		if uOffset > math.MaxInt64 || uLength > math.MaxInt64 {
			return nil, fmt.Errorf("decoded offset/length out of int64 range (%d, %d)", uOffset, uLength)
		}
		offset := int64(uOffset)
		length := int64(uLength)

		var prefix []byte
		if len(tuple) == 3 && tuple[2] != nil {
			switch p := tuple[2].(type) {
			case []byte:
				if int64(len(p)) > MaxPrefixBytes {
					return nil, fmt.Errorf("chunk prefix exceeds safety limit (%d bytes)", MaxPrefixBytes)
				}
				if *totalPrefixBytes > MaxTotalPrefixBytes-int64(len(p)) {
					return nil, fmt.Errorf("total archive prefix bytes exceed safety limit (%d bytes)", MaxTotalPrefixBytes)
				}
				*totalPrefixBytes += int64(len(p))
				prefix = p
			case string:
				if int64(len(p)) > MaxPrefixBytes {
					return nil, fmt.Errorf("chunk prefix exceeds safety limit (%d bytes)", MaxPrefixBytes)
				}
				if cached, ok := prefixCache[p]; ok {
					prefix = cached
				} else {
					if *totalPrefixBytes > MaxTotalPrefixBytes-int64(len(p)) {
						return nil, fmt.Errorf("total archive prefix bytes exceed safety limit (%d bytes)", MaxTotalPrefixBytes)
					}
					// Protocol 2 strings in Ren'Py represent raw latin1 bytes.
					b, err := encodeStringBytes(p, "latin1")
					if err != nil {
						prefix = []byte(p)
					} else {
						prefix = b
					}
					*totalPrefixBytes += int64(len(prefix))
					prefixCache[p] = prefix
				}
			default:
				return nil, fmt.Errorf("chunk prefix is %T, expected bytes or string", tuple[2])
			}
			if int64(len(prefix)) > MaxPrefixBytes {
				return nil, fmt.Errorf("chunk prefix exceeds safety limit (%d bytes)", MaxPrefixBytes)
			}
		}

		chunks = append(chunks, Chunk{
			Offset: offset,
			Length: length,
			Prefix: prefix,
		})
	}
	return chunks, nil
}

// validateMemberPath checks an archive member name for traversal, drive prefixes,
// control characters (including ANSI escapes), and OS-reserved segments.
func validateMemberPath(memberName string) (string, error) {
	if memberName == "" {
		return "", errors.New("empty filename in RPA archive")
	}
	for _, r := range memberName {
		if r == '\x00' {
			return "", fmt.Errorf("null byte in RPA filename %q", memberName)
		}
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("control character %q in RPA filename %q", r, memberName)
		}
	}

	normalized := strings.ReplaceAll(memberName, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("refusing absolute path in RPA archive: %q", memberName)
	}
	if strings.HasSuffix(normalized, "/") {
		return "", fmt.Errorf("refusing directory-like path ending with slash in RPA archive: %q", memberName)
	}
	if len(normalized) >= 2 && normalized[1] == ':' && ((normalized[0] >= 'a' && normalized[0] <= 'z') || (normalized[0] >= 'A' && normalized[0] <= 'Z')) {
		return "", fmt.Errorf("refusing drive-prefixed path in RPA archive: %q", memberName)
	}

	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("refusing path traversal in RPA archive: %q", memberName)
		}
		if runtime.GOOS == "windows" && seg != "" && seg != "." {
			if err := validateWindowsSegment(seg); err != nil {
				return "", fmt.Errorf("invalid Windows filename %q: %w", memberName, err)
			}
		}
	}

	cleaned := filepath.Clean(filepath.FromSlash(normalized))
	if cleaned == "." || cleaned == ".." || filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("invalid target path in RPA archive: %q", memberName)
	}
	return cleaned, nil
}

// safeJoin validates an archive member name and resolves it strictly inside absOutDir.
func safeJoin(absOutDir, memberName string) (string, error) {
	cleaned, err := validateMemberPath(memberName)
	if err != nil {
		return "", err
	}

	dest := filepath.Join(absOutDir, cleaned)
	rel, err := filepath.Rel(absOutDir, dest)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("refusing path outside output directory: %q", memberName)
	}

	return dest, nil
}

// ensureNoSymlinks checks every existing path component between absOutDir and destPath
// so a pre-existing symlink inside the game folder cannot redirect writes outside absOutDir.
func ensureNoSymlinks(absOutDir, destPath string) error {
	rel, err := filepath.Rel(absOutDir, destPath)
	if err != nil {
		return err
	}
	cur := absOutDir
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to follow symlink at %s", cur)
		}
	}
	return nil
}

func extractEntry(ctx context.Context, src *os.File, absOutDir, destPath string, entry Entry, key, slotKey []byte) error {
	if err := ensureNoSymlinks(absOutDir, destPath); err != nil {
		return err
	}

	parentDir := filepath.Dir(destPath)
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return fmt.Errorf("create directory %s: %w", parentDir, err)
	}

	existingInfo, statErr := os.Lstat(destPath)
	if statErr != nil && !os.IsNotExist(statErr) {
		return fmt.Errorf("stat destination %s: %w", destPath, statErr)
	}
	if statErr == nil && !existingInfo.Mode().IsRegular() {
		return fmt.Errorf("refusing to overwrite non-regular file (%s) at %s", existingInfo.Mode().Type(), destPath)
	}

	dst, err := os.CreateTemp(parentDir, ".unren-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := dst.Name()

	cleanupOnErr := func(writeErr error) error {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return writeErr
	}

	if entry.Sealed {
		if err := extractSealedMember(ctx, src, dst, entry, key, slotKey); err != nil {
			return cleanupOnErr(err)
		}
	} else if len(slotKey) > 0 && isRPYCName(entry.Name) {
		if err := extractUnsealedRPYCOrStream(ctx, src, dst, entry, slotKey); err != nil {
			return cleanupOnErr(err)
		}
	} else {
		if err := streamPlainChunks(ctx, src, dst, entry); err != nil {
			return cleanupOnErr(err)
		}
	}

	if err := dst.Chmod(0644); err != nil {
		return cleanupOnErr(err)
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	// On Windows, os.Rename fails if an existing target file is read-only.
	if runtime.GOOS == "windows" && statErr == nil && existingInfo.Mode()&0200 == 0 {
		_ = os.Chmod(destPath, existingInfo.Mode()|0200)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func streamPlainChunks(ctx context.Context, src *os.File, dst io.Writer, entry Entry) error {
	buf := make([]byte, 64*1024)
	for _, ch := range entry.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(ch.Prefix) > 0 {
			if _, err := dst.Write(ch.Prefix); err != nil {
				return err
			}
		}
		readLen := ch.Length - int64(len(ch.Prefix))
		if readLen > 0 {
			sr := io.NewSectionReader(src, ch.Offset, readLen)
			written, err := copyWithContext(ctx, dst, sr, buf)
			if err != nil {
				return err
			}
			if written != readLen {
				return fmt.Errorf("short read: wrote %d of %d bytes", written, readLen)
			}
		}
	}
	return nil
}

func extractUnsealedRPYCOrStream(ctx context.Context, src *os.File, dst io.Writer, entry Entry, slotKey []byte) error {
	var total int64
	for _, ch := range entry.Chunks {
		total += ch.Length
	}
	if total < int64(len(rpycFileMagic)) || total > MaxIndexBytes {
		return streamPlainChunks(ctx, src, dst, entry)
	}
	var raw bytes.Buffer
	raw.Grow(int(total))
	if err := streamPlainChunks(ctx, src, &raw, entry); err != nil {
		return err
	}
	data := raw.Bytes()
	if bytes.HasPrefix(data, rpycFileMagic) {
		unsealed, err := UnsealRPYC(data, slotKey)
		if err != nil {
			return err
		}
		data = unsealed
	}
	_, err := dst.Write(data)
	return err
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader, buf []byte) (int64, error) {
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			wn, werr := dst.Write(buf[:n])
			written += int64(wn)
			if werr != nil {
				return written, werr
			}
			if wn != n {
				return written, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return written, nil
			}
			return written, rerr
		}
	}
}

func isRPYCName(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".rpyc" || ext == ".rpymc"
}

// canonicalPathKey folds case and decomposes common Latin-1 precomposed characters
// so NFC/NFD equivalents (e.g. "café.txt" vs "cafe\u0301.txt") are detected as
// collisions before writing to macOS APFS/HFS+ filesystems.
func canonicalPathKey(p string) string {
	lower := strings.ToLower(p)
	var b strings.Builder
	b.Grow(len(lower))
	for _, r := range lower {
		if decomp, ok := latin1NFD[r]; ok {
			b.WriteString(decomp)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var latin1NFD = map[rune]string{
	'\u00e0': "a\u0300", '\u00e1': "a\u0301", '\u00e2': "a\u0302", '\u00e3': "a\u0303", '\u00e4': "a\u0308", '\u00e5': "a\u030a",
	'\u00e7': "c\u0327",
	'\u00e8': "e\u0300", '\u00e9': "e\u0301", '\u00ea': "e\u0302", '\u00eb': "e\u0308",
	'\u00ec': "i\u0300", '\u00ed': "i\u0301", '\u00ee': "i\u0302", '\u00ef': "i\u0308",
	'\u00f1': "n\u0303",
	'\u00f2': "o\u0300", '\u00f3': "o\u0301", '\u00f4': "o\u0302", '\u00f5': "o\u0303", '\u00f6': "o\u0308",
	'\u00f9': "u\u0300", '\u00fa': "u\u0301", '\u00fb': "u\u0302", '\u00fc': "u\u0308",
	'\u00fd': "y\u0301", '\u00ff': "y\u0308",
}

func validateWindowsSegment(seg string) error {
	if strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
		return errors.New("segment ends with space or dot")
	}
	for _, r := range seg {
		if r < 0x20 || strings.ContainsRune(`<>:"|?*`, r) {
			return fmt.Errorf("illegal character %q", r)
		}
	}
	base := strings.ToUpper(seg)
	if dot := strings.IndexByte(base, '.'); dot >= 0 {
		base = base[:dot]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return fmt.Errorf("reserved Windows device name %q", base)
	}
	return nil
}
