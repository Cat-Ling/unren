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
