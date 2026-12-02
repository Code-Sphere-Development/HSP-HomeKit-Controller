package main

import (
	"crypto/hkdf"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
)

// hkdfKey derives a 32 byte key (HKDF-SHA-512).
func hkdfKey(secret []byte, salt, info string) ([]byte, error) {
	return hkdf.Key(sha512.New, secret, []byte(salt), info, 32)
}

// pairNonce is the nonce of a pairing message: four zero bytes and the
// 8 byte message name ("PS-Msg05" ...).
func pairNonce(name string) []byte {
	n := make([]byte, 12)
	copy(n[4:], name)
	return n
}

func seal(key, nonce, plain, aad []byte) ([]byte, error) {
	a, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return a.Seal(nil, nonce, plain, aad), nil
}

func open(key, nonce, data, aad []byte) ([]byte, error) {
	a, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return a.Open(nil, nonce, data, aad)
}

const (
	frameMax = 1024 // plain bytes per encrypted frame
	tagLen   = chacha20poly1305.Overhead
)

// secureStream is the encrypted transport of a verified HAP session: frames
// of at most 1024 bytes, each a 2 byte little-endian length (also the
// additional authenticated data), the ciphertext and a 16 byte tag. The nonce
// is four zero bytes and a 64 bit little-endian counter per direction.
type secureStream struct {
	rw       io.ReadWriter
	rKey     []byte
	wKey     []byte
	rCount   uint64
	wCount   uint64
	rest     []byte // decrypted bytes not read yet
	maxFrame int
}

func newSecureStream(rw io.ReadWriter, readKey, writeKey []byte) *secureStream {
	return &secureStream{rw: rw, rKey: readKey, wKey: writeKey, maxFrame: frameMax}
}

func counterNonce(c uint64) []byte {
	n := make([]byte, 12)
	binary.LittleEndian.PutUint64(n[4:], c)
	return n
}

// Read returns decrypted bytes, reading one frame when none are left.
func (s *secureStream) Read(p []byte) (int, error) {
	for len(s.rest) == 0 {
		var hdr [2]byte
		if _, err := io.ReadFull(s.rw, hdr[:]); err != nil {
			return 0, err
		}
		n := int(binary.LittleEndian.Uint16(hdr[:]))
		if n > frameMax {
			return 0, errors.New("encrypted frame too long")
		}
		buf := make([]byte, n+tagLen)
		if _, err := io.ReadFull(s.rw, buf); err != nil {
			return 0, err
		}
		plain, err := open(s.rKey, counterNonce(s.rCount), buf, hdr[:])
		if err != nil {
			return 0, errors.New("encrypted frame rejected")
		}
		s.rCount++
		s.rest = plain
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

// Write encrypts p in frames and writes each frame with one call.
func (s *secureStream) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := min(len(p), s.maxFrame)
		var hdr [2]byte
		binary.LittleEndian.PutUint16(hdr[:], uint16(n))
		ct, err := seal(s.wKey, counterNonce(s.wCount), p[:n], hdr[:])
		if err != nil {
			return total, err
		}
		s.wCount++
		if _, err := s.rw.Write(append(hdr[:], ct...)); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}
