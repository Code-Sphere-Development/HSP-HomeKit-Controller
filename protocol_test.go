package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestTLVRoundTripAndFragments(t *testing.T) {
	long := bytes.Repeat([]byte{7}, 700)
	enc := encodeTLV(tlvItem{tlvState, []byte{3}}, tlvItem{tlvPublicKey, long}, tlvItem{tlvProof, nil})
	m, err := decodeTLV(enc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m[tlvPublicKey], long) || m[tlvState][0] != 3 {
		t.Fatalf("decoded %v", m.sortedKeys())
	}
	if _, ok := m[tlvProof]; !ok {
		t.Error("empty value lost")
	}
	for _, bad := range [][]byte{{1}, {1, 5, 0}} {
		if _, err := decodeTLV(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestShortUUID(t *testing.T) {
	for in, want := range map[string]string{
		"43": "43", "00000043-0000-1000-8000-0026bb765291": "43",
		"00000121-0000-1000-8000-0026BB765291": "121", "ABCD0001-1111-2222-3333-444455556666": "ABCD0001-1111-2222-3333-444455556666", "08": "8",
	} {
		if got := shortUUID(in); got != want {
			t.Errorf("shortUUID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeCode(t *testing.T) {
	for in, want := range map[string]string{"12345678": "123-45-678", "123-45-678": "123-45-678", " 123 45 678 ": "123-45-678"} {
		if got, ok := normalizeCode(in); !ok || got != want {
			t.Errorf("%q -> %q %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "1234567", "123456789", "abcdefgh", "123-45-67x"} {
		if _, ok := normalizeCode(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func pairWith(t *testing.T, a *fakeAccessory, code string) (*pairingKeys, error) {
	t.Helper()
	h, p := a.addr()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := dialHAP(ctx, h, p)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.pairSetup(ctx, code)
}

func TestPairSetupAndVerify(t *testing.T) {
	a := newFakeAccessory(t, "123-45-678", lampDB())
	keys, err := pairWith(t, a, "123-45-678")
	if err != nil {
		t.Fatal(err)
	}
	if keys.AccessoryID != a.id || a.pairedCount() != 1 {
		t.Fatalf("keys %+v paired %d", keys, a.pairedCount())
	}
	h, p := a.addr()
	ctx := context.Background()
	c, err := dialHAP(ctx, h, p)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.pairVerify(ctx, keys); err != nil {
		t.Fatal(err)
	}
	raw, err := c.getAccessories(ctx) // answer is larger than one 200 byte frame
	if err != nil || len(raw) < 400 {
		t.Fatalf("accessories: %d bytes, %v", len(raw), err)
	}
	vals, err := c.readChars(ctx, []charRef{{1, 11}, {1, 12}})
	if err != nil || len(vals) != 2 || vals[1].Value != float64(40) {
		t.Fatalf("read: %+v %v", vals, err)
	}
}

func TestPairSetupWrongCode(t *testing.T) {
	a := newFakeAccessory(t, "123-45-678", lampDB())
	_, err := pairWith(t, a, "111-22-333")
	if err == nil || !strings.Contains(err.Error(), "wrong_code") {
		t.Fatalf("err = %v", err)
	}
	if a.pairedCount() != 0 {
		t.Error("paired with a wrong code")
	}
}

func TestPairSetupAccessoryErrors(t *testing.T) {
	for b, want := range map[byte]string{errBusy: "busy", errMaxTries: "max_tries", errUnavailable: "already_paired", errMaxPeers: "max_peers"} {
		a := newFakeAccessory(t, "123-45-678", lampDB())
		a.setupErr = b
		if _, err := pairWith(t, a, "123-45-678"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %d: %v, want %s", b, err, want)
		}
	}
}

func TestPairVerifyRejectsUnknownController(t *testing.T) {
	a := newFakeAccessory(t, "123-45-678", lampDB())
	keys, err := pairWith(t, a, "123-45-678")
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.paired = map[string]ed25519PK{}
	a.mu.Unlock()
	h, p := a.addr()
	c, _ := dialHAP(context.Background(), h, p)
	defer c.Close()
	if err := c.pairVerify(context.Background(), keys); err == nil {
		t.Fatal("verify succeeded without a pairing")
	}
}

func TestPairVerifyChecksAccessoryIdentity(t *testing.T) {
	a := newFakeAccessory(t, "123-45-678", lampDB())
	keys, _ := pairWith(t, a, "123-45-678")
	keys.AccessoryID = "00:00:00:00:00:00"
	h, p := a.addr()
	c, _ := dialHAP(context.Background(), h, p)
	defer c.Close()
	if err := c.pairVerify(context.Background(), keys); err == nil {
		t.Fatal("a different accessory identity was accepted")
	}
}

func TestSecureStreamTamper(t *testing.T) {
	var buf bytes.Buffer
	w := newSecureStream(&buf, make([]byte, 32), bytes.Repeat([]byte{1}, 32))
	if _, err := w.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	raw[3] ^= 1
	r := newSecureStream(bytes.NewBuffer(raw), bytes.Repeat([]byte{1}, 32), nil)
	if _, err := r.Read(make([]byte, 10)); err == nil {
		t.Error("tampered frame accepted")
	}
}

func TestReadMsgChunkedAndEvent(t *testing.T) {
	in := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n2\r\nde\r\n0\r\n\r\nEVENT/1.0 200 OK\r\nContent-Length: 2\r\n\r\n{}"
	br := newBufReader(in)
	m, err := readMsg(br)
	if err != nil || string(m.body) != "abcde" || m.event {
		t.Fatalf("%+v %v", m, err)
	}
	m, err = readMsg(br)
	if err != nil || !m.event || string(m.body) != "{}" {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := readMsg(newBufReader("GARBAGE\r\n\r\n")); err == nil {
		t.Error("garbage accepted")
	}
	if _, err := readMsg(newBufReader("HTTP/1.1 200 OK\r\nContent-Length: 99999999\r\n\r\n")); err == nil {
		t.Error("huge body accepted")
	}
}
