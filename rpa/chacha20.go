package rpa

import (
	"encoding/binary"
	"errors"
	"math/bits"
)

const (
	chacha20KeySize   = 32
	chacha20NonceSize = 12
	chacha20BlockSize = 64
)

func chacha20QuarterRound(s *[16]uint32, a, b, c, d int) {
	s[a] += s[b]
	s[d] = bits.RotateLeft32(s[d]^s[a], 16)
	s[c] += s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], 12)
	s[a] += s[b]
	s[d] = bits.RotateLeft32(s[d]^s[a], 8)
	s[c] += s[d]
	s[b] = bits.RotateLeft32(s[b]^s[c], 7)
}

func chacha20Block(key, nonce []byte, counter uint32, out *[chacha20BlockSize]byte) {
	var initState [16]uint32
	initState[0] = 0x61707865
	initState[1] = 0x3320646e
	initState[2] = 0x79622d32
	initState[3] = 0x6b206574
	for i := 0; i < 8; i++ {
		initState[4+i] = binary.LittleEndian.Uint32(key[i*4 : i*4+4])
	}
	initState[12] = counter
	initState[13] = binary.LittleEndian.Uint32(nonce[0:4])
	initState[14] = binary.LittleEndian.Uint32(nonce[4:8])
	initState[15] = binary.LittleEndian.Uint32(nonce[8:12])

	state := initState
	for i := 0; i < 10; i++ {
		chacha20QuarterRound(&state, 0, 4, 8, 12)
		chacha20QuarterRound(&state, 1, 5, 9, 13)
		chacha20QuarterRound(&state, 2, 6, 10, 14)
		chacha20QuarterRound(&state, 3, 7, 11, 15)
		chacha20QuarterRound(&state, 0, 5, 10, 15)
		chacha20QuarterRound(&state, 1, 6, 11, 12)
		chacha20QuarterRound(&state, 2, 7, 8, 13)
		chacha20QuarterRound(&state, 3, 4, 9, 14)
	}
	for i := 0; i < 16; i++ {
		binary.LittleEndian.PutUint32(out[i*4:i*4+4], state[i]+initState[i])
	}
}

// chacha20XOR encrypts or decrypts src into dst using RFC 8439 ChaCha20.
// dst and src must have the same length (and may alias).
func chacha20XOR(dst, src, key, nonce []byte, counter uint32) error {
	if len(key) != chacha20KeySize {
		return errors.New("ChaCha20 key must be 32 bytes")
	}
	if len(nonce) != chacha20NonceSize {
		return errors.New("ChaCha20 nonce must be 12 bytes")
	}
	if len(dst) != len(src) {
		return errors.New("ChaCha20 destination and source lengths differ")
	}
	if len(src) > 0 {
		blocks := uint64(len(src)-1)/chacha20BlockSize + 1
		if uint64(counter)+blocks > 1<<32 {
			return errors.New("ChaCha20 block counter overflow")
		}
	}
	var block [chacha20BlockSize]byte
	for off := 0; off < len(src); off += chacha20BlockSize {
		chacha20Block(key, nonce, counter, &block)
		n := len(src) - off
		if n > chacha20BlockSize {
			n = chacha20BlockSize
		}
		for i := 0; i < n; i++ {
			dst[off+i] = src[off+i] ^ block[i]
		}
		counter++
	}
	return nil
}
