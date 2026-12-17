// Package rpa extracts and lists Ren'Py RPA-2.0, RPA-3.0, RPA-3.2, and RPA-4.0 archives in pure Go.
// All offsets, lengths, paths, and index bounds are validated before writing to disk.
package rpa

import (
	"bufio"
	"compress/zlib"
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
// If any header, index, offset, length, or path check fails, no files are written.
func Extract(rpaPath, outDir string) error {
	return ExtractWithOptions(rpaPath, outDir, ExtractOptions{})
}

// List validates and returns the file listing of rpaPath without writing any files.
func List(rpaPath string) (*ArchiveList, error) {
	f, archiveSize, err := openRegularArchive(rpaPath)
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
		var size int64
		for _, ch := range e.Chunks {
			if ch.Length < 0 || ch.Length > math.MaxInt64-size {
				return nil, fmt.Errorf("entry %q has invalid or overflowing size", e.Name)
			}
			size += ch.Length
		}
		if e.Sealed && size >= rpa4MemberHdrBytes {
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

// ExtractWithOptions validates and extracts all files from rpaPath into outDir.
// If any header, index, offset, length, or path check fails, no files are written.
func ExtractWithOptions(rpaPath, outDir string, opts ExtractOptions) error {
	f, archiveSize, err := openRegularArchive(rpaPath)
	if err != nil {
		return err
	}
	defer f.Close()

	archive, err := parseArchive(f, archiveSize)
	if err != nil {
		return err
	}
	return extractParsedArchive(f, archive, outDir, opts)
}

func openRegularArchive(rpaPath string) (*os.File, int64, error) {
	lstatInfo, err := os.Lstat(rpaPath)
	if err != nil {
		return nil, 0, fmt.Errorf("stat archive: %w", err)
	}
	if lstatInfo.IsDir() {
		return nil, 0, fmt.Errorf("archive path is a directory: %s", rpaPath)
	}
	if !lstatInfo.Mode().IsRegular() && lstatInfo.Mode()&os.ModeSymlink == 0 {
		return nil, 0, fmt.Errorf("archive path is not a regular file (%s): %s", lstatInfo.Mode().Type(), rpaPath)
	}
	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		resolved, statErr := os.Stat(rpaPath)
		if statErr != nil {
			return nil, 0, fmt.Errorf("stat archive target: %w", statErr)
		}
		if !resolved.Mode().IsRegular() {
			return nil, 0, fmt.Errorf("archive symlink target is not a regular file (%s): %s", resolved.Mode().Type(), rpaPath)
		}
	}

	f, err := os.Open(rpaPath)
	if err != nil {
		return nil, 0, fmt.Errorf("open archive: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("stat archive: %w", err)
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, 0, fmt.Errorf("archive path is a directory: %s", rpaPath)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, fmt.Errorf("archive path is not a regular file (%s): %s", info.Mode().Type(), rpaPath)
	}
	archiveSize := info.Size()

	return f, archiveSize, nil
}

func extractParsedArchive(f *os.File, archive *Archive, outDir string, opts ExtractOptions) error {
	archiveSize := archive.Size
	absOutDir, err := filepath.Abs(outDir)
	if err != nil {
		return fmt.Errorf("resolve output directory: %w", err)
	}

	// Pre-flight validation: verify every destination path, file/dir collisions,
	// existing non-regular targets, and total extraction budget before writing any bytes.
	destPaths := make([]string, len(archive.Entries))
	fileSet := make(map[string]struct{}, len(archive.Entries))
	lowerFileSet := make(map[string]struct{}, len(archive.Entries))
	dirSet := make(map[string]struct{})
	lowerDirSet := make(map[string]struct{})
	var totalBytes int64
	maxBudget := maxExtractBudget(archiveSize)

	for i, entry := range archive.Entries {
		dest, err := safeJoin(absOutDir, entry.Name)
		if err != nil {
			return err
		}
		lowerDest := strings.ToLower(dest)
		if _, dup := fileSet[dest]; dup {
			return fmt.Errorf("duplicate normalized destination path in archive: %q", entry.Name)
		}
		if _, dup := lowerFileSet[lowerDest]; dup {
			return fmt.Errorf("case-insensitive duplicate destination path in archive: %q", entry.Name)
		}
		destPaths[i] = dest
		fileSet[dest] = struct{}{}
		lowerFileSet[lowerDest] = struct{}{}
		for p := filepath.Dir(dest); p != absOutDir && p != filepath.Dir(p); p = filepath.Dir(p) {
			dirSet[p] = struct{}{}
			lowerDirSet[strings.ToLower(p)] = struct{}{}
		}
		if err := ensureNoSymlinks(absOutDir, dest); err != nil {
			return err
		}
		if st, err := os.Lstat(dest); err == nil && !st.Mode().IsRegular() {
			return fmt.Errorf("destination %q is an existing non-regular file (%s)", entry.Name, st.Mode().Type())
		}

		for _, ch := range entry.Chunks {
			if ch.Length < 0 || ch.Offset < 0 {
				return fmt.Errorf("entry %q has negative offset/length (%d, %d)", entry.Name, ch.Offset, ch.Length)
			}
			if int64(len(ch.Prefix)) > ch.Length {
				return fmt.Errorf("entry %q prefix (%d) exceeds chunk length (%d)", entry.Name, len(ch.Prefix), ch.Length)
			}
			readLen := ch.Length - int64(len(ch.Prefix))
			if readLen > 0 && (ch.Offset > archiveSize || readLen > archiveSize-ch.Offset) {
				return fmt.Errorf("entry %q chunk offset=%d len=%d exceeds archive size (%d)", entry.Name, ch.Offset, readLen, archiveSize)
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
		if _, collides := lowerDirSet[strings.ToLower(dest)]; collides {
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
		if err := verifySealedKeySanity(f, archive.Entries, opts.Key); err != nil {
			return err
		}
	}

	if err := os.MkdirAll(absOutDir, 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	for i, entry := range archive.Entries {
		if err := extractEntry(f, absOutDir, destPaths[i], entry, opts.Key); err != nil {
			return fmt.Errorf("extract %q: %w", entry.Name, err)
		}
	}

	return nil
}

func maxExtractBudget(archiveSize int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	var scaled int64
	if archiveSize > maxInt64/maxArchiveAmplification {
		scaled = maxInt64
	} else {
		scaled = archiveSize * maxArchiveAmplification
	}
	if scaled < minExtractBudget {
		return minExtractBudget
	}
	return scaled
}

func parseArchive(f *os.File, archiveSize int64) (*Archive, error) {
	if archiveSize < 16 {
		return nil, errors.New("file too small to be a valid RPA archive")
	}

	// Check binary sealed RPA-4.0 header before line-scanning (header is raw uint64be offsets).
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

	// Read bounded header line
	br := bufio.NewReader(io.LimitReader(f, MaxHeaderBytes))
	headerLine, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read RPA header: %w", err)
	}
	headerLine = strings.TrimRight(headerLine, "\r\n")
	fields := strings.Fields(headerLine)
	if len(fields) < 2 {
		return nil, errors.New("invalid RPA header: not a Ren'Py archive")
	}

	version := fields[0]
	var indexOffset int64
	var key uint64
	var useKey bool

	switch version {
	case "RPA-2.0":
		if len(fields) != 2 {
			return nil, fmt.Errorf("invalid RPA-2.0 header fields: %d", len(fields))
		}
	case "RPA-3.0":
		if len(fields) < 3 {
			return nil, fmt.Errorf("invalid RPA-3.0 header fields: %d", len(fields))
		}
		useKey = true
		for _, sub := range fields[2:] {
			v, err := strconv.ParseUint(stripHexPrefix(sub), 16, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid RPA-3.0 key %q: %w", sub, err)
			}
			key ^= v
		}
	case "RPA-4.0":
		if len(fields) < 3 {
			return nil, fmt.Errorf("invalid RPA-4.0 header fields: %d", len(fields))
		}
		useKey = true
		for _, sub := range fields[2:] {
			v, err := strconv.ParseUint(stripHexPrefix(sub), 16, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid RPA-4.0 key %q: %w", sub, err)
			}
			key ^= v
		}
	case "RPA-3.2":
		if len(fields) < 4 {
			return nil, fmt.Errorf("invalid RPA-3.2 header fields: %d", len(fields))
		}
		useKey = true
		for _, sub := range fields[3:] {
			v, err := strconv.ParseUint(stripHexPrefix(sub), 16, 64)
			if err != nil {
				return nil, fmt.Errorf("invalid RPA-3.2 key %q: %w", sub, err)
			}
			key ^= v
		}
	default:
		return nil, fmt.Errorf("unsupported RPA version %q", version)
	}

	offVal, err := strconv.ParseInt(stripHexPrefix(fields[1]), 16, 64)
	if err != nil || offVal <= 0 || offVal >= archiveSize {
		return nil, fmt.Errorf("invalid RPA index offset %q for archive size %d", fields[1], archiveSize)
	}
	indexOffset = offVal

	// Decompress zlib index with hard byte cap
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

	// Sort keys for deterministic extraction order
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
					// Protocol 2 strings in Ren'Py represent raw latin1 bytes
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

// safeJoin validates an archive member name and resolves it strictly inside absOutDir.
func safeJoin(absOutDir, memberName string) (string, error) {
	if memberName == "" {
		return "", errors.New("empty filename in RPA archive")
	}
	if strings.ContainsRune(memberName, '\x00') {
		return "", fmt.Errorf("null byte in RPA filename %q", memberName)
	}

	// Normalize Windows backslashes so traversal checks work identically on Linux/macOS/Windows
	normalized := strings.ReplaceAll(memberName, "\\", "/")
	if strings.HasPrefix(normalized, "/") {
		return "", fmt.Errorf("refusing absolute path in RPA archive: %q", memberName)
	}
	if strings.HasSuffix(normalized, "/") {
		return "", fmt.Errorf("refusing directory-like path ending with slash in RPA archive: %q", memberName)
	}
	// Reject Windows drive-letter prefixes like C:foo or C:/foo on all platforms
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

func extractEntry(src *os.File, absOutDir, destPath string, entry Entry, key []byte) error {
	if err := ensureNoSymlinks(absOutDir, destPath); err != nil {
		return err
	}

	parentDir := filepath.Dir(destPath)
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return fmt.Errorf("create directory %s: %w", parentDir, err)
	}

	// Re-check after MkdirAll and refuse to overwrite any non-regular file (symlink, dir, FIFO, device, socket)
	if info, err := os.Lstat(destPath); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite non-regular file (%s) at %s", info.Mode().Type(), destPath)
		}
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
		plain, err := readAndDecryptSealedMember(src, entry, key)
		if err != nil {
			return cleanupOnErr(err)
		}
		if _, err := dst.Write(plain); err != nil {
			return cleanupOnErr(err)
		}
	} else {
		for _, ch := range entry.Chunks {
			if len(ch.Prefix) > 0 {
				if _, err := dst.Write(ch.Prefix); err != nil {
					return cleanupOnErr(err)
				}
			}
			readLen := ch.Length - int64(len(ch.Prefix))
			if readLen > 0 {
				sr := io.NewSectionReader(src, ch.Offset, readLen)
				written, err := io.CopyN(dst, sr, readLen)
				if err != nil {
					return cleanupOnErr(err)
				}
				if written != readLen {
					return cleanupOnErr(fmt.Errorf("short read: wrote %d of %d bytes", written, readLen))
				}
			}
		}
	}

	if err := dst.Chmod(0644); err != nil {
		return cleanupOnErr(err)
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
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
