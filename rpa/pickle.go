package rpa

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxPickleStack      = 4096
	maxPickleMemo       = 1_000_000
	maxPickleItems      = 500_000
	maxPickleObjects    = 4_000_000
	maxPickleDicts      = 1024
	maxPickleAllocBytes = 256 << 20 // 256 MiB total materialized bytes inside pickle VM
	maxPickleLongDigits = 32        // Any 64-bit integer has at most 20 decimal digits (+ sign/L)
)

type pickleMark struct{}

type codecsEncodeFn struct{}

type bytesCtorFn struct{}

// unpickleData decodes a restricted data-only Python pickle stream (protocols 0-5).
// It guarantees forward progress on every opcode and rejects arbitrary GLOBAL/REDUCE
// callables (allowing only the safe _codecs.encode helper emitted by Python 3 for
// protocol-2 bytes objects).
func unpickleData(data []byte) (any, error) {
	if len(data) == 0 {
		return nil, errors.New("empty pickle stream")
	}

	vm := &pickleVM{
		data: data,
		memo: make(map[int]any),
	}
	return vm.run()
}

type pickleVM struct {
	data       []byte
	pos        int
	stack      []any
	memo       map[int]any
	objects    int
	dicts      int
	allocBytes int64
}

func (vm *pickleVM) chargeBytes(n int64) error {
	if n <= 0 {
		return nil
	}
	if vm.allocBytes > maxPickleAllocBytes-n {
		return fmt.Errorf("pickle byte allocation limit exceeded (%d bytes)", maxPickleAllocBytes)
	}
	vm.allocBytes += n
	return nil
}

func (vm *pickleVM) chargeObjects(n int) error {
	if n <= 0 {
		return nil
	}
	if vm.objects > maxPickleObjects-n {
		return errors.New("pickle object allocation limit exceeded")
	}
	vm.objects += n
	return nil
}

func (vm *pickleVM) chargeDict() error {
	if vm.dicts >= maxPickleDicts {
		return errors.New("pickle dict limit exceeded")
	}
	vm.dicts++
	return vm.chargeObjects(1)
}

func (vm *pickleVM) push(v any) error {
	if len(vm.stack) >= maxPickleStack {
		return errors.New("pickle stack overflow")
	}
	vm.stack = append(vm.stack, v)
	return nil
}

func (vm *pickleVM) pop() (any, error) {
	if len(vm.stack) == 0 {
		return nil, errors.New("pickle stack underflow")
	}
	v := vm.stack[len(vm.stack)-1]
	vm.stack = vm.stack[:len(vm.stack)-1]
	return v, nil
}

func (vm *pickleVM) top() (any, error) {
	if len(vm.stack) == 0 {
		return nil, errors.New("pickle stack empty")
	}
	return vm.stack[len(vm.stack)-1], nil
}

func (vm *pickleVM) popMark() ([]any, error) {
	for i := len(vm.stack) - 1; i >= 0; i-- {
		if _, ok := vm.stack[i].(pickleMark); ok {
			items := make([]any, len(vm.stack)-i-1)
			copy(items, vm.stack[i+1:])
			vm.stack = vm.stack[:i]
			return items, nil
		}
	}
	return nil, errors.New("pickle mark not found on stack")
}

func (vm *pickleVM) readByte() (byte, error) {
	if vm.pos >= len(vm.data) {
		return 0, errors.New("unexpected end of pickle stream")
	}
	b := vm.data[vm.pos]
	vm.pos++
	return b, nil
}

func (vm *pickleVM) readN(n int) ([]byte, error) {
	if n < 0 || n > len(vm.data)-vm.pos {
		return nil, fmt.Errorf("pickle truncated: need %d bytes, have %d", n, len(vm.data)-vm.pos)
	}
	out := vm.data[vm.pos : vm.pos+n]
	vm.pos += n
	return out, nil
}

func (vm *pickleVM) readLineSlice() ([]byte, error) {
	idx := bytes.IndexByte(vm.data[vm.pos:], '\n')
	if idx < 0 {
		return nil, errors.New("unterminated line in pickle stream")
	}
	raw := vm.data[vm.pos : vm.pos+idx]
	if len(raw) > 0 && raw[len(raw)-1] == '\r' {
		raw = raw[:len(raw)-1]
	}
	vm.pos += idx + 1
	return raw, nil
}

func (vm *pickleVM) readLineMax(maxBytes int) (string, error) {
	rem := vm.data[vm.pos:]
	searchLen := maxBytes + 2 // allow optional '\r' before '\n'
	if searchLen < len(rem) {
		rem = rem[:searchLen]
	}
	idx := bytes.IndexByte(rem, '\n')
	if idx < 0 {
		if len(vm.data)-vm.pos > maxBytes {
			return "", fmt.Errorf("pickle line exceeds maximum length (%d bytes)", maxBytes)
		}
		return "", errors.New("unterminated line in pickle stream")
	}
	raw := vm.data[vm.pos : vm.pos+idx]
	if len(raw) > 0 && raw[len(raw)-1] == '\r' {
		raw = raw[:len(raw)-1]
	}
	if len(raw) > maxBytes {
		return "", fmt.Errorf("pickle line exceeds maximum length (%d bytes)", maxBytes)
	}
	vm.pos += idx + 1
	return string(raw), nil
}

func (vm *pickleVM) setMemo(idx int, v any) error {
	if idx < 0 {
		return fmt.Errorf("negative pickle memo index %d", idx)
	}
	if _, exists := vm.memo[idx]; !exists && len(vm.memo) >= maxPickleMemo {
		return errors.New("pickle memo limit exceeded")
	}
	vm.memo[idx] = v
	return nil
}

func (vm *pickleVM) run() (any, error) {
	for vm.pos < len(vm.data) {
		op, err := vm.readByte()
		if err != nil {
			return nil, err
		}

		switch op {
		case '.': // STOP
			return vm.pop()

		case 0x80: // PROTO
			proto, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			if proto > 5 {
				return nil, fmt.Errorf("unsupported pickle protocol %d", proto)
			}

		case 0x95: // FRAME (8-byte frame length hint; bytes follow inline)
			if _, err := vm.readN(8); err != nil {
				return nil, err
			}

		case '(': // MARK
			if err := vm.push(pickleMark{}); err != nil {
				return nil, err
			}

		case '0': // POP
			if _, err := vm.pop(); err != nil {
				return nil, err
			}

		case '1': // POP_MARK
			if _, err := vm.popMark(); err != nil {
				return nil, err
			}

		case '2': // DUP
			v, err := vm.top()
			if err != nil {
				return nil, err
			}
			if err := vm.push(v); err != nil {
				return nil, err
			}

		case 'N': // NONE
			if err := vm.push(nil); err != nil {
				return nil, err
			}

		case 0x88: // NEWTRUE
			if err := vm.push(true); err != nil {
				return nil, err
			}

		case 0x89: // NEWFALSE
			if err := vm.push(false); err != nil {
				return nil, err
			}

		case 'I': // INT (decimal text, or 00/01 for bool)
			line, err := vm.readLineMax(64)
			if err != nil {
				return nil, err
			}
			switch line {
			case "00":
				err = vm.push(false)
			case "01":
				err = vm.push(true)
			default:
				n, parseErr := strconv.ParseInt(line, 10, 64)
				if parseErr != nil {
					if errors.Is(parseErr, strconv.ErrRange) && !strings.HasPrefix(line, "-") {
						u, uErr := strconv.ParseUint(line, 10, 64)
						if uErr == nil {
							err = vm.push(u)
							break
						}
					}
					return nil, fmt.Errorf("invalid pickle INT %q: %w", line, parseErr)
				}
				err = vm.push(n)
			}
			if err != nil {
				return nil, err
			}

		case 'J': // BININT (4-byte signed LE)
			b, err := vm.readN(4)
			if err != nil {
				return nil, err
			}
			if err := vm.push(int64(int32(binary.LittleEndian.Uint32(b)))); err != nil {
				return nil, err
			}

		case 'K': // BININT1 (1-byte unsigned)
			b, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			if err := vm.push(int64(b)); err != nil {
				return nil, err
			}

		case 'M': // BININT2 (2-byte unsigned LE)
			b, err := vm.readN(2)
			if err != nil {
				return nil, err
			}
			if err := vm.push(int64(binary.LittleEndian.Uint16(b))); err != nil {
				return nil, err
			}

		case 'L': // LONG (decimal text with optional trailing L)
			line, err := vm.readLineMax(64)
			if err != nil {
				return nil, err
			}
			line = strings.TrimSuffix(line, "L")
			if len(line) > maxPickleLongDigits {
				return nil, fmt.Errorf("pickle LONG exceeds maximum length (%d digits)", maxPickleLongDigits)
			}
			n, ok := new(big.Int).SetString(line, 10)
			if !ok {
				return nil, fmt.Errorf("invalid pickle LONG %q", line)
			}
			var val any
			switch {
			case n.IsInt64():
				val = n.Int64()
			case n.IsUint64():
				val = n.Uint64()
			default:
				return nil, fmt.Errorf("pickle LONG out of 64-bit range: %s", line)
			}
			if err := vm.push(val); err != nil {
				return nil, err
			}

		case 0x8a: // LONG1
			sz, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			val, err := decodeTwosComplementLE(raw)
			if err != nil {
				return nil, err
			}
			if err := vm.push(val); err != nil {
				return nil, err
			}

		case 0x8b: // LONG4
			lb, err := vm.readN(4)
			if err != nil {
				return nil, err
			}
			sz := int(int32(binary.LittleEndian.Uint32(lb)))
			if sz < 0 || sz > 16 {
				return nil, fmt.Errorf("invalid pickle LONG4 size %d", sz)
			}
			raw, err := vm.readN(sz)
			if err != nil {
				return nil, err
			}
			val, err := decodeTwosComplementLE(raw)
			if err != nil {
				return nil, err
			}
			if err := vm.push(val); err != nil {
				return nil, err
			}

		case 'S': // STRING (Python-quoted text)
			raw, err := vm.readLineSlice()
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			unq, err := unquotePickleString(string(raw))
			if err != nil {
				return nil, err
			}
			if err := vm.push(unq); err != nil {
				return nil, err
			}

		case 'T': // BINSTRING (4-byte signed LE length + raw bytes)
			lb, err := vm.readN(4)
			if err != nil {
				return nil, err
			}
			sz := int(int32(binary.LittleEndian.Uint32(lb)))
			raw, err := vm.readN(sz)
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			cp := append([]byte(nil), raw...)
			if err := vm.push(cp); err != nil {
				return nil, err
			}

		case 'U': // SHORT_BINSTRING (1-byte length + raw bytes)
			sz, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			cp := append([]byte(nil), raw...)
			if err := vm.push(cp); err != nil {
				return nil, err
			}

		case 'V': // UNICODE (raw-unicode-escape line)
			raw, err := vm.readLineSlice()
			if err != nil {
				return nil, err
			}
			// Raw bytes >= 0x80 expand to 2-byte UTF-8 runes in decodeRawUnicodeEscape.
			extra := 0
			for _, b := range raw {
				if b >= 0x80 {
					extra++
				}
			}
			if err := vm.chargeBytes(int64(len(raw)) + int64(extra)); err != nil {
				return nil, err
			}
			decoded, err := decodeRawUnicodeEscape(raw, len(raw)+extra)
			if err != nil {
				return nil, err
			}
			if err := vm.push(decoded); err != nil {
				return nil, err
			}

		case 'X': // BINUNICODE (4-byte unsigned LE length + UTF-8)
			lb, err := vm.readN(4)
			if err != nil {
				return nil, err
			}
			sz := binary.LittleEndian.Uint32(lb)
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			if err := vm.push(string(raw)); err != nil {
				return nil, err
			}

		case 0x8c: // SHORT_BINUNICODE (1-byte length + UTF-8)
			sz, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			if err := vm.push(string(raw)); err != nil {
				return nil, err
			}

		case 0x8d: // BINUNICODE8 (8-byte unsigned LE length + UTF-8)
			lb, err := vm.readN(8)
			if err != nil {
				return nil, err
			}
			sz := binary.LittleEndian.Uint64(lb)
			if sz > uint64(len(vm.data)-vm.pos) {
				return nil, fmt.Errorf("pickle BINUNICODE8 length %d exceeds remaining data", sz)
			}
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			if err := vm.push(string(raw)); err != nil {
				return nil, err
			}

		case 'B': // BINBYTES (4-byte unsigned LE length)
			lb, err := vm.readN(4)
			if err != nil {
				return nil, err
			}
			sz := binary.LittleEndian.Uint32(lb)
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			cp := append([]byte(nil), raw...)
			if err := vm.push(cp); err != nil {
				return nil, err
			}

		case 'C': // SHORT_BINBYTES (1-byte length)
			sz, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			cp := append([]byte(nil), raw...)
			if err := vm.push(cp); err != nil {
				return nil, err
			}

		case 0x8e, 0x96: // BINBYTES8, BYTEARRAY8 (8-byte unsigned LE length)
			lb, err := vm.readN(8)
			if err != nil {
				return nil, err
			}
			sz := binary.LittleEndian.Uint64(lb)
			if sz > uint64(len(vm.data)-vm.pos) {
				return nil, fmt.Errorf("pickle BINBYTES8 length %d exceeds remaining data", sz)
			}
			raw, err := vm.readN(int(sz))
			if err != nil {
				return nil, err
			}
			if err := vm.chargeBytes(int64(len(raw))); err != nil {
				return nil, err
			}
			cp := append([]byte(nil), raw...)
			if err := vm.push(cp); err != nil {
				return nil, err
			}

		case ']': // EMPTY_LIST
			if err := vm.chargeObjects(1); err != nil {
				return nil, err
			}
			if err := vm.push(&[]any{}); err != nil {
				return nil, err
			}

		case 'l': // LIST
			items, err := vm.popMark()
			if err != nil {
				return nil, err
			}
			if err := vm.chargeObjects(1 + len(items)); err != nil {
				return nil, err
			}
			if err := vm.push(&items); err != nil {
				return nil, err
			}

		case 'a': // APPEND
			val, err := vm.pop()
			if err != nil {
				return nil, err
			}
			target, err := vm.top()
			if err != nil {
				return nil, err
			}
			listPtr, ok := target.(*[]any)
			if !ok {
				return nil, errors.New("pickle APPEND target is not a list")
			}
			if len(*listPtr) >= maxPickleItems {
				return nil, errors.New("pickle list item limit exceeded")
			}
			if err := vm.chargeObjects(1); err != nil {
				return nil, err
			}
			*listPtr = append(*listPtr, val)

		case 'e': // APPENDS
			items, err := vm.popMark()
			if err != nil {
				return nil, err
			}
			target, err := vm.top()
			if err != nil {
				return nil, err
			}
			listPtr, ok := target.(*[]any)
			if !ok {
				return nil, errors.New("pickle APPENDS target is not a list")
			}
			if len(*listPtr)+len(items) > maxPickleItems {
				return nil, errors.New("pickle list item limit exceeded")
			}
			if err := vm.chargeObjects(len(items)); err != nil {
				return nil, err
			}
			*listPtr = append(*listPtr, items...)

		case ')': // EMPTY_TUPLE
			if err := vm.chargeObjects(1); err != nil {
				return nil, err
			}
			if err := vm.push([]any{}); err != nil {
				return nil, err
			}

		case 't': // TUPLE
			items, err := vm.popMark()
			if err != nil {
				return nil, err
			}
			if err := vm.chargeObjects(1 + len(items)); err != nil {
				return nil, err
			}
			if err := vm.push(items); err != nil {
				return nil, err
			}

		case 0x85: // TUPLE1
			if err := vm.chargeObjects(1); err != nil {
				return nil, err
			}
			a, err := vm.pop()
			if err != nil {
				return nil, err
			}
			if err := vm.push([]any{a}); err != nil {
				return nil, err
			}

		case 0x86: // TUPLE2
			if err := vm.chargeObjects(1); err != nil {
				return nil, err
			}
			b, err := vm.pop()
			if err != nil {
				return nil, err
			}
			a, err := vm.pop()
			if err != nil {
				return nil, err
			}
			if err := vm.push([]any{a, b}); err != nil {
				return nil, err
			}

		case 0x87: // TUPLE3
			if err := vm.chargeObjects(1); err != nil {
				return nil, err
			}
			c, err := vm.pop()
			if err != nil {
				return nil, err
			}
			b, err := vm.pop()
			if err != nil {
				return nil, err
			}
			a, err := vm.pop()
			if err != nil {
				return nil, err
			}
			if err := vm.push([]any{a, b, c}); err != nil {
				return nil, err
			}

		case '}': // EMPTY_DICT
			if err := vm.chargeDict(); err != nil {
				return nil, err
			}
			if err := vm.push(map[string]any{}); err != nil {
				return nil, err
			}

		case 'd': // DICT
			items, err := vm.popMark()
			if err != nil {
				return nil, err
			}
			if len(items)%2 != 0 {
				return nil, errors.New("pickle DICT has odd number of elements")
			}
			if err := vm.chargeDict(); err != nil {
				return nil, err
			}
			if err := vm.chargeObjects(len(items) / 2); err != nil {
				return nil, err
			}
			m := make(map[string]any, len(items)/2)
			for i := 0; i < len(items); i += 2 {
				k, err := asStringKey(items[i])
				if err != nil {
					return nil, err
				}
				m[k] = items[i+1]
			}
			if err := vm.push(m); err != nil {
				return nil, err
			}

		case 's': // SETITEM
			val, err := vm.pop()
			if err != nil {
				return nil, err
			}
			keyRaw, err := vm.pop()
			if err != nil {
				return nil, err
			}
			target, err := vm.top()
			if err != nil {
				return nil, err
			}
			m, ok := target.(map[string]any)
			if !ok {
				return nil, errors.New("pickle SETITEM target is not a dict")
			}
			if len(m) >= maxPickleItems {
				return nil, errors.New("pickle dict item limit exceeded")
			}
			if err := vm.chargeObjects(1); err != nil {
				return nil, err
			}
			k, err := asStringKey(keyRaw)
			if err != nil {
				return nil, err
			}
			m[k] = val

		case 'u': // SETITEMS
			items, err := vm.popMark()
			if err != nil {
				return nil, err
			}
			if len(items)%2 != 0 {
				return nil, errors.New("pickle SETITEMS has odd number of elements")
			}
			target, err := vm.top()
			if err != nil {
				return nil, err
			}
			m, ok := target.(map[string]any)
			if !ok {
				return nil, errors.New("pickle SETITEMS target is not a dict")
			}
			if len(m)+len(items)/2 > maxPickleItems {
				return nil, errors.New("pickle dict item limit exceeded")
			}
			if err := vm.chargeObjects(len(items) / 2); err != nil {
				return nil, err
			}
			for i := 0; i < len(items); i += 2 {
				k, err := asStringKey(items[i])
				if err != nil {
					return nil, err
				}
				m[k] = items[i+1]
			}

		case 'p': // PUT
			line, err := vm.readLineMax(64)
			if err != nil {
				return nil, err
			}
			idx, err := strconv.Atoi(line)
			if err != nil {
				return nil, fmt.Errorf("invalid pickle PUT index %q: %w", line, err)
			}
			v, err := vm.top()
			if err != nil {
				return nil, err
			}
			if err := vm.setMemo(idx, v); err != nil {
				return nil, err
			}

		case 'q': // BINPUT
			idx, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			v, err := vm.top()
			if err != nil {
				return nil, err
			}
			if err := vm.setMemo(int(idx), v); err != nil {
				return nil, err
			}

		case 'r': // LONG_BINPUT
			lb, err := vm.readN(4)
			if err != nil {
				return nil, err
			}
			idx := int(binary.LittleEndian.Uint32(lb))
			v, err := vm.top()
			if err != nil {
				return nil, err
			}
			if err := vm.setMemo(idx, v); err != nil {
				return nil, err
			}

		case 0x94: // MEMOIZE
			v, err := vm.top()
			if err != nil {
				return nil, err
			}
			if err := vm.setMemo(len(vm.memo), v); err != nil {
				return nil, err
			}

		case 'g': // GET
			line, err := vm.readLineMax(64)
			if err != nil {
				return nil, err
			}
			idx, err := strconv.Atoi(line)
			if err != nil {
				return nil, fmt.Errorf("invalid pickle GET index %q: %w", line, err)
			}
			v, ok := vm.memo[idx]
			if !ok {
				return nil, fmt.Errorf("pickle memo index %d not found", idx)
			}
			if err := vm.push(v); err != nil {
				return nil, err
			}

		case 'h': // BINGET
			idx, err := vm.readByte()
			if err != nil {
				return nil, err
			}
			v, ok := vm.memo[int(idx)]
			if !ok {
				return nil, fmt.Errorf("pickle memo index %d not found", idx)
			}
			if err := vm.push(v); err != nil {
				return nil, err
			}

		case 'j': // LONG_BINGET
			lb, err := vm.readN(4)
			if err != nil {
				return nil, err
			}
			idx := int(binary.LittleEndian.Uint32(lb))
			v, ok := vm.memo[idx]
			if !ok {
				return nil, fmt.Errorf("pickle memo index %d not found", idx)
			}
			if err := vm.push(v); err != nil {
				return nil, err
			}

		case 'c': // GLOBAL (strictly allowlist _codecs.encode for Python 3 protocol-2 bytes)
			mod, err := vm.readLineMax(256)
			if err != nil {
				return nil, err
			}
			name, err := vm.readLineMax(256)
			if err != nil {
				return nil, err
			}
			if (mod == "_codecs" || mod == "codecs") && name == "encode" {
				if err := vm.push(codecsEncodeFn{}); err != nil {
					return nil, err
				}
			} else if (mod == "__builtin__" || mod == "builtins") && name == "bytes" {
				if err := vm.push(bytesCtorFn{}); err != nil {
					return nil, err
				}
			} else {
				return nil, fmt.Errorf("disallowed pickle GLOBAL %s.%s", mod, name)
			}

		case 0x93: // STACK_GLOBAL
			nameRaw, err := vm.pop()
			if err != nil {
				return nil, err
			}
			modRaw, err := vm.pop()
			if err != nil {
				return nil, err
			}
			mod, err := asStringKey(modRaw)
			if err != nil {
				return nil, fmt.Errorf("invalid STACK_GLOBAL module: %w", err)
			}
			name, err := asStringKey(nameRaw)
			if err != nil {
				return nil, fmt.Errorf("invalid STACK_GLOBAL name: %w", err)
			}
			if (mod == "_codecs" || mod == "codecs") && name == "encode" {
				if err := vm.push(codecsEncodeFn{}); err != nil {
					return nil, err
				}
			} else if (mod == "__builtin__" || mod == "builtins") && name == "bytes" {
				if err := vm.push(bytesCtorFn{}); err != nil {
					return nil, err
				}
			} else {
				return nil, fmt.Errorf("disallowed pickle STACK_GLOBAL %s.%s", mod, name)
			}

		case 'R': // REDUCE (only allowed for codecsEncodeFn)
			argsRaw, err := vm.pop()
			if err != nil {
				return nil, err
			}
			fnRaw, err := vm.pop()
			if err != nil {
				return nil, err
			}
			args, ok := argsRaw.([]any)
			if !ok {
				return nil, errors.New("invalid arguments to pickle REDUCE")
			}
			switch fnRaw.(type) {
			case codecsEncodeFn:
				if len(args) != 2 {
					return nil, errors.New("invalid arguments to _codecs.encode")
				}
				strVal, err := asStringKey(args[0])
				if err != nil {
					return nil, err
				}
				encVal, err := asStringKey(args[1])
				if err != nil {
					return nil, err
				}
				if err := vm.chargeBytes(int64(len(strVal))); err != nil {
					return nil, err
				}
				encoded, err := encodeStringBytes(strVal, encVal)
				if err != nil {
					return nil, err
				}
				if err := vm.push(encoded); err != nil {
					return nil, err
				}
			case bytesCtorFn:
				if len(args) == 0 {
					if err := vm.push([]byte{}); err != nil {
						return nil, err
					}
				} else if len(args) == 2 {
					strVal, err := asStringKey(args[0])
					if err != nil {
						return nil, err
					}
					encVal, err := asStringKey(args[1])
					if err != nil {
						return nil, err
					}
					if err := vm.chargeBytes(int64(len(strVal))); err != nil {
						return nil, err
					}
					encoded, err := encodeStringBytes(strVal, encVal)
					if err != nil {
						return nil, err
					}
					if err := vm.push(encoded); err != nil {
						return nil, err
					}
				} else {
					return nil, errors.New("unsupported arguments to builtins.bytes")
				}
			default:
				return nil, errors.New("disallowed pickle REDUCE target")
			}

		default:
			return nil, fmt.Errorf("unsupported or disallowed pickle opcode 0x%02x at offset %d", op, vm.pos-1)
		}
	}

	return nil, errors.New("pickle stream ended without STOP opcode")
}

func asStringKey(v any) (string, error) {
	switch s := v.(type) {
	case string:
		return s, nil
	case []byte:
		if utf8.Valid(s) {
			return string(s), nil
		}
		// Fall back to latin1 decoding for Python 2 byte-string keys (S/T/U)
		var b strings.Builder
		b.Grow(len(s) * 2)
		for _, c := range s {
			b.WriteRune(rune(c))
		}
		return b.String(), nil
	default:
		return "", fmt.Errorf("expected string key in pickle, got %T", v)
	}
}

func encodeStringBytes(s, encoding string) ([]byte, error) {
	switch strings.ToLower(encoding) {
	case "latin1", "latin-1", "iso-8859-1":
		out := make([]byte, 0, len(s))
		for _, r := range s {
			if r > 0xFF {
				return nil, fmt.Errorf("rune U+%04X out of latin1 range", r)
			}
			out = append(out, byte(r))
		}
		return out, nil
	case "utf-8", "utf8":
		return []byte(s), nil
	default:
		return nil, fmt.Errorf("unsupported _codecs.encode encoding %q", encoding)
	}
}

func decodeTwosComplementLE(raw []byte) (any, error) {
	if len(raw) == 0 {
		return int64(0), nil
	}
	// Convert little-endian two's complement to big.Int
	be := make([]byte, len(raw))
	for i := range raw {
		be[len(raw)-1-i] = raw[i]
	}
	n := new(big.Int).SetBytes(be)
	if raw[len(raw)-1]&0x80 != 0 {
		sub := new(big.Int).Lsh(big.NewInt(1), uint(len(raw)*8))
		n.Sub(n, sub)
	}
	if n.IsInt64() {
		return n.Int64(), nil
	}
	if n.IsUint64() {
		return n.Uint64(), nil
	}
	return nil, errors.New("pickle integer out of 64-bit range")
}

func unquotePickleString(line string) ([]byte, error) {
	if len(line) < 2 {
		return nil, fmt.Errorf("invalid pickle STRING %q", line)
	}
	q := line[0]
	if (q != '\'' && q != '"') || line[len(line)-1] != q {
		return nil, fmt.Errorf("invalid pickle STRING quotes %q", line)
	}
	body := line[1 : len(line)-1]
	var out bytes.Buffer
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			out.WriteByte(body[i])
			continue
		}
		if i+1 >= len(body) {
			return nil, errors.New("trailing backslash in pickle STRING")
		}
		i++
		switch body[i] {
		case '\\', '\'', '"':
			out.WriteByte(body[i])
		case 'a':
			out.WriteByte('\a')
		case 'b':
			out.WriteByte('\b')
		case 'f':
			out.WriteByte('\f')
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case 'v':
			out.WriteByte('\v')
		case '0', '1', '2', '3', '4', '5', '6', '7':
			val := int(body[i] - '0')
			for digits := 1; digits < 3 && i+1 < len(body) && body[i+1] >= '0' && body[i+1] <= '7'; digits++ {
				i++
				val = val*8 + int(body[i]-'0')
			}
			out.WriteByte(byte(val))
		case 'x':
			if i+2 >= len(body) {
				return nil, errors.New("truncated \\x escape in pickle STRING")
			}
			v, err := strconv.ParseUint(body[i+1:i+3], 16, 8)
			if err != nil {
				return nil, err
			}
			out.WriteByte(byte(v))
			i += 2
		default:
			// Python preserves unknown escape sequences as backslash + char
			out.WriteByte('\\')
			out.WriteByte(body[i])
		}
	}
	return out.Bytes(), nil
}

func decodeRawUnicodeEscape(line []byte, growHint int) (string, error) {
	var out strings.Builder
	out.Grow(growHint)
	for i := 0; i < len(line); i++ {
		if line[i] != '\\' {
			out.WriteRune(rune(line[i]))
			continue
		}
		// Count consecutive backslashes; Python raw-unicode-escape only decodes
		// \uXXXX / \UXXXXXXXX when preceded by an odd number of backslashes.
		bs := 0
		for i+bs < len(line) && line[i+bs] == '\\' {
			bs++
		}
		next := i + bs
		if bs%2 == 1 && next < len(line) {
			switch line[next] {
			case 'u':
				if next+4 < len(line) {
					if v, err := strconv.ParseUint(string(line[next+1:next+5]), 16, 32); err == nil {
						for k := 0; k < bs-1; k++ {
							out.WriteByte('\\')
						}
						out.WriteRune(rune(v))
						i = next + 4
						continue
					}
				}
			case 'U':
				if next+8 < len(line) {
					if v, err := strconv.ParseUint(string(line[next+1:next+9]), 16, 32); err == nil {
						for k := 0; k < bs-1; k++ {
							out.WriteByte('\\')
						}
						out.WriteRune(rune(v))
						i = next + 8
						continue
					}
				}
			}
		}
		for k := 0; k < bs; k++ {
			out.WriteByte('\\')
		}
		i = next - 1
	}
	return out.String(), nil
}
