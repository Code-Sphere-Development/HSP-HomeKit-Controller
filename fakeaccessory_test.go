package main

import (
	"bufio"
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAccessory is a HAP accessory on a loopback port with the accessory half
// of pair-setup (SRP server), pair-verify and the encrypted HTTP session. It
// is written from the specification independently of the controller code
// paths where that is possible, but it shares the SRP group and the HKDF
// strings: it proves the controller is consistent with itself, not that real
// accessories accept it.
type fakeAccessory struct {
	t    *testing.T
	ln   net.Listener
	code string
	id   string
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey

	mu       sync.Mutex
	paired   map[string]ed25519.PublicKey
	db       []map[string]any // accessories
	vals     map[charRef]any
	conns    map[*fakeConn]bool
	requests []string // "METHOD path" log of encrypted requests
	setupErr byte     // answer M2 with this pairing error
	dropAll  bool     // close new connections at once
	writeErr int      // HAP status answered to value writes (0: success)
	noEvents bool     // refuse event subscriptions

	resStatus string   // status line answered to POST /resource ("" = 200 OK)
	resBody   []byte   // body answered to POST /resource (nil = a small JPEG)
	resReqs   [][]byte // bodies of the POST /resource requests
}

type fakeConn struct {
	acc  *fakeAccessory
	c    net.Conn
	wmu  sync.Mutex
	w    io.Writer
	subs map[charRef]bool
}

func newFakeAccessory(t *testing.T, code string, db []map[string]any) *fakeAccessory {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := &fakeAccessory{t: t, ln: ln, code: code, id: "AA:BB:CC:11:22:33", pub: pub, priv: priv,
		paired: map[string]ed25519.PublicKey{}, db: db, vals: map[charRef]any{}, conns: map[*fakeConn]bool{}}
	a.indexValues()
	go a.serve()
	t.Cleanup(a.close)
	return a
}

func (a *fakeAccessory) indexValues() {
	for _, acc := range a.db {
		aid := int(acc["aid"].(int))
		for _, s := range acc["services"].([]map[string]any) {
			for _, c := range s["characteristics"].([]map[string]any) {
				if v, ok := c["value"]; ok {
					a.vals[charRef{aid, c["iid"].(int)}] = v
				}
			}
		}
	}
}

func (a *fakeAccessory) addr() (string, int) {
	h, p, _ := net.SplitHostPort(a.ln.Addr().String())
	n, _ := strconv.Atoi(p)
	return h, n
}

func (a *fakeAccessory) close() {
	_ = a.ln.Close()
	a.mu.Lock()
	for c := range a.conns {
		_ = c.c.Close()
	}
	a.mu.Unlock()
}

// dropConnections closes every open connection (the accessory restarts).
func (a *fakeAccessory) dropConnections() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for c := range a.conns {
		_ = c.c.Close()
	}
}

func (a *fakeAccessory) pairedCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.paired)
}

func (a *fakeAccessory) requestLog() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.requests...)
}

func (a *fakeAccessory) value(aid, iid int) any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.vals[charRef{aid, iid}]
}

// setValue changes a value like the accessory itself and notifies subscribers.
func (a *fakeAccessory) setValue(aid, iid int, v any) {
	a.mu.Lock()
	a.vals[charRef{aid, iid}] = v
	conns := make([]*fakeConn, 0, len(a.conns))
	for c := range a.conns {
		conns = append(conns, c)
	}
	a.mu.Unlock()
	for _, c := range conns {
		c.notify(charRef{aid, iid}, v)
	}
}

// fire sends an event notification with a value that is not stored (buttons).
func (a *fakeAccessory) fire(aid, iid int, v any) {
	a.mu.Lock()
	conns := make([]*fakeConn, 0, len(a.conns))
	for c := range a.conns {
		conns = append(conns, c)
	}
	a.mu.Unlock()
	for _, c := range conns {
		c.notify(charRef{aid, iid}, v)
	}
}

func (c *fakeConn) notify(r charRef, v any) {
	c.acc.mu.Lock()
	sub := c.subs[r]
	c.acc.mu.Unlock()
	if !sub {
		return
	}
	body, _ := json.Marshal(map[string]any{"characteristics": []map[string]any{{"aid": r.AID, "iid": r.IID, "value": v}}})
	c.send(fmt.Sprintf("EVENT/1.0 200 OK\r\nContent-Type: application/hap+json\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
}

func (c *fakeConn) send(s string) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, _ = c.w.Write([]byte(s))
}

func (a *fakeAccessory) serve() {
	for {
		c, err := a.ln.Accept()
		if err != nil {
			return
		}
		a.mu.Lock()
		drop := a.dropAll
		a.mu.Unlock()
		if drop {
			c.Close()
			continue
		}
		go a.handle(c)
	}
}

type fakeReq struct {
	method, path string
	body         []byte
}

func readFakeReq(br *bufio.Reader) (*fakeReq, error) {
	line, err := readLine(br)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(line, " ")
	if len(parts) < 3 {
		return nil, fmt.Errorf("bad request line %q", line)
	}
	n := 0
	for {
		l, err := readLine(br)
		if err != nil {
			return nil, err
		}
		if l == "" {
			break
		}
		if k, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(k, "content-length") {
			n, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(br, body); err != nil {
		return nil, err
	}
	return &fakeReq{parts[0], parts[1], body}, nil
}

func tlvReply(w io.Writer, status string, items ...tlvItem) {
	body := encodeTLV(items...)
	fmt.Fprintf(w, "HTTP/1.1 %s\r\nContent-Type: application/pairing+tlv8\r\nContent-Length: %d\r\n\r\n", status, len(body))
	_, _ = w.Write(body)
}

func (a *fakeAccessory) handle(raw net.Conn) {
	fc := &fakeConn{acc: a, c: raw, w: raw, subs: map[charRef]bool{}}
	a.mu.Lock()
	a.conns[fc] = true
	a.mu.Unlock()
	defer func() {
		raw.Close()
		a.mu.Lock()
		delete(a.conns, fc)
		a.mu.Unlock()
	}()
	br := bufio.NewReader(raw)
	var srv *srpServer
	var verify struct {
		sessionKey []byte
		shared     []byte
		accPub     []byte
		ctrlPub    []byte
	}
	var secure bool
	for {
		req, err := readFakeReq(br)
		if err != nil {
			return
		}
		switch {
		case req.path == "/pair-setup":
			t, _ := decodeTLV(req.body)
			switch t[tlvState][0] {
			case 1:
				a.mu.Lock()
				perr := a.setupErr
				a.mu.Unlock()
				if perr != 0 {
					fc.reply(tlvBytes(tlvItem{tlvState, []byte{2}}, tlvItem{tlvError, []byte{perr}}))
					continue
				}
				srv = newSRPServer(a.code)
				fc.reply(tlvBytes(tlvItem{tlvState, []byte{2}}, tlvItem{tlvPublicKey, srv.bigB.Bytes()}, tlvItem{tlvSalt, srv.salt}))
			case 3:
				m2, ok := srv.verify(t[tlvPublicKey], t[tlvProof])
				if !ok {
					fc.reply(tlvBytes(tlvItem{tlvState, []byte{4}}, tlvItem{tlvError, []byte{errAuthentication}}))
					continue
				}
				fc.reply(tlvBytes(tlvItem{tlvState, []byte{4}}, tlvItem{tlvProof, m2}))
			case 5:
				K := srv.k
				encKey, _ := hkdfKey(K, "Pair-Setup-Encrypt-Salt", "Pair-Setup-Encrypt-Info")
				plain, err := open(encKey, pairNonce("PS-Msg05"), t[tlvEncryptedData], nil)
				if err != nil {
					a.t.Errorf("fake accessory: M5 not decryptable")
					return
				}
				sub, _ := decodeTLV(plain)
				ctrlX, _ := hkdfKey(K, "Pair-Setup-Controller-Sign-Salt", "Pair-Setup-Controller-Sign-Info")
				if !ed25519.Verify(sub[tlvPublicKey], concat(ctrlX, sub[tlvIdentifier], sub[tlvPublicKey]), sub[tlvSignature]) {
					a.t.Errorf("fake accessory: controller signature invalid")
					return
				}
				a.mu.Lock()
				a.paired[string(sub[tlvIdentifier])] = ed25519.PublicKey(sub[tlvPublicKey])
				a.mu.Unlock()
				accX, _ := hkdfKey(K, "Pair-Setup-Accessory-Sign-Salt", "Pair-Setup-Accessory-Sign-Info")
				info := concat(accX, []byte(a.id), a.pub)
				inner := encodeTLV(tlvItem{tlvIdentifier, []byte(a.id)}, tlvItem{tlvPublicKey, a.pub},
					tlvItem{tlvSignature, ed25519.Sign(a.priv, info)})
				enc, _ := seal(encKey, pairNonce("PS-Msg06"), inner, nil)
				fc.reply(tlvBytes(tlvItem{tlvState, []byte{6}}, tlvItem{tlvEncryptedData, enc}))
			}
		case req.path == "/pair-verify" && !secure:
			t, _ := decodeTLV(req.body)
			switch t[tlvState][0] {
			case 1:
				curve := ecdh.X25519()
				eph, _ := curve.GenerateKey(rand.Reader)
				cp, err := curve.NewPublicKey(t[tlvPublicKey])
				if err != nil {
					return
				}
				shared, _ := eph.ECDH(cp)
				verify.shared, verify.accPub, verify.ctrlPub = shared, eph.PublicKey().Bytes(), t[tlvPublicKey]
				verify.sessionKey, _ = hkdfKey(shared, "Pair-Verify-Encrypt-Salt", "Pair-Verify-Encrypt-Info")
				sig := ed25519.Sign(a.priv, concat(verify.accPub, []byte(a.id), verify.ctrlPub))
				enc, _ := seal(verify.sessionKey, pairNonce("PV-Msg02"),
					encodeTLV(tlvItem{tlvIdentifier, []byte(a.id)}, tlvItem{tlvSignature, sig}), nil)
				fc.reply(tlvBytes(tlvItem{tlvState, []byte{2}}, tlvItem{tlvPublicKey, verify.accPub}, tlvItem{tlvEncryptedData, enc}))
			case 3:
				plain, err := open(verify.sessionKey, pairNonce("PV-Msg03"), t[tlvEncryptedData], nil)
				if err != nil {
					fc.reply(tlvBytes(tlvItem{tlvState, []byte{4}}, tlvItem{tlvError, []byte{errAuthentication}}))
					continue
				}
				sub, _ := decodeTLV(plain)
				a.mu.Lock()
				ltpk, known := a.paired[string(sub[tlvIdentifier])]
				a.mu.Unlock()
				if !known || !ed25519.Verify(ltpk, concat(verify.ctrlPub, sub[tlvIdentifier], verify.accPub), sub[tlvSignature]) {
					fc.reply(tlvBytes(tlvItem{tlvState, []byte{4}}, tlvItem{tlvError, []byte{errAuthentication}}))
					continue
				}
				fc.reply(tlvBytes(tlvItem{tlvState, []byte{4}}))
				rk, _ := hkdfKey(verify.shared, "Control-Salt", "Control-Write-Encryption-Key") // controller writes, we read
				wk, _ := hkdfKey(verify.shared, "Control-Salt", "Control-Read-Encryption-Key")
				ss := newSecureStream(raw, rk, wk)
				// small frames on purpose: exercises the frame splitting
				ss.maxFrame = 200
				fc.w = ss
				br = bufio.NewReader(ss)
				secure = true
			}
		case secure:
			a.encrypted(fc, req)
		default:
			return
		}
	}
}

func tlvBytes(items ...tlvItem) []byte { return encodeTLV(items...) }

func (c *fakeConn) reply(body []byte) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	var b bytes.Buffer
	fmt.Fprintf(&b, "HTTP/1.1 200 OK\r\nContent-Type: application/pairing+tlv8\r\nContent-Length: %d\r\n\r\n", len(body))
	b.Write(body)
	_, _ = c.w.Write(b.Bytes())
}

func (a *fakeAccessory) encrypted(fc *fakeConn, req *fakeReq) {
	a.mu.Lock()
	a.requests = append(a.requests, req.method+" "+req.path)
	a.mu.Unlock()
	jsonReply := func(status string, body []byte) {
		fc.send(fmt.Sprintf("HTTP/1.1 %s\r\nContent-Type: application/hap+json\r\nContent-Length: %d\r\n\r\n%s", status, len(body), body))
	}
	switch {
	case req.method == "GET" && req.path == "/accessories":
		a.mu.Lock()
		// current values into the database
		db := make([]map[string]any, 0, len(a.db))
		for _, acc := range a.db {
			aid := acc["aid"].(int)
			svcs := []map[string]any{}
			for _, s := range acc["services"].([]map[string]any) {
				chars := []map[string]any{}
				for _, c := range s["characteristics"].([]map[string]any) {
					cc := map[string]any{}
					for k, v := range c {
						cc[k] = v
					}
					if v, ok := a.vals[charRef{aid, c["iid"].(int)}]; ok {
						cc["value"] = v
					}
					chars = append(chars, cc)
				}
				ss := map[string]any{"iid": s["iid"], "type": s["type"], "characteristics": chars}
				svcs = append(svcs, ss)
			}
			db = append(db, map[string]any{"aid": aid, "services": svcs})
		}
		a.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"accessories": db})
		jsonReply("200 OK", b)
	case req.method == "GET" && strings.HasPrefix(req.path, "/characteristics?id="):
		var out []map[string]any
		for _, id := range strings.Split(strings.TrimPrefix(req.path, "/characteristics?id="), ",") {
			as, is, _ := strings.Cut(id, ".")
			aid, _ := strconv.Atoi(as)
			iid, _ := strconv.Atoi(is)
			a.mu.Lock()
			v, ok := a.vals[charRef{aid, iid}]
			a.mu.Unlock()
			item := map[string]any{"aid": aid, "iid": iid}
			if ok {
				item["value"] = v
			} else {
				item["status"] = -70409
			}
			out = append(out, item)
		}
		b, _ := json.Marshal(map[string]any{"characteristics": out})
		jsonReply("200 OK", b)
	case req.method == "PUT" && req.path == "/characteristics":
		var doc struct {
			Characteristics []struct {
				AID   int   `json:"aid"`
				IID   int   `json:"iid"`
				Value any   `json:"value"`
				Ev    *bool `json:"ev"`
			} `json:"characteristics"`
		}
		if err := json.Unmarshal(req.body, &doc); err != nil {
			jsonReply("400 Bad Request", []byte(`{}`))
			return
		}
		a.mu.Lock()
		werr, noEv := a.writeErr, a.noEvents
		a.mu.Unlock()
		var failed []map[string]any
		for _, c := range doc.Characteristics {
			r := charRef{c.AID, c.IID}
			if c.Ev != nil {
				if noEv {
					failed = append(failed, map[string]any{"aid": c.AID, "iid": c.IID, "status": -70406})
					continue
				}
				a.mu.Lock()
				fc.subs[r] = *c.Ev
				a.mu.Unlock()
				continue
			}
			if werr != 0 {
				failed = append(failed, map[string]any{"aid": c.AID, "iid": c.IID, "status": werr})
				continue
			}
			a.setValue(c.AID, c.IID, c.Value)
		}
		if len(failed) > 0 {
			b, _ := json.Marshal(map[string]any{"characteristics": failed})
			jsonReply("207 Multi-Status", b)
			return
		}
		fc.send("HTTP/1.1 204 No Content\r\n\r\n")
	case req.method == "POST" && req.path == "/resource":
		a.mu.Lock()
		a.resReqs = append(a.resReqs, append([]byte(nil), req.body...))
		status, body := a.resStatus, a.resBody
		a.mu.Unlock()
		if status == "" {
			status = "200 OK"
		}
		if body == nil {
			body = []byte{0xFF, 0xD8, 0xFF, 0xE0, 'J', 'F', 'I', 'F', 0xFF, 0xD9}
		}
		fc.send(fmt.Sprintf("HTTP/1.1 %s\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n%s", status, len(body), body))
	case req.method == "POST" && req.path == "/pairings":
		t, _ := decodeTLV(req.body)
		a.mu.Lock()
		delete(a.paired, string(t[tlvIdentifier]))
		a.mu.Unlock()
		body := encodeTLV(tlvItem{tlvState, []byte{2}})
		fc.send(fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/pairing+tlv8\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
	default:
		fc.send("HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
	}
}

// srpServer is the accessory half of SRP-6a as the HAP specifies it.
type srpServer struct {
	salt []byte
	v    *big.Int
	b    *big.Int
	bigB *big.Int
	k    []byte
}

func newSRPServer(code string) *srpServer {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	x := new(big.Int).SetBytes(sha512Sum(salt, sha512Sum([]byte("Pair-Setup:"+code))))
	v := new(big.Int).Exp(srpG, x, srpN)
	bb := make([]byte, 64)
	_, _ = rand.Read(bb)
	b := new(big.Int).SetBytes(bb)
	k := new(big.Int).SetBytes(sha512Sum(srpN.Bytes(), srpPad(srpG.Bytes())))
	bigB := new(big.Int).Add(new(big.Int).Mul(k, v), new(big.Int).Exp(srpG, b, srpN))
	bigB.Mod(bigB, srpN)
	return &srpServer{salt: salt, v: v, b: b, bigB: bigB}
}

func (s *srpServer) verify(aBytes, proof []byte) ([]byte, bool) {
	bigA := new(big.Int).SetBytes(aBytes)
	u := new(big.Int).SetBytes(sha512Sum(srpPad(bigA.Bytes()), srpPad(s.bigB.Bytes())))
	S := new(big.Int).Exp(new(big.Int).Mul(bigA, new(big.Int).Exp(s.v, u, srpN)), s.b, srpN)
	s.k = sha512Sum(S.Bytes())
	hn := sha512Sum(srpN.Bytes())
	hg := sha512Sum(srpG.Bytes())
	for i := range hn {
		hn[i] ^= hg[i]
	}
	m1 := sha512Sum(hn, sha512Sum([]byte(srpUser)), s.salt, bigA.Bytes(), s.bigB.Bytes(), s.k)
	if !bytes.Equal(m1, proof) {
		return nil, false
	}
	return sha512Sum(bigA.Bytes(), m1, s.k), true
}

// --- accessory databases for tests ------------------------------------------------

func fch(iid int, typ, format string, perms []string, value any, extra map[string]any) map[string]any {
	c := map[string]any{"iid": iid, "type": typ, "format": format, "perms": perms}
	if value != nil {
		c["value"] = value
	}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

var (
	prEv   = []string{"pr", "ev"}
	prPwEv = []string{"pr", "pw", "ev"}
	pr     = []string{"pr"}
)

func fsvc(iid int, typ string, chars ...map[string]any) map[string]any {
	return map[string]any{"iid": iid, "type": typ, "characteristics": chars}
}

func finfo(name string) map[string]any {
	return fsvc(1, "3E",
		fch(2, "14", "bool", []string{"pw"}, nil, nil),
		fch(3, "20", "string", pr, "Acme", nil),
		fch(4, "21", "string", pr, "Model X", nil),
		fch(5, "23", "string", pr, name, nil),
		fch(6, "30", "string", pr, "SN-"+name, nil),
	)
}

// lampDB: one accessory (aid 1), a color-temperature and color light with an
// outlet.
func lampDB() []map[string]any {
	return []map[string]any{{"aid": 1, "services": []map[string]any{
		finfo("Stehlampe"),
		fsvc(10, "43",
			fch(11, "25", "bool", prPwEv, false, nil),
			fch(12, "8", "int", prPwEv, 40, map[string]any{"minValue": 0, "maxValue": 100}),
			fch(13, "13", "float", prPwEv, 120.0, nil),
			fch(14, "2F", "float", prPwEv, 50.0, nil),
			fch(15, "CE", "uint32", prPwEv, 250, map[string]any{"minValue": 153, "maxValue": 500}),
		),
		fsvc(20, "47",
			fch(21, "25", "bool", prPwEv, true, nil),
			fch(22, "26", "bool", prEv, true, nil),
		),
	}}}
}

// houseDB: a bridge (aid 1, nothing to show) with a thermostat, a lock with a
// battery, a window covering, a motion and a contact sensor, a button and a
// service nobody knows.
func houseDB() []map[string]any {
	return []map[string]any{
		{"aid": 1, "services": []map[string]any{finfo("Bridge"), fsvc(8, "A2", fch(9, "37", "string", pr, "1.1.0", nil))}},
		{"aid": 2, "services": []map[string]any{
			finfo("Heizung"),
			fsvc(10, "4A",
				fch(11, "11", "float", prEv, 20.5, nil),
				fch(12, "35", "float", prPwEv, 21.0, map[string]any{"minValue": 10, "maxValue": 30, "minStep": 0.5}),
				fch(13, "0F", "uint8", prEv, 1, nil),
				fch(14, "33", "uint8", prPwEv, 1, map[string]any{"valid-values": []int{0, 1, 3}}),
				fch(15, "36", "uint8", prPwEv, 0, nil),
				fch(16, "10", "float", prEv, 47.0, nil),
			),
		}},
		{"aid": 3, "services": []map[string]any{
			finfo("Haustür"),
			fsvc(10, "45", fch(11, "1D", "uint8", prEv, 1, nil), fch(12, "1E", "uint8", prPwEv, 1, nil)),
			fsvc(20, "96", fch(21, "68", "uint8", prEv, 80, nil), fch(22, "79", "uint8", prEv, 0, nil)),
		}},
		{"aid": 4, "services": []map[string]any{
			finfo("Rollo"),
			fsvc(10, "8C", fch(11, "6D", "uint8", prEv, 100, nil), fch(12, "7C", "uint8", prPwEv, 100, nil),
				fch(13, "72", "uint8", prEv, 2, nil), fch(14, "6F", "bool", []string{"pw"}, nil, nil)),
		}},
		{"aid": 5, "services": []map[string]any{
			finfo("Flur"),
			fsvc(10, "85", fch(11, "22", "bool", prEv, false, nil)),
			fsvc(20, "80", fch(21, "6A", "uint8", prEv, 0, nil)),
			fsvc(30, "89", fch(31, "73", "uint8", prEv, nil, nil), fch(32, "CB", "uint8", pr, 1, nil)),
			fsvc(40, "FFFF0001-0000-1000-8000-0026BB765291", fch(41, "FFFF0002-0000-1000-8000-0026BB765291", "float", prEv, 3.5,
				map[string]any{"unit": "lux", "description": "Mystery"})),
		}},
	}
}

// cameraDB: a camera (aid 1) with stream management, operating mode, motion
// sensor and doorbell.
func cameraDB() []map[string]any {
	return []map[string]any{{"aid": 1, "services": []map[string]any{
		finfo("Flurkamera"),
		fsvc(10, "110",
			fch(11, "B0", "uint8", prPwEv, 1, nil),
			fch(12, "120", "tlv8", prEv, "AQEA", nil),
			fch(13, "118", "tlv8", []string{"pr", "pw"}, nil, nil),
			fch(14, "117", "tlv8", []string{"pr", "pw"}, nil, nil),
		),
		fsvc(20, "21A",
			fch(21, "21B", "uint8", prPwEv, 1, nil),
			fch(22, "223", "uint8", prPwEv, 1, nil),
		),
		fsvc(30, "85", fch(31, "22", "bool", prEv, false, nil)),
		fsvc(40, "121", fch(41, "73", "uint8", prEv, nil, nil)),
	}}}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type ed25519PK = ed25519.PublicKey

func newBufReader(s string) *bufio.Reader { return bufio.NewReader(strings.NewReader(s)) }

func sprintf(f string, a ...any) string { return fmt.Sprintf(f, a...) }
