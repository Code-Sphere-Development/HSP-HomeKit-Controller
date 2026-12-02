package main

import (
	"errors"
	"sort"
)

// TLV8 types used by the HomeKit Accessory Protocol pairing.
const (
	tlvMethod        byte = 0
	tlvIdentifier    byte = 1
	tlvSalt          byte = 2
	tlvPublicKey     byte = 3
	tlvProof         byte = 4
	tlvEncryptedData byte = 5
	tlvState         byte = 6
	tlvError         byte = 7
	tlvRetryDelay    byte = 8
	tlvCertificate   byte = 9
	tlvSignature     byte = 10
	tlvPermissions   byte = 11
	tlvSeparator     byte = 0xff
)

// Pairing methods (tlvMethod).
const (
	methodPairSetup     byte = 0
	methodRemovePairing byte = 4
)

// Pairing error codes (tlvError).
const (
	errUnknown        byte = 1
	errAuthentication byte = 2
	errBackoff        byte = 3
	errMaxPeers       byte = 4
	errMaxTries       byte = 5
	errUnavailable    byte = 6
	errBusy           byte = 7
)

// tlvItem is one type/value pair in the order of the wire format.
type tlvItem struct {
	Type  byte
	Value []byte
}

// encodeTLV writes items in the given order; values longer than 255 bytes
// are split into fragments of the same type.
func encodeTLV(items ...tlvItem) []byte {
	var out []byte
	for _, it := range items {
		v := it.Value
		if len(v) == 0 {
			out = append(out, it.Type, 0)
			continue
		}
		for len(v) > 0 {
			n := min(len(v), 255)
			out = append(out, it.Type, byte(n))
			out = append(out, v[:n]...)
			v = v[n:]
		}
	}
	return out
}

// tlvMap is a decoded TLV8 message (the first occurrence of a type, with its
// fragments joined).
type tlvMap map[byte][]byte

var errTLV = errors.New("malformed TLV8 data")

// decodeTLV parses a TLV8 message. Consecutive items of the same type are
// fragments of one value; separators end a value. Repeated types later in the
// message are ignored (the first wins), which is what pairing needs.
func decodeTLV(b []byte) (tlvMap, error) {
	m := tlvMap{}
	var last int = -1
	for i := 0; i < len(b); {
		if i+2 > len(b) {
			return nil, errTLV
		}
		t, n := b[i], int(b[i+1])
		i += 2
		if i+n > len(b) {
			return nil, errTLV
		}
		v := b[i : i+n]
		i += n
		if t == tlvSeparator {
			last = -1
			continue
		}
		if last == int(t) {
			m[t] = append(m[t], v...)
			continue
		}
		last = int(t)
		if _, dup := m[t]; dup {
			continue
		}
		m[t] = append([]byte(nil), v...)
	}
	return m, nil
}

// sortedKeys is for tests and diagnostics.
func (m tlvMap) sortedKeys() []byte {
	var ks []byte
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i] < ks[j] })
	return ks
}
