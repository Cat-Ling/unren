package rpa

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChaCha20RFC8439BlockVector(t *testing.T) {
	// RFC 8439 Section 2.3.2 test vector
	key, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	nonce, _ := hex.DecodeString("000000090000004a00000000")
	var got [64]byte
	chacha20Block(key, nonce, 1, &got)

	want, _ := hex.DecodeString(
		"10f1e7e4d13b5915500fdd1fa32071c4" +
			"c7d1f4c733c068030422aa9ac3d46c4e" +
			"d2826446079faa0914c2d705d98b02a2" +
			"b5129cd1de164eb9cbd083e8a2503c4e",
	)
	if !bytes.Equal(got[:], want) {
		t.Fatalf("RFC 8439 ChaCha20 block mismatch:\ngot:  %x\nwant: %x", got, want)
	}
}

func TestLegacyRPA4ListAndExtract(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	rpaPath := filepath.Join(dir, "legacy4.rpa")

	const key = uint64(0x42)
	payload := []byte("label start:\n    \"hello rpa4\"\n")
	headerPlaceholder := "RPA-4.0 0000000000000000 00000042\n"
	dataOffset := int64(len(headerPlaceholder))
	idxOffset := dataOffset + int64(len(payload))

	// Build minimal protocol-0 pickle dict: {"script.rpy": [(offset^key, len^key, "")]}
	pickle := fmt.Sprintf("(dp0\nS'script.rpy'\np1\n(lp2\n(I%d\nI%d\nS''\ntp3\nas.", dataOffset^int64(key), int64(len(payload))^int64(key))
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write([]byte(pickle))
	_ = zw.Close()

	var file bytes.Buffer
	fmt.Fprintf(&file, "RPA-4.0 %016x %08x\n", idxOffset, key)
	file.Write(payload)
	file.Write(zbuf.Bytes())

	if err := os.WriteFile(rpaPath, file.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	listing, err := List(rpaPath)
	if err != nil {
		t.Fatalf("List legacy RPA-4.0 failed: %v", err)
	}
	if listing.Version != "RPA-4.0" || len(listing.Entries) != 1 || listing.Entries[0].Name != "script.rpy" || listing.Entries[0].Sealed {
		t.Fatalf("unexpected listing: %+v", listing)
	}

	if err := Extract(rpaPath, outDir); err != nil {
		t.Fatalf("Extract legacy RPA-4.0 failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "script.rpy"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %q, want %q", got, payload)
	}
}

func buildSealedRPA4Fixture(t *testing.T, key, nonce, plain []byte, tamperCiphertext bool) string {
	t.Helper()
	ct := make([]byte, len(plain))
	if err := chacha20XOR(ct, plain, key, nonce, 0); err != nil {
		t.Fatal(err)
	}
	blob := make([]byte, 0, len(rpa4MemberMagic)+len(nonce)+len(ct))
	blob = append(blob, rpa4MemberMagic...)
	blob = append(blob, nonce...)
	blob = append(blob, ct...)
	sum := sha256.Sum256(blob)

	if tamperCiphertext {
		blob[len(blob)-1] ^= 0xff
	}

	meta := map[string]any{
		"entries": map[string]any{
			"sub/secret.rpy": map[string]any{
				"offset": rpa4HeaderSize,
				"length": len(blob),
				"sha256": hex.EncodeToString(sum[:]),
			},
		},
	}
	rawJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(rawJSON)
	_ = zw.Close()

	idxOff := uint64(rpa4HeaderSize + len(blob))
	idxLen := uint64(zbuf.Len())
	var hdr [rpa4HeaderSize]byte
	copy(hdr[:8], rpa4HeaderPrefix)
	binary.BigEndian.PutUint64(hdr[8:16], idxOff)
	binary.BigEndian.PutUint64(hdr[16:24], idxLen)

	sig := bytes.Repeat([]byte{0xaa}, rpa4SignatureSize)

	var out bytes.Buffer
	out.Write(hdr[:])
	out.Write(blob)
	out.Write(zbuf.Bytes())
	out.Write(sig)

	rpaPath := filepath.Join(t.TempDir(), "sealed.rpa")
	if err := os.WriteFile(rpaPath, out.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return rpaPath
}

func TestSealedRPA4ListExtractAndTamperDetection(t *testing.T) {
	key, _ := hex.DecodeString("00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff")
	nonce, _ := hex.DecodeString("0102030405060708090a0b0c")
	plain := []byte("label secret:\n    \"decrypted sealed member\"\n")

	rpaPath := buildSealedRPA4Fixture(t, key, nonce, plain, false)

	// List must work WITHOUT any key.
	listing, err := List(rpaPath)
	if err != nil {
		t.Fatalf("List sealed RPA-4.0 failed: %v", err)
	}
	if listing.Version != "RPA-4.0-sealed" || len(listing.Entries) != 1 || !listing.Entries[0].Sealed {
		t.Fatalf("unexpected sealed listing: %+v", listing)
	}

	// Extract without key must fail cleanly.
	noKeyOut := filepath.Join(t.TempDir(), "nokey")
	if err := Extract(rpaPath, noKeyOut); err == nil || !strings.Contains(err.Error(), "--rpa-key") {
		t.Fatalf("expected --rpa-key error, got %v", err)
	}

	// Extract with valid key must match plaintext byte-for-byte.
	okOut := filepath.Join(t.TempDir(), "ok")
	if err := ExtractWithOptions(rpaPath, okOut, ExtractOptions{Key: key}); err != nil {
		t.Fatalf("Extract sealed RPA-4.0 failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(okOut, "sub", "secret.rpy"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("decrypted mismatch: got %q, want %q", got, plain)
	}

	// Tampered ciphertext must fail sha256 verification.
	badPath := buildSealedRPA4Fixture(t, key, nonce, plain, true)
	badOut := filepath.Join(t.TempDir(), "bad")
	if err := ExtractWithOptions(badPath, badOut, ExtractOptions{Key: key}); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
}

func TestUnsealRPYC(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	nonce := bytes.Repeat([]byte{0x13}, 12)
	slotPlain := []byte("fake-zlib-slot-payload")
	ct := make([]byte, len(slotPlain))
	if err := chacha20XOR(ct, slotPlain, key, nonce, 0); err != nil {
		t.Fatal(err)
	}
	slotBlob := append(append(append([]byte{}, rpycSlotMagic...), nonce...), ct...)

	dataStart := uint32(len(rpycFileMagic) + 24)
	var sealed bytes.Buffer
	sealed.Write(rpycFileMagic)
	var entry [12]byte
	binary.LittleEndian.PutUint32(entry[0:4], 1)
	binary.LittleEndian.PutUint32(entry[4:8], dataStart)
	binary.LittleEndian.PutUint32(entry[8:12], uint32(len(slotBlob)))
	sealed.Write(entry[:])
	sealed.Write(make([]byte, 12)) // terminator
	sealed.Write(slotBlob)

	unsealed, err := UnsealRPYC(sealed.Bytes(), key)
	if err != nil {
		t.Fatalf("UnsealRPYC failed: %v", err)
	}
	if !bytes.HasPrefix(unsealed, []byte("RENPY RPC2")) {
		t.Fatalf("missing RENPY RPC2 header: %q", unsealed[:10])
	}
	outStart := binary.LittleEndian.Uint32(unsealed[14:18])
	outLen := binary.LittleEndian.Uint32(unsealed[18:22])
	if !bytes.Equal(unsealed[outStart:outStart+outLen], slotPlain) {
		t.Fatalf("unsealed slot mismatch: got %q, want %q", unsealed[outStart:outStart+outLen], slotPlain)
	}
}

func TestChaCha20CounterOverflow(t *testing.T) {
	key := bytes.Repeat([]byte{0x11}, 32)
	nonce := bytes.Repeat([]byte{0x22}, 12)
	buf := make([]byte, 128) // 2 blocks
	if err := chacha20XOR(buf, buf, key, nonce, 0xffffffff); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("expected counter overflow error, got %v", err)
	}
}

func TestUnsealRPYCRejectsOverlappingDuplicateAndMissingTerminator(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	nonce := bytes.Repeat([]byte{0x13}, 12)
	slotBlob := append(append(append([]byte{}, rpycSlotMagic...), nonce...), []byte("payload")...)

	// 1. Overlapping slots pointing to the same offset (amplification bomb)
	var overlap bytes.Buffer
	overlap.Write(rpycFileMagic)
	start := uint32(len(rpycFileMagic) + 36)
	var e [12]byte
	binary.LittleEndian.PutUint32(e[0:4], 1)
	binary.LittleEndian.PutUint32(e[4:8], start)
	binary.LittleEndian.PutUint32(e[8:12], uint32(len(slotBlob)))
	overlap.Write(e[:])
	binary.LittleEndian.PutUint32(e[0:4], 2)
	overlap.Write(e[:])
	overlap.Write(make([]byte, 12))
	overlap.Write(slotBlob)
	if _, err := UnsealRPYC(overlap.Bytes(), key); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("expected overlap error, got %v", err)
	}

	// 2. Duplicate slot number
	var dup bytes.Buffer
	dup.Write(rpycFileMagic)
	binary.LittleEndian.PutUint32(e[0:4], 1)
	binary.LittleEndian.PutUint32(e[4:8], start)
	binary.LittleEndian.PutUint32(e[8:12], uint32(len(slotBlob)))
	dup.Write(e[:])
	binary.LittleEndian.PutUint32(e[0:4], 1)
	binary.LittleEndian.PutUint32(e[4:8], start+uint32(len(slotBlob)))
	dup.Write(e[:])
	dup.Write(make([]byte, 12))
	dup.Write(slotBlob)
	dup.Write(slotBlob)
	if _, err := UnsealRPYC(dup.Bytes(), key); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate slot error, got %v", err)
	}

	// 3. Missing terminator (stream ends right after slot table entry)
	var noterm bytes.Buffer
	noterm.Write(rpycFileMagic)
	binary.LittleEndian.PutUint32(e[0:4], 1)
	binary.LittleEndian.PutUint32(e[4:8], uint32(len(rpycFileMagic)+12))
	binary.LittleEndian.PutUint32(e[8:12], 0)
	noterm.Write(e[:])
	if _, err := UnsealRPYC(noterm.Bytes(), key); err == nil || !strings.Contains(err.Error(), "terminator") {
		t.Fatalf("expected missing terminator error, got %v", err)
	}
}

func TestCaseInsensitiveFileToFileCollisionRejected(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	rpaPath := filepath.Join(dir, "ci.rpa")

	meta := map[string]any{
		"entries": map[string]any{
			"script.rpy": map[string]any{"offset": rpa4HeaderSize, "length": 0},
			"SCRIPT.RPY": map[string]any{"offset": rpa4HeaderSize, "length": 0},
		},
	}
	rawJSON, _ := json.Marshal(meta)
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(rawJSON)
	_ = zw.Close()

	var hdr [rpa4HeaderSize]byte
	copy(hdr[:8], rpa4HeaderPrefix)
	binary.BigEndian.PutUint64(hdr[8:16], uint64(rpa4HeaderSize))
	binary.BigEndian.PutUint64(hdr[16:24], uint64(zbuf.Len()))
	var file bytes.Buffer
	file.Write(hdr[:])
	file.Write(zbuf.Bytes())
	file.Write(bytes.Repeat([]byte{0}, rpa4SignatureSize))
	if err := os.WriteFile(rpaPath, file.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	if err := Extract(rpaPath, outDir); err == nil || !strings.Contains(err.Error(), "case-insensitive duplicate") {
		t.Fatalf("expected case-insensitive duplicate error, got %v", err)
	}
}

func TestSealedRPA4StreamingMultiChunkAndSlotUnseal(t *testing.T) {
	key, _ := hex.DecodeString("00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff")
	slotKey, _ := hex.DecodeString("ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100")
	nonce, _ := hex.DecodeString("0102030405060708090a0b0c")

	// > 3 streaming chunks (200 KiB) to verify ChaCha20 block-counter continuity across chunks.
	bigPlain := bytes.Repeat([]byte("0123456789abcdef"), 12800) // 204,800 bytes
	// Sealed .rpyc member
	slotPlain := []byte("slot-zlib-payload")
	slotCT := make([]byte, len(slotPlain))
	_ = chacha20XOR(slotCT, slotPlain, slotKey, nonce, 0)
	slotBlob := append(append(append([]byte{}, rpycSlotMagic...), nonce...), slotCT...)
	dataStart := uint32(len(rpycFileMagic) + 24)
	var sealedRPYC bytes.Buffer
	sealedRPYC.Write(rpycFileMagic)
	var se [12]byte
	binary.LittleEndian.PutUint32(se[0:4], 1)
	binary.LittleEndian.PutUint32(se[4:8], dataStart)
	binary.LittleEndian.PutUint32(se[8:12], uint32(len(slotBlob)))
	sealedRPYC.Write(se[:])
	sealedRPYC.Write(make([]byte, 12))
	sealedRPYC.Write(slotBlob)

	// CP1252 text and RPC1 zlib .rpyc (must not trigger false-positive wrong-key rejection).
	cp1252Text := []byte("Caf\xe9 \x97 R\xe9sum\xe9\n")
	var rpc1Buf bytes.Buffer
	zw1 := zlib.NewWriter(&rpc1Buf)
	_, _ = zw1.Write([]byte("legacy rpc1"))
	_ = zw1.Close()

	members := map[string][]byte{
		"00credits.txt": cp1252Text,
		"01legacy.rpyc": rpc1Buf.Bytes(),
		"big.bin":       bigPlain,
		"sealed.rpyc":   sealedRPYC.Bytes(),
	}

	var body bytes.Buffer
	body.Write(make([]byte, rpa4HeaderSize))
	entryMeta := make(map[string]any, len(members))
	for name, plain := range members {
		ct := make([]byte, len(plain))
		if err := chacha20XOR(ct, plain, key, nonce, 0); err != nil {
			t.Fatal(err)
		}
		blob := append(append(append([]byte{}, rpa4MemberMagic...), nonce...), ct...)
		sum := sha256.Sum256(blob)
		off := body.Len()
		body.Write(blob)
		entryMeta[name] = map[string]any{
			"offset": off,
			"length": len(blob),
			"sha256": hex.EncodeToString(sum[:]),
		}
	}

	rawJSON, _ := json.Marshal(map[string]any{"entries": entryMeta})
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(rawJSON)
	_ = zw.Close()

	idxOff := uint64(body.Len())
	body.Write(zbuf.Bytes())
	body.Write(make([]byte, rpa4SignatureSize))
	raw := body.Bytes()
	copy(raw[:8], rpa4HeaderPrefix)
	binary.BigEndian.PutUint64(raw[8:16], idxOff)
	binary.BigEndian.PutUint64(raw[16:24], uint64(zbuf.Len()))

	dir := t.TempDir()
	rpaPath := filepath.Join(dir, "multi.rpa")
	outDir := filepath.Join(dir, "out")
	if err := os.WriteFile(rpaPath, raw, 0644); err != nil {
		t.Fatal(err)
	}

	if err := ExtractWithOptions(rpaPath, outDir, ExtractOptions{Key: key, SlotKey: slotKey}); err != nil {
		t.Fatalf("ExtractWithOptions failed: %v", err)
	}
	gotBig, err := os.ReadFile(filepath.Join(outDir, "big.bin"))
	if err != nil || !bytes.Equal(gotBig, bigPlain) {
		t.Fatalf("big.bin mismatch (err=%v, len=%d)", err, len(gotBig))
	}
	gotRPYC, err := os.ReadFile(filepath.Join(outDir, "sealed.rpyc"))
	if err != nil || !bytes.HasPrefix(gotRPYC, []byte("RENPY RPC2")) {
		t.Fatalf("sealed.rpyc was not unsealed to RENPY RPC2 (err=%v)", err)
	}
	gotCP, err := os.ReadFile(filepath.Join(outDir, "00credits.txt"))
	if err != nil || !bytes.Equal(gotCP, cp1252Text) {
		t.Fatalf("00credits.txt mismatch (err=%v)", err)
	}
}

func TestSealedRPA4PreFlightNoPartialWritesAndSchemaChecks(t *testing.T) {
	key := bytes.Repeat([]byte{0x11}, 32)
	nonce := bytes.Repeat([]byte{0x22}, 12)
	makeBlob := func(plain []byte, tamper bool) ([]byte, string) {
		ct := make([]byte, len(plain))
		_ = chacha20XOR(ct, plain, key, nonce, 0)
		blob := append(append(append([]byte{}, rpa4MemberMagic...), nonce...), ct...)
		sum := sha256.Sum256(blob)
		if tamper {
			blob[len(blob)-1] ^= 0xff
		}
		return blob, hex.EncodeToString(sum[:])
	}
	b1, s1 := makeBlob([]byte("good"), false)
	b2, s2 := makeBlob([]byte("bad"), true)
	off1 := rpa4HeaderSize
	off2 := off1 + len(b1)
	rawJSON, _ := json.Marshal(map[string]any{
		"entries": map[string]any{
			"a_good.txt": map[string]any{"offset": off1, "length": len(b1), "sha256": s1},
			"b_bad.txt":  map[string]any{"offset": off2, "length": len(b2), "sha256": s2},
		},
	})
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(rawJSON)
	_ = zw.Close()

	var out bytes.Buffer
	var hdr [rpa4HeaderSize]byte
	copy(hdr[:8], rpa4HeaderPrefix)
	binary.BigEndian.PutUint64(hdr[8:16], uint64(off2+len(b2)))
	binary.BigEndian.PutUint64(hdr[16:24], uint64(zbuf.Len()))
	out.Write(hdr[:])
	out.Write(b1)
	out.Write(b2)
	out.Write(zbuf.Bytes())
	out.Write(make([]byte, rpa4SignatureSize))

	dir := t.TempDir()
	rpaPath := filepath.Join(dir, "tampered.rpa")
	outDir := filepath.Join(dir, "out")
	_ = os.WriteFile(rpaPath, out.Bytes(), 0644)

	if err := ExtractWithOptions(rpaPath, outDir, ExtractOptions{Key: key}); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatal("expected no output directory or partial files written when pre-flight digest check fails")
	}

	// Malformed JSON schemas must be rejected.
	for name, payload := range map[string]string{
		"missing_entries": `{"archive":"x"}`,
		"missing_fields":  `{"entries":{"a.txt":{}}}`,
		"duplicate_key":   `{"entries":{"a.txt":{"offset":24,"length":24},"a.txt":{"offset":24,"length":24}}}`,
	} {
		if _, err := decodeSealedIndexBounded([]byte(payload)); err == nil {
			t.Fatalf("expected decodeSealedIndexBounded to reject %s", name)
		}
	}
}

func TestSealedKeySanityMagicsAndTierPreference(t *testing.T) {
	// BMP requires 14-byte header with zeroed reserved bytes [6:10].
	validBMP := []byte{'B', 'M', 0x36, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x36, 0x00, 0x00, 0x00}
	if !hasAnyImageMagic(validBMP) {
		t.Fatal("expected valid BMP header to be accepted")
	}
	if hasAnyImageMagic([]byte("BM")) {
		t.Fatal("expected truncated 2-byte BM to be rejected")
	}
	badBMP := append([]byte{}, validBMP...)
	badBMP[6] = 0x01
	if hasAnyImageMagic(badBMP) {
		t.Fatal("expected BMP with non-zero reserved bytes to be rejected")
	}

	// MP3 frame sync requires valid MPEG version, layer, bitrate, and sample rate bits.
	if !hasAnyAudioMagic([]byte{0xff, 0xfb, 0x90, 0x00}) {
		t.Fatal("expected valid MPEG-1 Layer III header to be accepted")
	}
	for _, invalid := range [][]byte{
		{0xff, 0xe0},             // too short
		{0xff, 0xeb, 0x90, 0x00}, // reserved version (0x08)
		{0xff, 0xf9, 0x90, 0x00}, // reserved layer (0x00)
		{0xff, 0xfb, 0xf0, 0x00}, // invalid bitrate (0xf0)
		{0xff, 0xfb, 0x9c, 0x00}, // reserved sample rate (0x0c)
	} {
		if hasAnyAudioMagic(invalid) {
			t.Fatalf("expected invalid MP3 header %x to be rejected", invalid)
		}
	}

	key := bytes.Repeat([]byte{0x5a}, 32)
	nonce := bytes.Repeat([]byte{0x07}, 12)
	seal := func(plain []byte) []byte {
		ct := make([]byte, len(plain))
		if err := chacha20XOR(ct, plain, key, nonce, 0); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		b.Write(rpa4MemberMagic)
		b.Write(nonce)
		b.Write(ct)
		return b.Bytes()
	}

	// Build an archive with:
	// - a_sound.mp3 (weak tier, valid header even under wrong key? No, simulate wrong content in strong tier)
	// - b_good.png (strong tier #1, valid PNG)
	// - c_bad.rpyc (strong tier #2, invalid header)
	mp3Blob := seal([]byte{0xff, 0xfb, 0x90, 0x00, 0x00, 0x00})
	pngBlob := seal([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00})
	badRpycBlob := seal([]byte("not-a-valid-rpyc-header"))

	var data bytes.Buffer
	var entries []Entry
	add := func(name string, blob []byte) {
		off := int64(data.Len())
		data.Write(blob)
		entries = append(entries, Entry{
			Name:   name,
			Sealed: true,
			Chunks: []Chunk{{Offset: off, Length: int64(len(blob))}},
		})
	}
	add("a_sound.mp3", mp3Blob)
	add("b_good.png", pngBlob)
	add("c_bad.rpyc", badRpycBlob)

	tmp := filepath.Join(t.TempDir(), "sanity.bin")
	if err := os.WriteFile(tmp, data.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// Strong tier checks both b_good.png and c_bad.rpyc, catching c_bad.rpyc.
	if err := verifySealedKeySanity(f, entries, key); err == nil || !strings.Contains(err.Error(), "c_bad.rpyc") {
		t.Fatalf("expected strong-tier check to reject c_bad.rpyc, got %v", err)
	}
}
