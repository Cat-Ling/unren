package rpa

import (
	"bytes"
	"compress/zlib"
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
	"unicode/utf8"
)

const (
	rpa4HeaderPrefix   = "RPA-4.0 "
	rpa4HeaderSize     = 24
	rpa4SignatureSize  = 64
	rpa4LegacyHdrSize  = 34
	rpa4MemberHdrBytes = 12 + chacha20NonceSize // 12-byte magic + 12-byte ChaCha20 nonce
)

var (
	rpa4MemberMagic = []byte{0x39, 0x33, 0x3f, 0x25, 0xcd, 0xc8, 0xfd, 0xa0, 0xa2, 0xec, 0xdb, 0x38}
	rpycFileMagic   = []byte{0x8a, 0x48, 0xdd, 0x8d, 0x26, 0x6a, 0xad, 0x49, 0xf5, 0x27}
	rpycSlotMagic   = []byte{0x90, 0x49, 0x15, 0xfc, 0xb2, 0xa9, 0x2d, 0x6d, 0x8c, 0x57, 0xf1}
)

type sealedRPA4Index struct {
	Entries map[string]struct {
		Offset int64  `json:"offset"`
		Length int64  `json:"length"`
		SHA256 string `json:"sha256"`
	} `json:"entries"`
}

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
		if meta.Offset < 0 || meta.Length < 0 {
			return nil, fmt.Errorf("sealed RPA-4.0 entry %q has negative offset/length (%d, %d)", name, meta.Offset, meta.Length)
		}
		entries = append(entries, Entry{
			Name:   name,
			Sealed: true,
			SHA256: strings.ToLower(strings.TrimSpace(meta.SHA256)),
			Chunks: []Chunk{{
				Offset: meta.Offset,
				Length: meta.Length,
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
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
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
			var meta sealedEntryMeta
			if err := dec.Decode(&meta); err != nil {
				return nil, fmt.Errorf("decode sealed RPA-4.0 entry %q: %w", name, err)
			}
			entries[name] = meta
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("decode sealed RPA-4.0 entries end: %w", err)
		}
	}
	return entries, nil
}

func readAndDecryptSealedMember(src *os.File, entry Entry, key []byte) ([]byte, error) {
	if len(entry.Chunks) != 1 {
		return nil, fmt.Errorf("sealed entry %q must have exactly 1 chunk", entry.Name)
	}
	if len(key) != chacha20KeySize {
		return nil, fmt.Errorf("sealed RPA-4.0 archive requires a 32-byte --rpa-key (64 hex chars)")
	}
	ch := entry.Chunks[0]
	if ch.Length < rpa4MemberHdrBytes {
		return nil, fmt.Errorf("sealed entry %q is too short (%d bytes)", entry.Name, ch.Length)
	}
	blob := make([]byte, ch.Length)
	sr := io.NewSectionReader(src, ch.Offset, ch.Length)
	if _, err := io.ReadFull(sr, blob); err != nil {
		return nil, fmt.Errorf("read sealed entry %q: %w", entry.Name, err)
	}
	if entry.SHA256 != "" {
		sum := sha256.Sum256(blob)
		got := hex.EncodeToString(sum[:])
		if got != entry.SHA256 {
			return nil, fmt.Errorf("sealed entry %q sha256 mismatch (got %s, want %s)", entry.Name, got, entry.SHA256)
		}
	}
	if !bytes.HasPrefix(blob, rpa4MemberMagic) {
		return nil, fmt.Errorf("sealed entry %q missing RPA-4.0 member magic", entry.Name)
	}
	nonce := blob[len(rpa4MemberMagic):rpa4MemberHdrBytes]
	payload := blob[rpa4MemberHdrBytes:]
	if err := chacha20XOR(payload, payload, key, nonce, 0); err != nil {
		return nil, err
	}
	return payload, nil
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

func hasAnyImageMagic(b []byte) bool {
	if bytes.HasPrefix(b, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		return true // PNG
	}
	if bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}) {
		return true // JPEG
	}
	if len(b) >= 12 && bytes.HasPrefix(b, []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP")) {
		return true // WebP
	}
	if bytes.HasPrefix(b, []byte("GIF87a")) || bytes.HasPrefix(b, []byte("GIF89a")) {
		return true // GIF
	}
	if bytes.HasPrefix(b, []byte("BM")) {
		return true // BMP
	}
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		return true // AVIF / HEIF / ISO BMFF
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
	if len(b) >= 2 && b[0] == 0xff && (b[1]&0xe0) == 0xe0 {
		return true // MPEG audio frame sync
	}
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		return true // M4A / AAC
	}
	return false
}

func hasAnyVideoMagic(b []byte) bool {
	if bytes.HasPrefix(b, []byte{0x1a, 0x45, 0xdf, 0xa3}) || bytes.HasPrefix(b, []byte("OggS")) {
		return true // WebM/MKV or OGV
	}
	if len(b) >= 12 && bytes.Equal(b[4:8], []byte("ftyp")) {
		return true // MP4
	}
	return false
}

// verifySealedKeySanity decrypts only the leading bytes of the first entry with a
// known file family (scripts, images, audio, video, UTF-8 text) to catch wrong keys
// early before creating directories or writing garbage to disk.
// Format checks intentionally accept any valid container magic within the same media
// family because games often store WebP/PNG bytes under a .jpg extension (and vice versa).
func verifySealedKeySanity(src *os.File, entries []Entry, key []byte) error {
	for _, entry := range entries {
		if !entry.Sealed || len(entry.Chunks) != 1 {
			continue
		}
		ch := entry.Chunks[0]
		if ch.Length <= rpa4MemberHdrBytes {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name))
		var expectLabel string
		var check func(sample []byte) bool

		switch ext {
		case ".rpyc", ".rpymc":
			expectLabel = "RENPY RPC2"
			check = func(b []byte) bool {
				return len(b) >= 10 && (bytes.HasPrefix(b, []byte("RENPY RPC2")) || bytes.HasPrefix(b, rpycFileMagic))
			}
		case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".avif":
			expectLabel = "image header"
			check = hasAnyImageMagic
		case ".ogg", ".opus", ".wav", ".flac", ".mp3", ".m4a":
			expectLabel = "audio header"
			check = hasAnyAudioMagic
		case ".webm", ".mkv", ".mp4", ".ogv":
			expectLabel = "video header"
			check = hasAnyVideoMagic
		case ".rpy", ".rpym", ".txt", ".json":
			expectLabel = "UTF-8 text"
			check = func(b []byte) bool {
				if bytes.IndexByte(b, 0) >= 0 {
					return false
				}
				return utf8.Valid(b)
			}
		default:
			continue
		}

		sampleLen := ch.Length - rpa4MemberHdrBytes
		if sampleLen > 64 {
			sampleLen = 64
		}
		buf := make([]byte, rpa4MemberHdrBytes+sampleLen)
		sr := io.NewSectionReader(src, ch.Offset, int64(len(buf)))
		if _, err := io.ReadFull(sr, buf); err != nil {
			return nil // let full extraction report I/O errors
		}
		if !bytes.HasPrefix(buf, rpa4MemberMagic) {
			return nil // let full extraction report magic error
		}
		nonce := buf[len(rpa4MemberMagic):rpa4MemberHdrBytes]
		sample := buf[rpa4MemberHdrBytes:]
		if err := chacha20XOR(sample, sample, key, nonce, 0); err != nil {
			return err
		}
		if expectLabel == "UTF-8 text" && sampleLen == 64 {
			for len(sample) > 0 && !utf8.Valid(sample) {
				if len(sample) < 61 {
					break
				}
				sample = sample[:len(sample)-1]
			}
		}
		if !check(sample) {
			// Distinguish corrupted ciphertext from a wrong key when sha256 metadata exists.
			if entry.SHA256 != "" {
				full := io.NewSectionReader(src, ch.Offset, ch.Length)
				h := sha256.New()
				if _, err := io.Copy(h, full); err == nil {
					got := hex.EncodeToString(h.Sum(nil))
					if got != entry.SHA256 {
						return fmt.Errorf("sealed entry %q sha256 mismatch (got %s, want %s)", entry.Name, got, entry.SHA256)
					}
				}
			}
			return fmt.Errorf("possible wrong --rpa-key: decrypted header mismatch for %q (expected %s)", entry.Name, expectLabel)
		}
		return nil // first known-family entry passed
	}
	return nil
}
