package rpa

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	rpa4HeaderPrefix   = "RPA-4.0 "
	rpa4HeaderSize     = 24
	rpa4SignatureSize  = 64
	rpa4LegacyHdrSize  = 34
	rpa4MemberHdrBytes = 12 + chacha20NonceSize // 12-byte magic + 12-byte ChaCha20 nonce
	// sealedStreamChunkSize must be a multiple of chacha20BlockSize (64) so the block counter stays aligned.
	sealedStreamChunkSize = 64 * 1024
)

var (
	rpa4MemberMagic = []byte{0x39, 0x33, 0x3f, 0x25, 0xcd, 0xc8, 0xfd, 0xa0, 0xa2, 0xec, 0xdb, 0x38}
	rpycFileMagic   = []byte{0x8a, 0x48, 0xdd, 0x8d, 0x26, 0x6a, 0xad, 0x49, 0xf5, 0x27}
	rpycSlotMagic   = []byte{0x90, 0x49, 0x15, 0xfc, 0xb2, 0xa9, 0x2d, 0x6d, 0x8c, 0x57, 0xf1}
)

// ParseHexKey decodes a 32-byte (64 hex character) ChaCha20 key.
func ParseHexKey(s string) ([]byte, error) {
	s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "0x"), "0X")
	if s == "" {
		return nil, nil
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("invalid hex RPA key: %w", err)
	}
	if len(b) != chacha20KeySize {
		return nil, fmt.Errorf("RPA key must be %d bytes (%d hex chars), got %d bytes", chacha20KeySize, chacha20KeySize*2, len(b))
	}
	return b, nil
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isRPA4LegacyHeader(hdr []byte) bool {
	if len(hdr) < rpa4LegacyHdrSize || string(hdr[:len(rpa4HeaderPrefix)]) != rpa4HeaderPrefix {
		return false
	}
	for i := 8; i < 24; i++ {
		if !isHexByte(hdr[i]) {
			return false
		}
	}
	if hdr[24] != ' ' {
		return false
	}
	for i := 25; i < 33; i++ {
		if !isHexByte(hdr[i]) {
			return false
		}
	}
	return hdr[33] == '\n'
}

func isRPA4SealedHeader(hdr []byte, fileSize int64) bool {
	if len(hdr) < rpa4HeaderSize || string(hdr[:len(rpa4HeaderPrefix)]) != rpa4HeaderPrefix {
		return false
	}
	if isRPA4LegacyHeader(hdr) {
		return false
	}
	idxOff := binary.BigEndian.Uint64(hdr[8:16])
	idxLen := binary.BigEndian.Uint64(hdr[16:24])
	if idxOff < rpa4HeaderSize || idxLen == 0 || idxLen > uint64(MaxIndexBytes) {
		return false
	}
	if fileSize < 0 {
		return true
	}
	if idxOff > uint64(fileSize) || idxLen > uint64(fileSize)-idxOff {
		return false
	}
	idxEnd := idxOff + idxLen
	return uint64(fileSize) <= idxEnd+rpa4SignatureSize
}

func parseSealedRPA4(f *os.File, hdr []byte, archiveSize int64) (*Archive, error) {
	idxOff := int64(binary.BigEndian.Uint64(hdr[8:16]))
	idxLen := int64(binary.BigEndian.Uint64(hdr[16:24]))
	if idxOff < rpa4HeaderSize || idxLen <= 0 || idxOff > archiveSize || idxLen > archiveSize-idxOff {
		return nil, fmt.Errorf("invalid sealed RPA-4.0 index range offset=%d len=%d (archive size %d)", idxOff, idxLen, archiveSize)
	}
	idxEnd := idxOff + idxLen

	sr := io.NewSectionReader(f, idxOff, idxLen)
	zr, err := zlib.NewReader(sr)
	if err != nil {
		return nil, fmt.Errorf("open sealed RPA-4.0 zlib index: %w", err)
	}
	defer zr.Close()

	rawJSON, err := readBounded(zr, MaxIndexBytes)
	if err != nil {
		return nil, fmt.Errorf("read sealed RPA-4.0 index: %w", err)
	}

	idx, err := decodeSealedIndexBounded(rawJSON)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(idx))
	for name := range idx {
		names = append(names, name)
	}
	sort.Strings(names)

	entries := make([]Entry, 0, len(names))
	for _, name := range names {
		meta := idx[name]
		off := *meta.Offset
		length := *meta.Length
		if off < rpa4HeaderSize || length < 0 {
			return nil, fmt.Errorf("sealed RPA-4.0 entry %q has invalid offset/length (%d, %d)", name, off, length)
		}
		if off > archiveSize || length > archiveSize-off {
			return nil, fmt.Errorf("sealed RPA-4.0 entry %q range (%d+%d) exceeds archive size (%d)", name, off, length, archiveSize)
		}
		if length > 0 && off < idxEnd && idxOff < off+length {
			return nil, fmt.Errorf("sealed RPA-4.0 entry %q overlaps index range", name)
		}
		entries = append(entries, Entry{
			Name:   name,
			Sealed: true,
			SHA256: strings.ToLower(strings.TrimSpace(meta.SHA256)),
			Chunks: []Chunk{{
				Offset: off,
				Length: length,
			}},
		})
	}

	return &Archive{
		Version: "RPA-4.0-sealed",
		Size:    archiveSize,
		Entries: entries,
	}, nil
}

type sealedEntryMeta struct {
	Offset *int64 `json:"offset"`
	Length *int64 `json:"length"`
	SHA256 string `json:"sha256"`
}

func decodeSealedIndexBounded(rawJSON []byte) (map[string]sealedEntryMeta, error) {
	dec := json.NewDecoder(bytes.NewReader(rawJSON))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode sealed RPA-4.0 index JSON: %w", err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("decode sealed RPA-4.0 index JSON: expected object")
	}
	entries := make(map[string]sealedEntryMeta)
	sawEntries := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("decode sealed RPA-4.0 index JSON key: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("decode sealed RPA-4.0 index JSON: non-string key")
		}
		if key != "entries" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, fmt.Errorf("decode sealed RPA-4.0 index JSON field %q: %w", key, err)
			}
			continue
		}
		if sawEntries {
			return nil, errors.New("decode sealed RPA-4.0 index JSON: duplicate entries object")
		}
		sawEntries = true
		eTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("decode sealed RPA-4.0 entries: %w", err)
		}
		if d, ok := eTok.(json.Delim); !ok || d != '{' {
			return nil, errors.New("decode sealed RPA-4.0 entries: expected object")
		}
		for dec.More() {
			if len(entries) >= MaxFileCount {
				return nil, fmt.Errorf("RPA archive exceeds maximum file count (%d)", MaxFileCount)
			}
			nameTok, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("decode sealed RPA-4.0 entry name: %w", err)
			}
			name, ok := nameTok.(string)
			if !ok {
				return nil, errors.New("decode sealed RPA-4.0 entry name: expected string")
			}
			if _, dup := entries[name]; dup {
				return nil, fmt.Errorf("decode sealed RPA-4.0 entries: duplicate entry %q", name)
			}
			var meta sealedEntryMeta
			if err := dec.Decode(&meta); err != nil {
				return nil, fmt.Errorf("decode sealed RPA-4.0 entry %q: %w", name, err)
			}
			if meta.Offset == nil || meta.Length == nil {
				return nil, fmt.Errorf("decode sealed RPA-4.0 entry %q: missing required offset or length", name)
			}
			entries[name] = meta
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("decode sealed RPA-4.0 entries end: %w", err)
		}
	}
	if !sawEntries {
		return nil, errors.New("decode sealed RPA-4.0 index JSON: missing entries object")
	}
	return entries, nil
}

// verifySealedMembersPreFlight streams every sealed member in constant memory to verify
// its 12-byte magic and SHA-256 digest before any output directories or files are written.
func verifySealedMembersPreFlight(ctx context.Context, src *os.File, entries []Entry) error {
	buf := make([]byte, sealedStreamChunkSize)
	var hdr [rpa4MemberHdrBytes]byte
	for _, entry := range entries {
		if !entry.Sealed {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(entry.Chunks) != 1 {
			return fmt.Errorf("sealed entry %q must have exactly 1 chunk", entry.Name)
		}
		ch := entry.Chunks[0]
		if ch.Length < rpa4MemberHdrBytes {
			return fmt.Errorf("sealed entry %q is too short (%d bytes)", entry.Name, ch.Length)
		}
		sr := io.NewSectionReader(src, ch.Offset, ch.Length)
		if _, err := io.ReadFull(sr, hdr[:]); err != nil {
			return fmt.Errorf("read sealed entry %q header: %w", entry.Name, err)
		}
		if !bytes.HasPrefix(hdr[:], rpa4MemberMagic) {
			return fmt.Errorf("sealed entry %q missing RPA-4.0 member magic", entry.Name)
		}
		if entry.SHA256 == "" {
			continue
		}
		h := sha256.New()
		h.Write(hdr[:])
		if _, err := copyWithContext(ctx, h, sr, buf); err != nil {
			return fmt.Errorf("verify sealed entry %q: %w", entry.Name, err)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != entry.SHA256 {
			return fmt.Errorf("sealed entry %q sha256 mismatch (got %s, want %s)", entry.Name, got, entry.SHA256)
		}
	}
	return nil
}

// extractSealedMember decrypts a sealed RPA-4.0 member into dst using constant-memory
// streaming ChaCha20 + SHA-256 verification. If slotKey is provided for a sealed .rpyc/.rpymc
// member, its encrypted slots are rewritten into standard RENPY RPC2 format.
func extractSealedMember(ctx context.Context, src *os.File, dst io.Writer, entry Entry, key, slotKey []byte) error {
	if len(entry.Chunks) != 1 {
		return fmt.Errorf("sealed entry %q must have exactly 1 chunk", entry.Name)
	}
	if len(key) != chacha20KeySize {
		return fmt.Errorf("sealed RPA-4.0 archive requires a 32-byte --rpa-key (64 hex chars)")
	}
	ch := entry.Chunks[0]
	if ch.Length < rpa4MemberHdrBytes {
		return fmt.Errorf("sealed entry %q is too short (%d bytes)", entry.Name, ch.Length)
	}

	sr := io.NewSectionReader(src, ch.Offset, ch.Length)
	var hdr [rpa4MemberHdrBytes]byte
	if _, err := io.ReadFull(sr, hdr[:]); err != nil {
		return fmt.Errorf("read sealed entry %q: %w", entry.Name, err)
	}
	if !bytes.HasPrefix(hdr[:], rpa4MemberMagic) {
		return fmt.Errorf("sealed entry %q missing RPA-4.0 member magic", entry.Name)
	}
	nonce := hdr[len(rpa4MemberMagic):rpa4MemberHdrBytes]
	payloadLen := ch.Length - rpa4MemberHdrBytes

	h := sha256.New()
	if entry.SHA256 != "" {
		h.Write(hdr[:])
	}

	needSlotUnseal := len(slotKey) > 0 && isRPYCName(entry.Name) && payloadLen >= int64(len(rpycFileMagic)) && payloadLen <= MaxIndexBytes
	var unsealBuf bytes.Buffer
	var sink io.Writer = dst
	if needSlotUnseal {
		unsealBuf.Grow(int(payloadLen))
		sink = &unsealBuf
	}

	buf := make([]byte, sealedStreamChunkSize)
	remaining := payloadLen
	var counter uint32
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		want := int64(len(buf))
		if remaining < want {
			want = remaining
		}
		chunk := buf[:want]
		if _, err := io.ReadFull(sr, chunk); err != nil {
			return fmt.Errorf("read sealed entry %q: %w", entry.Name, err)
		}
		if entry.SHA256 != "" {
			h.Write(chunk)
		}
		if err := chacha20XOR(chunk, chunk, key, nonce, counter); err != nil {
			return err
		}
		if _, err := sink.Write(chunk); err != nil {
			return err
		}
		remaining -= want
		if remaining > 0 {
			counter += uint32(want / chacha20BlockSize)
		}
	}

	if entry.SHA256 != "" {
		got := hex.EncodeToString(h.Sum(nil))
		if got != entry.SHA256 {
			return fmt.Errorf("sealed entry %q sha256 mismatch (got %s, want %s)", entry.Name, got, entry.SHA256)
		}
	}

	if needSlotUnseal {
		plain := unsealBuf.Bytes()
		if bytes.HasPrefix(plain, rpycFileMagic) {
			unsealed, err := UnsealRPYC(plain, slotKey)
			if err != nil {
				return fmt.Errorf("unseal rpyc %q: %w", entry.Name, err)
			}
			plain = unsealed
		}
		if _, err := dst.Write(plain); err != nil {
			return err
		}
	}
	return nil
}

// UnsealRPYC rewrites a sealed .rpyc file (ChaCha20-encrypted slots) into standard RENPY RPC2 format.
func UnsealRPYC(data, key []byte) ([]byte, error) {
	if len(key) != chacha20KeySize {
		return nil, fmt.Errorf("ChaCha20 key must be %d bytes", chacha20KeySize)
	}
	if !bytes.HasPrefix(data, rpycFileMagic) {
		return nil, errors.New("not a sealed rpyc file")
	}

	type rpycSlot struct {
		num   uint32
		start uint64
		len   uint64
	}
	var slots []rpycSlot
	seenNums := make(map[uint32]struct{})
	sawTerminator := false
	pos := len(rpycFileMagic)
	for pos+12 <= len(data) {
		num := binary.LittleEndian.Uint32(data[pos : pos+4])
		start := uint64(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		length := uint64(binary.LittleEndian.Uint32(data[pos+8 : pos+12]))
		pos += 12
		if num == 0 {
			sawTerminator = true
			break
		}
		if _, dup := seenNums[num]; dup {
			return nil, fmt.Errorf("duplicate sealed rpyc slot %d", num)
		}
		seenNums[num] = struct{}{}
		if start > uint64(len(data)) || length > uint64(len(data))-start {
			return nil, fmt.Errorf("sealed rpyc slot %d out of bounds", num)
		}
		for _, prev := range slots {
			if start < prev.start+prev.len && prev.start < start+length {
				return nil, fmt.Errorf("sealed rpyc slot %d overlaps slot %d", num, prev.num)
			}
		}
		slots = append(slots, rpycSlot{num: num, start: start, len: length})
	}
	if !sawTerminator {
		return nil, errors.New("sealed rpyc missing slot table terminator")
	}
	if len(slots) == 0 {
		return nil, errors.New("sealed rpyc carries no slots")
	}

	const rpc2Magic = "RENPY RPC2"
	var totalOut uint64 = uint64(len(rpc2Magic) + 12*(len(slots)+1))
	minSlotHdr := uint64(len(rpycSlotMagic) + chacha20NonceSize)
	for _, s := range slots {
		if s.len < minSlotHdr {
			return nil, fmt.Errorf("slot %d is not a valid sealed slot", s.num)
		}
		ptLen := s.len - minSlotHdr
		if ptLen > math.MaxUint32-totalOut {
			return nil, errors.New("unsealed rpyc exceeds 4 GiB RPC2 limit")
		}
		totalOut += ptLen
	}

	out := make([]byte, len(rpc2Magic)+12*(len(slots)+1), totalOut)
	copy(out, rpc2Magic)

	for i, s := range slots {
		blob := data[s.start : s.start+s.len]
		if !bytes.HasPrefix(blob, rpycSlotMagic) {
			return nil, fmt.Errorf("slot %d is not a valid sealed slot", s.num)
		}
		nonce := blob[len(rpycSlotMagic) : len(rpycSlotMagic)+chacha20NonceSize]
		ct := blob[len(rpycSlotMagic)+chacha20NonceSize:]
		dataStart := len(out)
		out = append(out, ct...)
		if err := chacha20XOR(out[dataStart:], out[dataStart:], key, nonce, 0); err != nil {
			return nil, err
		}
		entryOff := len(rpc2Magic) + 12*i
		binary.LittleEndian.PutUint32(out[entryOff:entryOff+4], s.num)
		binary.LittleEndian.PutUint32(out[entryOff+4:entryOff+8], uint32(dataStart))
		binary.LittleEndian.PutUint32(out[entryOff+8:entryOff+12], uint32(len(ct)))
	}
	return out, nil
}

func hasAnyRPYCMagic(b []byte) bool {
	if bytes.HasPrefix(b, []byte("RENPY RPC2")) || bytes.HasPrefix(b, rpycFileMagic) {
		return true
	}
	// Legacy Ren'Py RPC1 files are raw zlib streams (CMF=0x78, valid FCHECK).
	if len(b) >= 2 && b[0] == 0x78 && ((uint16(b[0])<<8)|uint16(b[1]))%31 == 0 {
		return true
	}
	return false
}

func hasAnyImageMagic(b []byte) bool {
	if bytes.HasPrefix(b, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		return true
	}
	if bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}) {
		return true
	}
	if len(b) >= 12 && bytes.HasPrefix(b, []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")) {
		return true
	}
	if bytes.HasPrefix(b, []byte("GIF87a")) || bytes.HasPrefix(b, []byte("GIF89a")) {
		return true
	}
	if len(b) >= 14 && b[0] == 'B' && b[1] == 'M' && b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0 {
		return true
	}
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		return true
	}
	return false
}

func hasAnyAudioMagic(b []byte) bool {
	if bytes.HasPrefix(b, []byte("OggS")) || bytes.HasPrefix(b, []byte("fLaC")) || bytes.HasPrefix(b, []byte("ID3")) {
		return true
	}
	if len(b) >= 12 && bytes.HasPrefix(b, []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WAVE")) {
		return true
	}
	if len(b) >= 4 && b[0] == 0xff && (b[1]&0xe0) == 0xe0 && (b[1]&0x18) != 0x08 && (b[1]&0x06) != 0x00 && (b[2]&0xf0) != 0xf0 && (b[2]&0x0c) != 0x0c {
		return true
	}
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		return true
	}
	return false
}

func hasAnyVideoMagic(b []byte) bool {
	if bytes.HasPrefix(b, []byte{0x1a, 0x45, 0xdf, 0xa3}) || bytes.HasPrefix(b, []byte("OggS")) {
		return true
	}
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		return true
	}
	return false
}

// looksLikeText accepts UTF-8, UTF-16 BOM, CP1252, Latin-1, and Shift-JIS text
// while rejecting uniform random ciphertext (which contains NUL/control bytes).
func looksLikeText(b []byte) bool {
	if len(b) >= 2 && ((b[0] == 0xff && b[1] == 0xfe) || (b[0] == 0xfe && b[1] == 0xff)) {
		return true // UTF-16 LE/BE BOM
	}
	for _, c := range b {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\f' {
			return false
		}
	}
	return true
}

// verifySealedKeySanity decrypts only the leading bytes of representative entries
// to catch wrong ChaCha20 keys before creating directories or writing garbage to disk.
// Strong binary container headers are preferred over weak headers (.bmp, .mp3) and
// text heuristics; up to two entries from the highest available tier are checked.
func verifySealedKeySanity(src *os.File, entries []Entry, key []byte) error {
	type sanityCandidate struct {
		entry Entry
		label string
		check func([]byte) bool
	}

	var strong, weak, text []sanityCandidate
	for i := range entries {
		entry := &entries[i]
		if !entry.Sealed || len(entry.Chunks) != 1 || entry.Chunks[0].Length <= rpa4MemberHdrBytes {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name))
		switch ext {
		case ".rpyc", ".rpymc":
			if len(strong) < 2 {
				strong = append(strong, sanityCandidate{*entry, "RENPY RPC2/RPC1", hasAnyRPYCMagic})
			}
		case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".avif":
			if len(strong) < 2 {
				strong = append(strong, sanityCandidate{*entry, "image header", hasAnyImageMagic})
			}
		case ".ogg", ".opus", ".wav", ".flac", ".m4a":
			if len(strong) < 2 {
				strong = append(strong, sanityCandidate{*entry, "audio header", hasAnyAudioMagic})
			}
		case ".webm", ".mkv", ".mp4", ".ogv":
			if len(strong) < 2 {
				strong = append(strong, sanityCandidate{*entry, "video header", hasAnyVideoMagic})
			}
		case ".bmp":
			if len(weak) < 2 {
				weak = append(weak, sanityCandidate{*entry, "image header", hasAnyImageMagic})
			}
		case ".mp3":
			if len(weak) < 2 {
				weak = append(weak, sanityCandidate{*entry, "audio header", hasAnyAudioMagic})
			}
		case ".rpy", ".rpym", ".txt", ".json":
			if len(text) < 1 {
				text = append(text, sanityCandidate{*entry, "text content", looksLikeText})
			}
		}
	}

	selected := strong
	if len(selected) == 0 {
		selected = weak
	}
	if len(selected) == 0 {
		selected = text
	}
	for _, c := range selected {
		if err := checkSealedSample(src, c.entry, key, c.label, c.check); err != nil {
			return err
		}
	}
	return nil
}

func checkSealedSample(src *os.File, entry Entry, key []byte, expectLabel string, check func([]byte) bool) error {
	ch := entry.Chunks[0]
	sampleLen := ch.Length - rpa4MemberHdrBytes
	if sampleLen > 64 {
		sampleLen = 64
	}
	buf := make([]byte, rpa4MemberHdrBytes+sampleLen)
	sr := io.NewSectionReader(src, ch.Offset, int64(len(buf)))
	if _, err := io.ReadFull(sr, buf); err != nil {
		return nil
	}
	if !bytes.HasPrefix(buf, rpa4MemberMagic) {
		return nil
	}
	nonce := buf[len(rpa4MemberMagic):rpa4MemberHdrBytes]
	sample := buf[rpa4MemberHdrBytes:]
	if err := chacha20XOR(sample, sample, key, nonce, 0); err != nil {
		return err
	}
	if !check(sample) {
		return fmt.Errorf("possible wrong --rpa-key: decrypted header mismatch for %q (expected %s)", entry.Name, expectLabel)
	}
	return nil
}
