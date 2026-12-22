package rpa

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// encodeSimplePickle builds a minimal protocol-2 pickle dict for test fixtures:
// map[string][][3]any where each chunk is (offset int64, length int64, prefix []byte).
func writePickleInt(b *bytes.Buffer, v int64) {
	if v >= -2147483648 && v <= 2147483647 {
		b.WriteByte('J')
		_ = binary.Write(b, binary.LittleEndian, int32(v))
		return
	}
	// Encode positive >int32 values as LONG1 (little-endian two's complement)
	var raw [9]byte
	n := 0
	uv := uint64(v)
	for uv > 0 {
		raw[n] = byte(uv & 0xff)
		uv >>= 8
		n++
	}
	if n > 0 && raw[n-1]&0x80 != 0 {
		raw[n] = 0x00
		n++
	}
	b.WriteByte(0x8a)
	b.WriteByte(byte(n))
	b.Write(raw[:n])
}

func encodeSimplePickle(entries map[string][]Chunk) []byte {
	var b bytes.Buffer
	b.Write([]byte{0x80, 0x02}) // PROTO 2
	b.WriteByte('}')            // EMPTY_DICT
	b.WriteByte('(')            // MARK
	for name, chunks := range entries {
		// SHORT_BINUNICODE / BINUNICODE
		b.WriteByte('X')
		_ = binary.Write(&b, binary.LittleEndian, uint32(len(name)))
		b.WriteString(name)

		b.WriteByte(']') // EMPTY_LIST
		b.WriteByte('(') // MARK
		for _, ch := range chunks {
			writePickleInt(&b, ch.Offset)
			writePickleInt(&b, ch.Length)
			// prefix as BINSTRING
			b.WriteByte('T')
			_ = binary.Write(&b, binary.LittleEndian, int32(len(ch.Prefix)))
			b.Write(ch.Prefix)
			b.WriteByte(0x87) // TUPLE3
		}
		b.WriteByte('e') // APPENDS
	}
	b.WriteByte('u') // SETITEMS
	b.WriteByte('.') // STOP
	return b.Bytes()
}

func buildTestRPA(t *testing.T, version string, key uint64, files map[string][]byte, prefixMap map[string][]byte) string {
	t.Helper()
	var headerPlaceholder string
	switch version {
	case "RPA-2.0":
		headerPlaceholder = "RPA-2.0 0000000000000000\n"
	case "RPA-3.0":
		headerPlaceholder = fmt.Sprintf("RPA-3.0 0000000000000000 %08x\n", key)
	case "RPA-3.2":
		headerPlaceholder = fmt.Sprintf("RPA-3.2 0000000000000000 00000000 %08x\n", key)
	default:
		t.Fatalf("unsupported test version %s", version)
	}

	var buf bytes.Buffer
	buf.WriteString(headerPlaceholder)

	idx := make(map[string][]Chunk, len(files))
	for name, data := range files {
		prefix := prefixMap[name]
		rest := data
		if len(prefix) > 0 {
			rest = data[len(prefix):]
		}
		ofs := int64(buf.Len())
		buf.Write(rest)
		encOfs := ofs
		encLen := int64(len(data))
		if version != "RPA-2.0" {
			encOfs = int64(uint64(ofs) ^ key)
			encLen = int64(uint64(len(data)) ^ key)
		}
		idx[name] = []Chunk{{Offset: encOfs, Length: encLen, Prefix: prefix}}
	}

	idxOfs := buf.Len()
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	_, _ = zw.Write(encodeSimplePickle(idx))
	_ = zw.Close()
	buf.Write(zbuf.Bytes())

	raw := buf.Bytes()
	var header string
	switch version {
	case "RPA-2.0":
		header = fmt.Sprintf("RPA-2.0 %016x\n", idxOfs)
	case "RPA-3.0":
		header = fmt.Sprintf("RPA-3.0 %016x %08x\n", idxOfs, key)
	case "RPA-3.2":
		header = fmt.Sprintf("RPA-3.2 %016x 00000000 %08x\n", idxOfs, key)
	}
	copy(raw[:len(header)], header)

	out := filepath.Join(t.TempDir(), "test.rpa")
	if err := os.WriteFile(out, raw, 0644); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestExtractRPAAllVersionsAndPrefix(t *testing.T) {
	for _, tc := range []struct {
		version string
		key     uint64
	}{
		{"RPA-2.0", 0},
		{"RPA-3.0", 0x12345678},
		{"RPA-3.2", 0xCAFEBABE},
	} {
		t.Run(tc.version, func(t *testing.T) {
			files := map[string][]byte{
				"a.txt":            []byte("hello world"),
				"sub/dir/file.bin": []byte{0x00, 0x01, 0x02, 0xFF, 0xFE},
				"empty.txt":        []byte{},
			}
			prefixes := map[string][]byte{
				"a.txt": []byte("hel"),
			}
			rpaPath := buildTestRPA(t, tc.version, tc.key, files, prefixes)
			outDir := t.TempDir()

			if err := Extract(rpaPath, outDir); err != nil {
				t.Fatalf("Extract(%s) failed: %v", tc.version, err)
			}

			for name, want := range files {
				got, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(name)))
				if err != nil {
					t.Fatalf("read %s: %v", name, err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("%s mismatch: got %x want %x", name, got, want)
				}
			}
		})
	}
}

func TestRejectPathTraversalAndSymlinks(t *testing.T) {
	badPaths := []string{
		"../escape.txt",
		"sub/../../escape.txt",
		`..\escape.txt`,
		"/etc/passwd",
		"C:/Windows/win.ini",
		"bad\x00name.txt",
	}
	for _, bad := range badPaths {
		rpaPath := buildTestRPA(t, "RPA-3.0", 0x11223344, map[string][]byte{bad: []byte("pwn")}, nil)
		outDir := t.TempDir()
		if err := Extract(rpaPath, outDir); err == nil {
			t.Fatalf("expected error for malicious path %q, got nil", bad)
		}
	}

	if runtime.GOOS != "windows" {
		outDir := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(outDir, "linkdir")); err != nil {
			t.Fatal(err)
		}
		rpaPath := buildTestRPA(t, "RPA-3.0", 0x11223344, map[string][]byte{"linkdir/pwn.txt": []byte("pwn")}, nil)
		if err := Extract(rpaPath, outDir); err == nil {
			t.Fatal("expected error when extracting through symlink")
		}
		if _, err := os.Stat(filepath.Join(outside, "pwn.txt")); !os.IsNotExist(err) {
			t.Fatal("symlink escape wrote file outside output directory")
		}
	}
}

func TestRejectCorruptOffsetsAndDisallowedPickle(t *testing.T) {
	// Wrong XOR key causes huge/out-of-bounds offset & length
	rpaPath := buildTestRPA(t, "RPA-3.0", 0x12345678, map[string][]byte{"a.txt": []byte("hello")}, nil)
	raw, _ := os.ReadFile(rpaPath)
	// Corrupt key in header from 12345678 to ffffffff
	corrupted := bytes.Replace(raw, []byte("12345678"), []byte("ffffffff"), 1)
	badPath := filepath.Join(t.TempDir(), "badkey.rpa")
	_ = os.WriteFile(badPath, corrupted, 0644)

	outDir := t.TempDir()
	err := Extract(badPath, outDir)
	if err == nil {
		t.Fatal("expected error for corrupted XOR key")
	}
	if !strings.Contains(err.Error(), "exceeds archive size") && !strings.Contains(err.Error(), "negative") {
		t.Fatalf("unexpected error for corrupted key: %v", err)
	}

	// Disallowed pickle GLOBAL (os.system) must be rejected
	maliciousPickle := []byte("cos\nsystem\n(S'echo pwn'\ntR.")
	if _, err := unpickleData(maliciousPickle); err == nil {
		t.Fatal("expected error for disallowed pickle GLOBAL os.system")
	}
}

func TestPickleProto0to2BytesAndRawUnicodeEscape(t *testing.T) {
	// Python 3 pickle.dumps(b"", protocol=2): PROTO 2, GLOBAL '__builtin__ bytes', EMPTY_TUPLE, REDUCE, STOP
	emptyBytesProto2 := []byte("\x80\x02c__builtin__\nbytes\n)R.")
	val, err := unpickleData(emptyBytesProto2)
	if err != nil {
		t.Fatalf("failed to unpickle protocol-2 empty bytes: %v", err)
	}
	b, ok := val.([]byte)
	if !ok || len(b) != 0 {
		t.Fatalf("expected empty []byte, got %T %v", val, val)
	}

	// Python 3 pickle.dumps(b"\x89PNG\xff\x80", protocol=0): GLOBAL _codecs.encode + V(raw latin1) + V(latin1) + TUPLE + REDUCE
	proto0Bin := []byte("c_codecs\nencode\n(V\x89PNG\xff\x80\nVlatin1\ntR.")
	val2, err := unpickleData(proto0Bin)
	if err != nil {
		t.Fatalf("failed to unpickle protocol-0 raw latin1 bytes: %v", err)
	}
	want := []byte{0x89, 'P', 'N', 'G', 0xff, 0x80}
	got, ok := val2.([]byte)
	if !ok || !bytes.Equal(got, want) {
		t.Fatalf("expected %x, got %T %x", want, val2, got)
	}
}

func TestAuditRegressions(t *testing.T) {
	t.Run("64bit_msb_xor_key", func(t *testing.T) {
		tmp := t.TempDir()
		rpaPath := filepath.Join(tmp, "msb.rpa")
		outDir := filepath.Join(tmp, "out")
		payload := []byte("msb-key-payload")
		const key uint64 = 0x8000000000000001

		// Build RPA-3.0 header with 64-bit MSB key and 0x prefix
		header := fmt.Sprintf("RPA-3.0 0x%016x 0x%016x\n", 42+len(payload), key)
		var fileBuf bytes.Buffer
		fileBuf.WriteString(header)
		dataOffset := uint64(fileBuf.Len())
		fileBuf.Write(payload)
		indexOffset := fileBuf.Len()
		// Re-format header with exact indexOffset
		header = fmt.Sprintf("RPA-3.0 0x%016x 0x%016x\n", indexOffset, key)
		fileBuf.Reset()
		fileBuf.WriteString(header)
		dataOffset = uint64(fileBuf.Len())
		fileBuf.Write(payload)

		// Build protocol-2 pickle with LONG1 encoding unsigned uint64 > MaxInt64
		var p bytes.Buffer
		p.Write([]byte{0x80, 0x02, '}', '(', 0x8c, 0x05})
		p.WriteString("a.txt")
		p.Write([]byte{']', '('})
		writeUint64Long1 := func(u uint64) {
			// 9-byte little-endian two's complement with 0x00 sign byte so it's positive uint64
			var le [9]byte
			for i := 0; i < 8; i++ {
				le[i] = byte(u >> (8 * i))
			}
			le[8] = 0x00
			p.Write([]byte{0x8a, 9})
			p.Write(le[:])
		}
		writeUint64Long1(dataOffset ^ key)
		writeUint64Long1(uint64(len(payload)) ^ key)
		p.Write([]byte{0x86, 'e', 'u', '.'})

		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write(p.Bytes())
		_ = zw.Close()
		fileBuf.Write(zbuf.Bytes())

		if err := os.WriteFile(rpaPath, fileBuf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
		if err := Extract(rpaPath, outDir); err != nil {
			t.Fatalf("Extract failed on 64-bit MSB key: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(outDir, "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("got %q, want %q", got, payload)
		}
	})

	t.Run("proto0_string_escapes_and_raw_unicode_escape", func(t *testing.T) {
		got, err := unquotePickleString(`'\000\a\b\f\v\001\x41'`)
		if err != nil {
			t.Fatal(err)
		}
		want := []byte{0x00, 0x07, 0x08, 0x0c, 0x0b, 0x01, 'A'}
		if !bytes.Equal(got, want) {
			t.Fatalf("unquotePickleString got %x, want %x", got, want)
		}

		cases := map[string]string{
			`\u0041`:      "A",
			`\\u0041`:     `\\u0041`,
			`\\\u0041`:    `\\A`,
			`\\\\u0041`:   `\\\\u0041`,
			`\U0001F600`:  "😀",
			`\\U0001F600`: `\\U0001F600`,
		}
		for in, wantStr := range cases {
			s, err := decodeRawUnicodeEscape([]byte(in), len(in))
			if err != nil {
				t.Fatalf("decodeRawUnicodeEscape(%q) err: %v", in, err)
			}
			if s != wantStr {
				t.Fatalf("decodeRawUnicodeEscape(%q) = %q, want %q", in, s, wantStr)
			}
		}
	})

	t.Run("dict_bomb_blocked_fast", func(t *testing.T) {
		var p bytes.Buffer
		p.WriteByte(']')
		p.WriteByte('(')
		for i := 0; i < 5000; i++ {
			p.WriteByte('}')
		}
		p.Write([]byte{'e', '.'})
		if _, err := unpickleData(p.Bytes()); err == nil {
			t.Fatal("expected dict bomb to be rejected")
		}
	})

	t.Run("memo_aliased_chunk_bomb_blocked", func(t *testing.T) {
		tmp := t.TempDir()
		rpaPath := filepath.Join(tmp, "memo.rpa")
		outDir := filepath.Join(tmp, "out")
		// Build a 1000-element chunk list, memoize it at slot 0, reference from 1200 keys -> 1.2M > MaxTotalChunks
		var p bytes.Buffer
		p.Write([]byte{0x80, 0x02, '}', '('})
		// First key builds the 1000-element list and memoizes it
		p.Write([]byte{0x8c, 0x02, 'k', '0', ']', '('})
		for i := 0; i < 1000; i++ {
			p.Write([]byte{'K', 0, 'K', 0, 0x86})
		}
		p.Write([]byte{'e', 'q', 0})
		for i := 1; i < 1200; i++ {
			k := fmt.Sprintf("k%d", i)
			p.Write([]byte{0x8c, byte(len(k))})
			p.WriteString(k)
			p.Write([]byte{'h', 0})
		}
		p.Write([]byte{'u', '.'})

		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write(p.Bytes())
		_ = zw.Close()

		header := fmt.Sprintf("RPA-2.0 %016x\n", 25)
		var fileBuf bytes.Buffer
		fileBuf.WriteString(header)
		fileBuf.Write(zbuf.Bytes())
		if err := os.WriteFile(rpaPath, fileBuf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
		if err := Extract(rpaPath, outDir); err == nil {
			t.Fatal("expected memo-aliased chunk bomb to be rejected")
		}
	})

	t.Run("file_dir_collision_leaves_zero_files", func(t *testing.T) {
		tmp := t.TempDir()
		outDir := filepath.Join(tmp, "out")
		rpaPath := buildTestRPA(t, "RPA-2.0", 0, map[string][]byte{
			"a":       []byte("file"),
			"a/b.txt": []byte("nested"),
		}, nil)
		if err := Extract(rpaPath, outDir); err == nil {
			t.Fatal("expected file/dir collision error")
		}
		if _, err := os.Stat(outDir); !os.IsNotExist(err) {
			t.Fatalf("expected outDir not to be created on pre-flight collision failure")
		}
	})
}

func TestPentestRegressions(t *testing.T) {
	t.Run("long_10m_digits_rejected_instantly", func(t *testing.T) {
		var p bytes.Buffer
		p.WriteByte('L')
		p.Write(bytes.Repeat([]byte{'9'}, 100000))
		p.Write([]byte{'L', '\n', '.'})
		if _, err := unpickleData(p.Bytes()); err == nil {
			t.Fatal("expected giant LONG to be rejected")
		}
	})

	t.Run("codecs_encode_byte_amplification_blocked", func(t *testing.T) {
		// 1x 32 MiB string repeated 10x via _codecs.encode -> 320 MiB > 256 MiB maxPickleAllocBytes
		const strLen = 32 << 20
		var p bytes.Buffer
		p.Write([]byte{0x80, 0x02, 'c'})
		p.WriteString("_codecs\nencode\n")
		p.Write([]byte{'q', 0})
		p.Write([]byte{'X', byte(strLen & 0xff), byte((strLen >> 8) & 0xff), byte((strLen >> 16) & 0xff), byte((strLen >> 24) & 0xff)})
		p.Write(bytes.Repeat([]byte{'a'}, strLen))
		p.Write([]byte{'q', 1})
		p.Write([]byte{0x8c, 6})
		p.WriteString("latin1")
		p.Write([]byte{'q', 2, ']'})
		for i := 0; i < 10; i++ {
			p.Write([]byte{'h', 0, 'h', 1, 'h', 2, 0x86, 'R', 'a'})
		}
		p.WriteByte('.')
		if _, err := unpickleData(p.Bytes()); err == nil {
			t.Fatal("expected _codecs.encode byte amplification to be rejected")
		}
	})

	t.Run("hardlink_outside_outdir_not_overwritten", func(t *testing.T) {
		tmp := t.TempDir()
		outside := filepath.Join(tmp, "outside_secret.txt")
		if err := os.WriteFile(outside, []byte("ORIGINAL_SECRET"), 0644); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(tmp, "out")
		if err := os.MkdirAll(outDir, 0755); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(outDir, "a.txt")
		if err := os.Link(outside, linkPath); err != nil {
			t.Fatal(err)
		}
		rpaPath := buildTestRPA(t, "RPA-2.0", 0, map[string][]byte{
			"a.txt": []byte("OVERWRITTEN"),
		}, nil)
		if err := Extract(rpaPath, outDir); err != nil {
			t.Fatalf("Extract failed: %v", err)
		}
		gotOutside, err := os.ReadFile(outside)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotOutside) != "ORIGINAL_SECRET" {
			t.Fatalf("outside hardlink target was overwritten: got %q", gotOutside)
		}
		gotExtracted, err := os.ReadFile(linkPath)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotExtracted) != "OVERWRITTEN" {
			t.Fatalf("extracted file got %q, want OVERWRITTEN", gotExtracted)
		}
	})

	t.Run("duplicate_normalized_paths_rejected", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "out")
		rpaPath := buildTestRPA(t, "RPA-2.0", 0, map[string][]byte{
			"a/b.txt":  []byte("one"),
			"a//b.txt": []byte("two"),
		}, nil)
		if err := Extract(rpaPath, outDir); err == nil {
			t.Fatal("expected duplicate normalized path to be rejected")
		}
	})

	t.Run("trailing_slash_entry_rejected", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "out")
		rpaPath := buildTestRPA(t, "RPA-2.0", 0, map[string][]byte{
			"dir_as_file/": []byte("nope"),
		}, nil)
		if err := Extract(rpaPath, outDir); err == nil {
			t.Fatal("expected trailing-slash entry to be rejected")
		}
	})
}

func TestCompatRegressions(t *testing.T) {
	t.Run("latin1_non_utf8_key_decoded_while_utf8_preserved", func(t *testing.T) {
		kLatin1, err := asStringKey([]byte("caf\xe9.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if kLatin1 != "café.txt" {
			t.Fatalf("latin1 key got %q, want %q", kLatin1, "café.txt")
		}
		kUTF8, err := asStringKey([]byte("caf\xc3\xa9.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if kUTF8 != "café.txt" {
			t.Fatalf("utf8 key got %q, want %q", kUTF8, "café.txt")
		}
	})

	t.Run("proto0_int_uint64_msb_set", func(t *testing.T) {
		v, err := unpickleData([]byte("I9223372036854775873\n."))
		if err != nil {
			t.Fatalf("unpickleData failed on uint64 INT: %v", err)
		}
		u, ok := v.(uint64)
		if !ok || u != 9223372036854775873 {
			t.Fatalf("got %T(%v), want uint64(9223372036854775873)", v, v)
		}
	})

	t.Run("prefix_only_and_zero_byte_allow_offset_gt_size", func(t *testing.T) {
		tmp := t.TempDir()
		rpaPath := filepath.Join(tmp, "dummy_off.rpa")
		outDir := filepath.Join(tmp, "out")
		// Build RPA-2.0 with prefix-only ("gt.txt": [(0xdeadbeef, 4, b"ABCD")]) and 0-byte ("empty.txt": [(0xdeadbeef, 0)])
		var p bytes.Buffer
		p.Write([]byte{0x80, 0x02, '}', '('})
		p.Write([]byte{0x8c, 6})
		p.WriteString("gt.txt")
		p.Write([]byte{']', '('})
		writePickleInt(&p, 0xdeadbeef)
		writePickleInt(&p, 4)
		p.Write([]byte{'C', 4})
		p.WriteString("ABCD")
		p.Write([]byte{0x87, 'e'})
		p.Write([]byte{0x8c, 9})
		p.WriteString("empty.txt")
		p.Write([]byte{']', '('})
		writePickleInt(&p, 0xdeadbeef)
		writePickleInt(&p, 0)
		p.Write([]byte{0x86, 'e'})
		p.Write([]byte{'u', '.'})

		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write(p.Bytes())
		_ = zw.Close()

		hdr := fmt.Sprintf("RPA-2.0 %016x\n", 25)
		var buf bytes.Buffer
		buf.WriteString(hdr)
		buf.Write(zbuf.Bytes())
		if err := os.WriteFile(rpaPath, buf.Bytes(), 0644); err != nil {
			t.Fatal(err)
		}
		if err := Extract(rpaPath, outDir); err != nil {
			t.Fatalf("Extract failed on prefix-only/0-byte dummy offset: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(outDir, "gt.txt"))
		if err != nil || string(got) != "ABCD" {
			t.Fatalf("gt.txt got %q (err=%v), want ABCD", got, err)
		}
		empty, err := os.ReadFile(filepath.Join(outDir, "empty.txt"))
		if err != nil || len(empty) != 0 {
			t.Fatalf("empty.txt got %d bytes (err=%v), want 0", len(empty), err)
		}
	})
}

func TestPickleBoundedScalarLineAndUnicodeExpansion(t *testing.T) {
	// Huge INT line must fail immediately without copying the line.
	hugeInt := make([]byte, 0, 1024*1024+4)
	hugeInt = append(hugeInt, 'I')
	hugeInt = append(hugeInt, bytes.Repeat([]byte{'9'}, 1024*1024)...)
	hugeInt = append(hugeInt, '\n', '.')
	if _, err := unpickleData(hugeInt); err == nil || !strings.Contains(err.Error(), "exceeds maximum length") {
		t.Fatalf("expected pickle line length error for huge INT, got %v", err)
	}

	// 150 MiB of 0x80 bytes in UNICODE ('V') expands to 300 MiB UTF-8 (> 256 MiB cap) and must fail before decoding.
	hugeV := make([]byte, 0, 150*1024*1024+4)
	hugeV = append(hugeV, 'V')
	hugeV = append(hugeV, bytes.Repeat([]byte{0x80}, 150*1024*1024)...)
	hugeV = append(hugeV, '\n', '.')
	if _, err := unpickleData(hugeV); err == nil || !strings.Contains(err.Error(), "allocation limit exceeded") {
		t.Fatalf("expected allocation limit error for expanding UNICODE, got %v", err)
	}
}

func TestHardeningRegressions(t *testing.T) {
	t.Run("rpa32_three_field_and_alt1", func(t *testing.T) {
		// 3-field RPA-3.2 (unrpa format)
		dir := t.TempDir()
		rpa32Path := filepath.Join(dir, "three.rpa")
		key := uint64(0x1337beef)
		payload := []byte("hello 3-field 3.2")
		hdrPlace := fmt.Sprintf("RPA-3.2 %016x %08x\n", 0, key)
		var buf bytes.Buffer
		buf.WriteString(hdrPlace)
		ofs := int64(buf.Len())
		buf.Write(payload)
		idxOfs := buf.Len()
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write(encodeSimplePickle(map[string][]Chunk{
			"a.txt": {{Offset: int64(uint64(ofs) ^ key), Length: int64(uint64(len(payload)) ^ key)}},
		}))
		_ = zw.Close()
		buf.Write(zbuf.Bytes())
		raw := buf.Bytes()
		copy(raw[:len(hdrPlace)], fmt.Sprintf("RPA-3.2 %016x %08x\n", idxOfs, key))
		if err := os.WriteFile(rpa32Path, raw, 0644); err != nil {
			t.Fatal(err)
		}
		out32 := filepath.Join(dir, "out32")
		if err := Extract(rpa32Path, out32); err != nil {
			t.Fatalf("Extract 3-field RPA-3.2 failed: %v", err)
		}
		got, err := os.ReadFile(filepath.Join(out32, "a.txt"))
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("RPA-3.2 mismatch: got %q err=%v", got, err)
		}

		// ALT-1.0 format
		altPath := filepath.Join(dir, "alt.rpa")
		rawKey := uint64(0x12345678)
		effKey := rawKey ^ alt1ExtraKey
		altPlace := fmt.Sprintf("ALT-1.0 %08x %016x\n", rawKey, 0)
		var abuf bytes.Buffer
		abuf.WriteString(altPlace)
		aOfs := int64(abuf.Len())
		abuf.Write([]byte("hello alt"))
		aIdxOfs := abuf.Len()
		var az bytes.Buffer
		azw := zlib.NewWriter(&az)
		_, _ = azw.Write(encodeSimplePickle(map[string][]Chunk{
			"alt.txt": {{Offset: int64(uint64(aOfs) ^ effKey), Length: int64(uint64(9) ^ effKey)}},
		}))
		_ = azw.Close()
		abuf.Write(az.Bytes())
		araw := abuf.Bytes()
		copy(araw[:len(altPlace)], fmt.Sprintf("ALT-1.0 %08x %016x\n", rawKey, aIdxOfs))
		if err := os.WriteFile(altPath, araw, 0644); err != nil {
			t.Fatal(err)
		}
		outAlt := filepath.Join(dir, "outalt")
		if err := Extract(altPath, outAlt); err != nil {
			t.Fatalf("Extract ALT-1.0 failed: %v", err)
		}
		gotAlt, err := os.ReadFile(filepath.Join(outAlt, "alt.txt"))
		if err != nil || string(gotAlt) != "hello alt" {
			t.Fatalf("ALT-1.0 mismatch: got %q err=%v", gotAlt, err)
		}
	})

	t.Run("self_overwrite_and_protected_path_blocked", func(t *testing.T) {
		rpaPath := buildTestRPA(t, "RPA-3.0", 0x42424242, map[string][]byte{
			"test.rpa": []byte("CORRUPTED"),
		}, nil)
		orig, _ := os.ReadFile(rpaPath)
		err := Extract(rpaPath, filepath.Dir(rpaPath))
		if err == nil || !strings.Contains(err.Error(), "protected archive") {
			t.Fatalf("expected protected archive error, got %v", err)
		}
		after, _ := os.ReadFile(rpaPath)
		if !bytes.Equal(orig, after) {
			t.Fatal("source archive was modified despite self-overwrite guard")
		}
	})

	t.Run("control_chars_and_list_validation", func(t *testing.T) {
		ansiPath := buildTestRPA(t, "RPA-3.0", 0x42424242, map[string][]byte{
			"\x1b[31mevil\x1b[0m.txt": []byte("x"),
		}, nil)
		if _, err := List(ansiPath); err == nil {
			t.Fatal("expected List to reject ANSI control character filename")
		}
		if err := Extract(ansiPath, t.TempDir()); err == nil {
			t.Fatal("expected Extract to reject ANSI control character filename")
		}

		travPath := buildTestRPA(t, "RPA-3.0", 0x42424242, map[string][]byte{
			"../../etc/passwd": []byte("x"),
		}, nil)
		if _, err := List(travPath); err == nil {
			t.Fatal("expected List to reject path traversal")
		}
	})

	t.Run("unicode_nfc_nfd_collision_rejected", func(t *testing.T) {
		rpaPath := buildTestRPA(t, "RPA-3.0", 0x42424242, map[string][]byte{
			"caf\u00e9.txt":  []byte("nfc"),
			"cafe\u0301.txt": []byte("nfd"),
		}, nil)
		if err := Extract(rpaPath, t.TempDir()); err == nil {
			t.Fatal("expected NFC/NFD collision error")
		}
	})

	t.Run("header_without_newline_rejected", func(t *testing.T) {
		dir := t.TempDir()
		p := filepath.Join(dir, "nonl.rpa")
		var zbuf bytes.Buffer
		zw := zlib.NewWriter(&zbuf)
		_, _ = zw.Write(encodeSimplePickle(map[string][]Chunk{
			"a.txt": {{Offset: 1100, Length: 2}},
		}))
		_ = zw.Close()
		prefix := fmt.Sprintf("RPA-2.0 %016x", 1102)
		raw := append([]byte(prefix), bytes.Repeat([]byte{' '}, 1100-len(prefix))...)
		raw = append(raw, []byte("hi")...)
		raw = append(raw, zbuf.Bytes()...)
		if err := os.WriteFile(p, raw, 0644); err != nil {
			t.Fatal(err)
		}
		if err := Extract(p, filepath.Join(dir, "out")); err == nil {
			t.Fatal("expected header missing newline error")
		}
	})
}

func TestSkipExistingPreservesLooseFilesAndArchivePriority(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Pre-existing loose file must win over archives when SkipExisting is true.
	loosePath := filepath.Join(outDir, "loose.txt")
	if err := os.WriteFile(loosePath, []byte("loose-wins"), 0644); err != nil {
		t.Fatal(err)
	}

	// High-priority archive (z.rpa) and low-priority archive (a.rpa) share shared.txt.
	zRPA := buildTestRPA(t, "RPA-3.0", 0x12345678, map[string][]byte{
		"loose.txt":  []byte("from-z"),
		"shared.txt": []byte("z-wins"),
	}, nil)
	aRPA := buildTestRPA(t, "RPA-3.0", 0x87654321, map[string][]byte{
		"shared.txt": []byte("a-loses"),
		"only_a.txt": []byte("from-a"),
	}, nil)

	opts := ExtractOptions{SkipExisting: true}
	if err := ExtractWithOptions(zRPA, outDir, opts); err != nil {
		t.Fatalf("extract z.rpa: %v", err)
	}
	if err := ExtractWithOptions(aRPA, outDir, opts); err != nil {
		t.Fatalf("extract a.rpa: %v", err)
	}

	gotLoose, _ := os.ReadFile(loosePath)
	if string(gotLoose) != "loose-wins" {
		t.Fatalf("loose.txt = %q, want %q", string(gotLoose), "loose-wins")
	}
	gotShared, _ := os.ReadFile(filepath.Join(outDir, "shared.txt"))
	if string(gotShared) != "z-wins" {
		t.Fatalf("shared.txt = %q, want %q", string(gotShared), "z-wins")
	}
	gotOnlyA, _ := os.ReadFile(filepath.Join(outDir, "only_a.txt"))
	if string(gotOnlyA) != "from-a" {
		t.Fatalf("only_a.txt = %q, want %q", string(gotOnlyA), "from-a")
	}

	// With SkipExisting: false (--force), archive overwrites loose.txt.
	if err := ExtractWithOptions(zRPA, outDir, ExtractOptions{SkipExisting: false}); err != nil {
		t.Fatalf("force extract z.rpa: %v", err)
	}
	gotLooseForce, _ := os.ReadFile(loosePath)
	if string(gotLooseForce) != "from-z" {
		t.Fatalf("force loose.txt = %q, want %q", string(gotLooseForce), "from-z")
	}
}
