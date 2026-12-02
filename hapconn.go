package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxBody       = 4 << 20  // largest HTTP body accepted (the accessory database)
	maxHeaderLine = 8 << 10  // longest header line
	maxHeaders    = 64 << 10 // all headers together
	dialTimeout   = 5 * time.Second
	reqTimeout    = 10 * time.Second
	ctTLV         = "application/pairing+tlv8"
	ctJSON        = "application/hap+json"
)

// pairErr is a pairing failure with a code the page translates.
type pairErr struct{ Code string }

func (e *pairErr) Error() string { return "pairing: " + e.Code }

func newPairErr(code string) error { return &pairErr{Code: code} }

// tlvErrorCode maps the error TLV of an accessory to a plugin error code.
func tlvErrorCode(b []byte) string {
	if len(b) != 1 {
		return "pairing_failed"
	}
	switch b[0] {
	case errAuthentication:
		return "wrong_code"
	case errBackoff, errMaxTries:
		return "max_tries"
	case errMaxPeers:
		return "max_peers"
	case errUnavailable:
		return "already_paired"
	case errBusy:
		return "busy"
	}
	return "pairing_failed"
}

// hapMsg is one HTTP response or EVENT notification.
type hapMsg struct {
	event  bool
	status int
	header map[string]string
	body   []byte
}

// readMsg reads one message: "HTTP/1.1 <status> ..." or "EVENT/1.0 <status> ...".
func readMsg(br *bufio.Reader) (*hapMsg, error) {
	line, err := readLine(br)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 || (parts[0] != "HTTP/1.1" && parts[0] != "HTTP/1.0" && parts[0] != "EVENT/1.0") {
		return nil, errors.New("not a HAP message")
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, errors.New("bad status line")
	}
	m := &hapMsg{event: parts[0] == "EVENT/1.0", status: status, header: map[string]string{}}
	total := 0
	for {
		l, err := readLine(br)
		if err != nil {
			return nil, err
		}
		if l == "" {
			break
		}
		if total += len(l); total > maxHeaders {
			return nil, errors.New("headers too long")
		}
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			return nil, errors.New("bad header")
		}
		m.header[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	if strings.EqualFold(m.header["transfer-encoding"], "chunked") {
		m.body, err = readChunked(br)
		return m, err
	}
	if cl := m.header["content-length"]; cl != "" {
		n, err := strconv.Atoi(cl)
		if err != nil || n < 0 || n > maxBody {
			return nil, errors.New("bad content length")
		}
		m.body = make([]byte, n)
		if _, err := io.ReadFull(br, m.body); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func readLine(br *bufio.Reader) (string, error) {
	var sb strings.Builder
	for {
		b, err := br.ReadByte()
		if err != nil {
			return "", err
		}
		if b == '\n' {
			return strings.TrimSuffix(sb.String(), "\r"), nil
		}
		if sb.Len() >= maxHeaderLine {
			return "", errors.New("header line too long")
		}
		sb.WriteByte(b)
	}
}

func readChunked(br *bufio.Reader) ([]byte, error) {
	var body []byte
	for {
		l, err := readLine(br)
		if err != nil {
			return nil, err
		}
		size, err := strconv.ParseInt(strings.TrimSpace(strings.SplitN(l, ";", 2)[0]), 16, 32)
		if err != nil || size < 0 || int(size)+len(body) > maxBody {
			return nil, errors.New("bad chunk")
		}
		if size == 0 {
			for { // trailer
				t, err := readLine(br)
				if err != nil || t == "" {
					return body, err
				}
			}
		}
		chunk := make([]byte, size)
		if _, err := io.ReadFull(br, chunk); err != nil {
			return nil, err
		}
		body = append(body, chunk...)
		if _, err := readLine(br); err != nil {
			return nil, err
		}
	}
}

// charRef addresses one characteristic.
type charRef struct{ AID, IID int }

// charValue is a characteristic value in an event or a read.
type charValue struct {
	charRef
	Value  any
	Status int
}

// hapConn is one TCP connection to an accessory. Before pair-verify it works
// request by request (plainRequest); afterwards a reader goroutine splits the
// stream into responses and events.
type hapConn struct {
	conn net.Conn
	host string
	br   *bufio.Reader
	w    io.Writer

	reqMu   sync.Mutex // one request at a time
	resp    chan *hapMsg
	done    chan struct{}
	once    sync.Once
	errMu   sync.Mutex
	err     error
	onEvent func([]charValue)
}

// errNotLocal is returned for a connection target outside the local network.
var errNotLocal = errors.New("target is not on the local network")

// localOnly re-checks the address the socket really connects to (after name
// resolution), so a name that resolves to a public address (DNS rebinding)
// cannot reach beyond the home network.
func localOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || !privateHost(host) {
		return errNotLocal
	}
	return nil
}

func dialHAP(ctx context.Context, host string, port int) (*hapConn, error) {
	d := net.Dialer{Timeout: dialTimeout, Control: localOnly}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	return &hapConn{conn: conn, host: host, br: bufio.NewReader(conn), w: conn,
		resp: make(chan *hapMsg, 1), done: make(chan struct{})}, nil
}

func (c *hapConn) fail(err error) {
	c.once.Do(func() {
		c.errMu.Lock()
		c.err = err
		c.errMu.Unlock()
		close(c.done)
		_ = c.conn.Close()
	})
}

// Close ends the connection.
func (c *hapConn) Close() { c.fail(errors.New("closed")) }

func (c *hapConn) failure() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.err
}

func (c *hapConn) buildRequest(method, path, ctype string, body []byte) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\nHost: %s\r\n", method, path, c.host)
	if ctype != "" {
		fmt.Fprintf(&b, "Content-Type: %s\r\n", ctype)
	}
	if body != nil {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("\r\n")
	b.Write(body)
	return b.Bytes()
}

// plainRequest is a request/response exchange without the reader goroutine
// (pair-setup and pair-verify).
func (c *hapConn) plainRequest(ctx context.Context, method, path, ctype string, body []byte) (*hapMsg, error) {
	dl := time.Now().Add(reqTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	_ = c.conn.SetDeadline(dl)
	defer c.conn.SetDeadline(time.Time{}) //nolint:errcheck
	if _, err := c.w.Write(c.buildRequest(method, path, ctype, body)); err != nil {
		return nil, err
	}
	for {
		m, err := readMsg(c.br)
		if err != nil {
			return nil, err
		}
		if !m.event {
			return m, nil
		}
	}
}

// pairStep sends one pairing message and returns the answer's TLVs.
func (c *hapConn) pairStep(ctx context.Context, path string, state byte, wantState byte, items ...tlvItem) (tlvMap, error) {
	body := encodeTLV(append([]tlvItem{{tlvState, []byte{state}}}, items...)...)
	m, err := c.plainRequest(ctx, "POST", path, ctTLV, body)
	if err != nil {
		return nil, err
	}
	t, err := decodeTLV(m.body)
	if err != nil {
		return nil, newPairErr("pairing_failed")
	}
	if e, ok := t[tlvError]; ok {
		return nil, newPairErr(tlvErrorCode(e))
	}
	if m.status != 200 || !bytes.Equal(t[tlvState], []byte{wantState}) {
		return nil, newPairErr("pairing_failed")
	}
	return t, nil
}

// pairingKeys are the long-term keys of one pairing.
type pairingKeys struct {
	AccessoryID    string
	AccessoryLTPK  ed25519.PublicKey
	ControllerID   string
	ControllerLTSK ed25519.PrivateKey
}

func newControllerID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])), nil
}

// pairSetup runs pair-setup (M1 to M6) with the setup code "XXX-XX-XXX" and
// returns the long-term keys. The code is used only here.
func (c *hapConn) pairSetup(ctx context.Context, code string) (*pairingKeys, error) {
	m2, err := c.pairStep(ctx, "/pair-setup", 1, 2, tlvItem{tlvMethod, []byte{methodPairSetup}})
	if err != nil {
		return nil, err
	}
	salt, bKey := m2[tlvSalt], m2[tlvPublicKey]
	if len(salt) == 0 || len(bKey) == 0 {
		return nil, newPairErr("pairing_failed")
	}
	srp, err := newSRPClient()
	if err != nil {
		return nil, err
	}
	proof, err := srp.process(code, salt, bKey)
	if err != nil {
		return nil, newPairErr("pairing_failed")
	}
	m4, err := c.pairStep(ctx, "/pair-setup", 3, 4, tlvItem{tlvPublicKey, srp.publicKey()}, tlvItem{tlvProof, proof})
	if err != nil {
		return nil, err
	}
	if !srp.verify(m4[tlvProof]) {
		return nil, newPairErr("pairing_failed") // the accessory did not prove to know the code
	}
	K := srp.sessionKey()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	ctrlID, err := newControllerID()
	if err != nil {
		return nil, err
	}
	signKey, err := hkdfKey(K, "Pair-Setup-Controller-Sign-Salt", "Pair-Setup-Controller-Sign-Info")
	if err != nil {
		return nil, err
	}
	info := concat(signKey, []byte(ctrlID), pub)
	sub := encodeTLV(tlvItem{tlvIdentifier, []byte(ctrlID)}, tlvItem{tlvPublicKey, pub},
		tlvItem{tlvSignature, ed25519.Sign(priv, info)})
	encKey, err := hkdfKey(K, "Pair-Setup-Encrypt-Salt", "Pair-Setup-Encrypt-Info")
	if err != nil {
		return nil, err
	}
	enc, err := seal(encKey, pairNonce("PS-Msg05"), sub, nil)
	if err != nil {
		return nil, err
	}
	m6, err := c.pairStep(ctx, "/pair-setup", 5, 6, tlvItem{tlvEncryptedData, enc})
	if err != nil {
		return nil, err
	}
	plain, err := open(encKey, pairNonce("PS-Msg06"), m6[tlvEncryptedData], nil)
	if err != nil {
		return nil, newPairErr("pairing_failed")
	}
	st, err := decodeTLV(plain)
	if err != nil {
		return nil, newPairErr("pairing_failed")
	}
	accID, accKey, accSig := st[tlvIdentifier], st[tlvPublicKey], st[tlvSignature]
	if len(accID) == 0 || len(accKey) != ed25519.PublicKeySize || len(accSig) != ed25519.SignatureSize {
		return nil, newPairErr("pairing_failed")
	}
	accX, err := hkdfKey(K, "Pair-Setup-Accessory-Sign-Salt", "Pair-Setup-Accessory-Sign-Info")
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(accKey, concat(accX, accID, accKey), accSig) {
		return nil, newPairErr("pairing_failed")
	}
	return &pairingKeys{AccessoryID: string(accID), AccessoryLTPK: accKey, ControllerID: ctrlID, ControllerLTSK: priv}, nil
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// pairVerify runs pair-verify (M1 to M4) with the stored keys and switches
// the connection to encrypted frames; events go to onEvent.
func (c *hapConn) pairVerify(ctx context.Context, k *pairingKeys) error {
	curve := ecdh.X25519()
	eph, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	ourPub := eph.PublicKey().Bytes()
	m2, err := c.pairStep(ctx, "/pair-verify", 1, 2, tlvItem{tlvPublicKey, ourPub})
	if err != nil {
		return err
	}
	accPubBytes := m2[tlvPublicKey]
	accPub, err := curve.NewPublicKey(accPubBytes)
	if err != nil {
		return newPairErr("verify_failed")
	}
	shared, err := eph.ECDH(accPub)
	if err != nil {
		return newPairErr("verify_failed")
	}
	encKey, err := hkdfKey(shared, "Pair-Verify-Encrypt-Salt", "Pair-Verify-Encrypt-Info")
	if err != nil {
		return err
	}
	plain, err := open(encKey, pairNonce("PV-Msg02"), m2[tlvEncryptedData], nil)
	if err != nil {
		return newPairErr("verify_failed")
	}
	sub, err := decodeTLV(plain)
	if err != nil {
		return newPairErr("verify_failed")
	}
	if string(sub[tlvIdentifier]) != k.AccessoryID ||
		!ed25519.Verify(k.AccessoryLTPK, concat(accPubBytes, sub[tlvIdentifier], ourPub), sub[tlvSignature]) {
		return newPairErr("verify_failed")
	}
	sig := ed25519.Sign(k.ControllerLTSK, concat(ourPub, []byte(k.ControllerID), accPubBytes))
	enc, err := seal(encKey, pairNonce("PV-Msg03"),
		encodeTLV(tlvItem{tlvIdentifier, []byte(k.ControllerID)}, tlvItem{tlvSignature, sig}), nil)
	if err != nil {
		return err
	}
	if _, err := c.pairStep(ctx, "/pair-verify", 3, 4, tlvItem{tlvEncryptedData, enc}); err != nil {
		return err
	}
	readKey, err := hkdfKey(shared, "Control-Salt", "Control-Read-Encryption-Key")
	if err != nil {
		return err
	}
	writeKey, err := hkdfKey(shared, "Control-Salt", "Control-Write-Encryption-Key")
	if err != nil {
		return err
	}
	ss := newSecureStream(c.conn, readKey, writeKey)
	c.br, c.w = bufio.NewReader(ss), ss
	go c.readLoop()
	return nil
}

func (c *hapConn) readLoop() {
	for {
		m, err := readMsg(c.br)
		if err != nil {
			c.fail(err)
			return
		}
		if m.event {
			if c.onEvent != nil {
				if vals, err := parseCharacteristics(m.body); err == nil {
					c.onEvent(vals)
				}
			}
			continue
		}
		select {
		case c.resp <- m:
		default: // nobody waits for it
		}
	}
}

// request sends a request over the verified session and waits for the answer.
// A timeout closes the connection: the stream cannot be resynchronised.
func (c *hapConn) request(ctx context.Context, method, path, ctype string, body []byte) (*hapMsg, error) {
	c.reqMu.Lock()
	defer c.reqMu.Unlock()
	select {
	case <-c.resp: // stale answer
	default:
	}
	if err := c.failure(); err != nil {
		return nil, err
	}
	if _, err := c.w.Write(c.buildRequest(method, path, ctype, body)); err != nil {
		c.fail(err)
		return nil, err
	}
	t := time.NewTimer(reqTimeout)
	defer t.Stop()
	select {
	case m := <-c.resp:
		return m, nil
	case <-c.done:
		return nil, c.failure()
	case <-ctx.Done():
		c.fail(ctx.Err())
		return nil, ctx.Err()
	case <-t.C:
		c.fail(errors.New("request timed out"))
		return nil, errors.New("request timed out")
	}
}

// parseCharacteristics reads {"characteristics":[{aid,iid,value,status}]}.
func parseCharacteristics(b []byte) ([]charValue, error) {
	var doc struct {
		Characteristics []struct {
			AID    int             `json:"aid"`
			IID    int             `json:"iid"`
			Value  json.RawMessage `json:"value"`
			Status int             `json:"status"`
		} `json:"characteristics"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	out := make([]charValue, 0, len(doc.Characteristics))
	for _, ch := range doc.Characteristics {
		cv := charValue{charRef: charRef{ch.AID, ch.IID}, Status: ch.Status}
		if len(ch.Value) > 0 && string(ch.Value) != "null" {
			if err := json.Unmarshal(ch.Value, &cv.Value); err != nil {
				return nil, err
			}
		}
		out = append(out, cv)
	}
	return out, nil
}

// readChars reads characteristics (GET /characteristics).
func (c *hapConn) readChars(ctx context.Context, refs []charRef) ([]charValue, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	ids := make([]string, len(refs))
	for i, r := range refs {
		ids[i] = fmt.Sprintf("%d.%d", r.AID, r.IID)
	}
	m, err := c.request(ctx, "GET", "/characteristics?id="+strings.Join(ids, ","), "", nil)
	if err != nil {
		return nil, err
	}
	if m.status != 200 && m.status != 207 {
		return nil, fmt.Errorf("read failed: HTTP %d", m.status)
	}
	return parseCharacteristics(m.body)
}

// charWrite is one value to write or one event subscription.
type charWrite struct {
	charRef
	Value any
	Event *bool
}

// writeChars writes values or subscribes to events (PUT /characteristics).
// An error carries the first failing HAP status.
func (c *hapConn) writeChars(ctx context.Context, ws []charWrite) error {
	items := make([]map[string]any, 0, len(ws))
	for _, w := range ws {
		it := map[string]any{"aid": w.AID, "iid": w.IID}
		if w.Event != nil {
			it["ev"] = *w.Event
		} else {
			it["value"] = w.Value
		}
		items = append(items, it)
	}
	body, err := json.Marshal(map[string]any{"characteristics": items})
	if err != nil {
		return err
	}
	m, err := c.request(ctx, "PUT", "/characteristics", ctJSON, body)
	if err != nil {
		return err
	}
	switch m.status {
	case 204, 200:
		return nil
	case 207:
		vals, err := parseCharacteristics(m.body)
		if err != nil {
			return err
		}
		for _, v := range vals {
			if v.Status != 0 {
				return &hapStatusError{Status: v.Status}
			}
		}
		return nil
	}
	return fmt.Errorf("write failed: HTTP %d", m.status)
}

// hapStatusError is a non-zero HAP status code of one characteristic.
type hapStatusError struct{ Status int }

func (e *hapStatusError) Error() string {
	return fmt.Sprintf("accessory refused the value (HAP status %d)", e.Status)
}

// getAccessories reads the accessory database.
func (c *hapConn) getAccessories(ctx context.Context) ([]byte, error) {
	m, err := c.request(ctx, "GET", "/accessories", "", nil)
	if err != nil {
		return nil, err
	}
	if m.status != 200 {
		return nil, fmt.Errorf("accessories: HTTP %d", m.status)
	}
	return m.body, nil
}

// removePairing asks the accessory to forget this controller. It must run on
// a verified session.
func (c *hapConn) removePairing(ctx context.Context, controllerID string) error {
	body := encodeTLV(tlvItem{tlvState, []byte{1}}, tlvItem{tlvMethod, []byte{methodRemovePairing}},
		tlvItem{tlvIdentifier, []byte(controllerID)})
	m, err := c.request(ctx, "POST", "/pairings", ctTLV, body)
	if err != nil {
		return err
	}
	t, err := decodeTLV(m.body)
	if err != nil || m.status != 200 || !bytes.Equal(t[tlvState], []byte{2}) {
		return errors.New("accessory did not confirm the removal")
	}
	return nil
}
