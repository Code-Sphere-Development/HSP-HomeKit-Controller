package main

import (
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"errors"
	"math/big"
)

// SRP-6a as the HomeKit Accessory Protocol uses it: the 3072-bit group of
// RFC 5054, generator 5, hash SHA-512, user name "Pair-Setup", the setup code
// as password. Only the client side is needed here (the test accessory has
// its own server half).

const srpUser = "Pair-Setup"

// srpN3072 is the 3072-bit prime of RFC 5054 appendix A.
const srpN3072 = "FFFFFFFFFFFFFFFFC90FDAA22168C234C4C6628B80DC1CD1" +
	"29024E088A67CC74020BBEA63B139B22514A08798E3404DD" +
	"EF9519B3CD3A431B302B0A6DF25F14374FE1356D6D51C245" +
	"E485B576625E7EC6F44C42E9A637ED6B0BFF5CB6F406B7ED" +
	"EE386BFB5A899FA5AE9F24117C4B1FE649286651ECE45B3D" +
	"C2007CB8A163BF0598DA48361C55D39A69163FA8FD24CF5F" +
	"83655D23DCA3AD961C62F356208552BB9ED529077096966D" +
	"670C354E4ABC9804F1746C08CA18217C32905E462E36CE3B" +
	"E39E772C180E86039B2783A2EC07A28FB5C55DF06F4C52C9" +
	"DE2BCBF6955817183995497CEA956AE515D2261898FA0510" +
	"15728E5A8AAAC42DAD33170D04507A33A85521ABDF1CBA64" +
	"ECFB850458DBEF0A8AEA71575D060C7DB3970F85A6E1E4C7" +
	"ABF5AE8CDB0933D71E8C94E04A25619DCEE3D2261AD2EE6B" +
	"F12FFA06D98A0864D87602733EC86A64521F2B18177B200C" +
	"BBE117577A615D6C770988C0BAD946E208E24FA074E5AB31" +
	"43DB5BFCE0FD108E4B82D120A93AD2CAFFFFFFFFFFFFFFFF"

var (
	srpN   = mustBig(srpN3072)
	srpG   = big.NewInt(5)
	srpLen = (srpN.BitLen() + 7) / 8 // 384
)

func mustBig(hex string) *big.Int {
	n, ok := new(big.Int).SetString(hex, 16)
	if !ok {
		panic("bad constant")
	}
	return n
}

func sha512Sum(parts ...[]byte) []byte {
	h := sha512.New()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// pad left-pads b with zeros to the length of N.
func srpPad(b []byte) []byte {
	if len(b) >= srpLen {
		return b
	}
	return append(make([]byte, srpLen-len(b)), b...)
}

// srpClient is the controller half of one pair-setup.
type srpClient struct {
	a, bigA *big.Int
	k       []byte // session key H(S), after process
	m1, m2  []byte
	bigAb   []byte
}

var errSRP = errors.New("srp: invalid value from the accessory")

func newSRPClient() (*srpClient, error) {
	buf := make([]byte, 64)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	a := new(big.Int).SetBytes(buf)
	bigA := new(big.Int).Exp(srpG, a, srpN)
	return &srpClient{a: a, bigA: bigA, bigAb: bigA.Bytes()}, nil
}

// publicKey is A in its minimal big-endian form.
func (c *srpClient) publicKey() []byte { return c.bigAb }

// process computes the proof M1 from the accessory's public key B and salt
// for the setup code (format "XXX-XX-XXX") and the session key.
func (c *srpClient) process(code string, salt, bBytes []byte) (m1 []byte, err error) {
	bigB := new(big.Int).SetBytes(bBytes)
	if new(big.Int).Mod(bigB, srpN).Sign() == 0 {
		return nil, errSRP
	}
	u := new(big.Int).SetBytes(sha512Sum(srpPad(c.bigAb), srpPad(bigB.Bytes())))
	if u.Sign() == 0 {
		return nil, errSRP
	}
	k := new(big.Int).SetBytes(sha512Sum(srpN.Bytes(), srpPad(srpG.Bytes())))
	x := new(big.Int).SetBytes(sha512Sum(salt, sha512Sum([]byte(srpUser+":"+code))))
	gx := new(big.Int).Exp(srpG, x, srpN)
	// S = (B - k*g^x) ^ (a + u*x) mod N
	base := new(big.Int).Sub(bigB, new(big.Int).Mul(k, gx))
	base.Mod(base, srpN)
	exp := new(big.Int).Add(c.a, new(big.Int).Mul(u, x))
	s := new(big.Int).Exp(base, exp, srpN)
	c.k = sha512Sum(s.Bytes())

	hn := sha512Sum(srpN.Bytes())
	hg := sha512Sum(srpG.Bytes())
	for i := range hn {
		hn[i] ^= hg[i]
	}
	c.m1 = sha512Sum(hn, sha512Sum([]byte(srpUser)), salt, c.bigAb, bigB.Bytes(), c.k)
	c.m2 = sha512Sum(c.bigAb, c.m1, c.k)
	return c.m1, nil
}

// verify checks the accessory's proof M2.
func (c *srpClient) verify(m2 []byte) bool {
	return len(c.m2) > 0 && subtle.ConstantTimeCompare(c.m2, m2) == 1
}

// sessionKey is K = H(S).
func (c *srpClient) sessionKey() []byte { return c.k }
