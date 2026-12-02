package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const (
	resyncEvery = 15 * time.Minute // re-read the accessory database and all values
	subBatch    = 40               // event subscriptions per request
	readBatch   = 40               // characteristics per read
)

// sink is what the plugin reports to (the SDK client).
type sink interface {
	UpsertDevice(pluginsdk.Device) error
	RemoveDevice(extID string) error
	StateWithReason(extCapID string, avail pluginsdk.Availability, reason string, reported any) error
	Logf(level, format string, args ...any)
}

// session keeps the connection to one paired accessory alive, mirrors its
// state to the core and carries out commands.
type session struct {
	h      *handler
	id     string
	keys   *pairingKeys
	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	p        pairing
	conn     *hapConn // nil while not connected
	vals     map[charRef]any
	bindings map[string]*binding
	devices  map[string]pluginsdk.Device
	lastSent map[string]string
	subbed   map[charRef]bool
	online   bool   // connected and the database read (for the warn-once logic)
	lastErr  string // code of the last failure, "" while connected
	warned   bool   // a connection warning was logged since the last success
	cand     *addr  // address from mDNS, used only until pair-verify confirms the identity
}

type addr struct {
	host string
	port int
}

func newSession(h *handler, p pairing, k *pairingKeys) *session {
	return &session{h: h, id: p.ID, p: p, keys: k, done: make(chan struct{}),
		vals: map[charRef]any{}, bindings: map[string]*binding{}, devices: map[string]pluginsdk.Device{},
		lastSent: map[string]string{}, subbed: map[charRef]bool{}}
}

func (s *session) start(ctx context.Context) {
	ctx, s.cancel = context.WithCancel(ctx)
	go func() {
		defer close(s.done)
		s.run(ctx)
	}()
}

// stop ends the session and waits for it.
func (s *session) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	<-s.done
	s.mu.Lock()
	if s.conn != nil {
		s.conn.Close()
	}
	s.mu.Unlock()
}

func (s *session) name() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.Name
}

func (s *session) logf(level, format string, args ...any) {
	s.h.out.Logf(level, "HomeKit %q: "+format, append([]any{s.name()}, args...)...)
}

// sleep waits for d or the end of ctx.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *session) run(ctx context.Context) {
	backoff := s.h.backoffMin()
	for ctx.Err() == nil {
		started := time.Now()
		err := s.serve(ctx)
		if ctx.Err() != nil {
			return
		}
		s.disconnected(err)
		if time.Since(started) > time.Minute {
			backoff = s.h.backoffMin()
		}
		s.reresolve(ctx)
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, s.h.backoffMax())
	}
}

// reresolve looks the accessory up by mDNS (its address may have changed).
// The answer is only a candidate: it must be a local address and is stored
// after pair-verify with the stored keys has confirmed the accessory.
func (s *session) reresolve(ctx context.Context) {
	host, port, ok := s.h.lookup(ctx, s.id)
	if !ok || !privateHost(host) {
		return
	}
	s.mu.Lock()
	if s.p.Host != host || s.p.Port != port {
		s.cand = &addr{host, port}
	}
	s.mu.Unlock()
}

// failureCode turns an error into a short code for the overview page.
func failureCode(err error) string {
	var pe *pairErr
	if errors.As(err, &pe) {
		return pe.Code
	}
	return "unreachable"
}

// disconnected marks everything unavailable and logs one warning per change.
func (s *session) disconnected(err error) {
	s.mu.Lock()
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
	s.lastErr = failureCode(err)
	wasOnline, warned := s.online, s.warned
	s.online, s.warned = false, true
	var ids []string
	for id := range s.bindings {
		ids = append(ids, id)
	}
	s.lastSent = map[string]string{}
	s.subbed = map[charRef]bool{}
	s.mu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		_ = s.h.out.StateWithReason(id, pluginsdk.Unavailable, pluginsdk.ReasonNoResponse, nil)
	}
	if wasOnline || !warned {
		s.logf("warn", "not reachable (%s); retrying", s.lastErrSafe())
	}
}

func (s *session) lastErrSafe() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// serve connects, reads the database, subscribes and then keeps the state
// current until the connection fails or ctx ends.
func (s *session) serve(ctx context.Context) error {
	s.mu.Lock()
	host, port := s.p.Host, s.p.Port
	cand := s.cand
	s.cand = nil
	s.mu.Unlock()
	if cand != nil {
		host, port = cand.host, cand.port
	}
	c, err := dialHAP(ctx, host, port)
	if err != nil {
		return err
	}
	c.onEvent = s.onEvent
	vctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = c.pairVerify(vctx, s.keys)
	cancel()
	if err != nil {
		c.Close()
		return err
	}
	defer c.Close()
	if cand != nil { // identity confirmed: keep the new address
		s.mu.Lock()
		s.p.Host, s.p.Port = host, port
		s.mu.Unlock()
		s.h.persistAddress(s.id, host, port)
	}
	if err := s.sync(ctx, c, true); err != nil {
		return err
	}
	s.mu.Lock()
	s.conn = c
	was := s.warned
	s.online, s.warned, s.lastErr = true, false, ""
	s.mu.Unlock()
	if was {
		s.logf("info", "connected")
	}
	s.reportAll()

	poll := time.NewTicker(s.h.pollInterval())
	defer poll.Stop()
	resync := time.NewTicker(resyncEvery)
	defer resync.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return c.failure()
		case <-resync.C:
			if err := s.sync(ctx, c, false); err != nil {
				return err
			}
			s.reportAll()
		case <-poll.C:
			if err := s.poll(ctx, c); err != nil {
				return err
			}
			poll.Reset(s.h.pollInterval())
		}
	}
}

// sync reads the accessory database, reconciles the devices and (first
// time) subscribes to events.
func (s *session) sync(ctx context.Context, c *hapConn, subscribe bool) error {
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := c.getAccessories(rctx)
	if err != nil {
		return err
	}
	accs, err := parseAccessories(raw)
	if err != nil {
		return fmt.Errorf("accessory database unreadable: %w", err)
	}
	devs := map[string]accessoryDevice{}
	for _, a := range accs {
		if d, ok := mapAccessory(s.id, a, s.h.localeValue()); ok {
			devs[d.device.ExternalID] = d
		}
	}
	vals := map[charRef]any{}
	canEvent := map[charRef]bool{}
	for _, a := range accs {
		for _, svc := range a.Services {
			for _, ch := range svc.Chars {
				r := charRef{a.AID, ch.IID}
				if ch.Value != nil {
					vals[r] = ch.Value
				}
				if ch.events() {
					canEvent[r] = true
				}
			}
		}
	}
	bindings := map[string]*binding{}
	var ids []string
	for id, d := range devs {
		ids = append(ids, id)
		for _, b := range d.bindings {
			bindings[d.device.ExternalID+"."+b.cap.Key] = b
		}
	}
	sort.Strings(ids)

	s.mu.Lock()
	old := s.devices
	s.devices = map[string]pluginsdk.Device{}
	for _, id := range ids {
		s.devices[id] = devs[id].device
	}
	s.bindings = bindings
	for r, v := range vals {
		s.vals[r] = v
	}
	s.mu.Unlock()

	for _, id := range ids {
		if !reflect.DeepEqual(old[id], devs[id].device) {
			if err := s.h.out.UpsertDevice(devs[id].device); err != nil {
				s.logf("warn", "reporting the device failed: %v", err)
			}
		}
	}
	var gone []string
	for id := range old {
		if _, ok := devs[id]; !ok {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		_ = s.h.out.RemoveDevice(id)
	}
	if !subscribe {
		return nil
	}
	// Events for every characteristic that offers them and is used.
	var refs []charWrite
	t := true
	for _, b := range bindings {
		for _, r := range b.refs() {
			if canEvent[r] {
				refs = append(refs, charWrite{charRef: r, Event: &t})
			}
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].AID != refs[j].AID {
			return refs[i].AID < refs[j].AID
		}
		return refs[i].IID < refs[j].IID
	})
	for i := 0; i < len(refs); i += subBatch {
		batch := refs[i:min(i+subBatch, len(refs))]
		if err := c.writeChars(rctx, batch); err != nil {
			var hs *hapStatusError
			if errors.As(err, &hs) {
				s.logf("warn", "event subscription refused (status %d); polling instead", hs.Status)
				continue
			}
			return err
		}
		s.mu.Lock()
		for _, w := range batch {
			s.subbed[w.charRef] = true
		}
		s.mu.Unlock()
	}
	return nil
}

// valueFn must be called with s.mu held.
func (s *session) valueFn(r charRef) (any, bool) {
	v, ok := s.vals[r]
	return v, ok && v != nil
}

// stateOf computes avail/state of one binding (s.mu held).
func (s *session) stateOf(b *binding) map[string]any { return b.state(b, s.valueFn) }

// reportAll sends the state of every capability whose report changed.
func (s *session) reportAll() {
	s.mu.Lock()
	var bs []*binding
	for _, b := range s.bindings {
		bs = append(bs, b)
	}
	s.mu.Unlock()
	s.report(bs)
}

func (s *session) capID(b *binding) string {
	for id, x := range s.bindings {
		if x == b {
			return id
		}
	}
	return ""
}

// report sends states of bindings; unchanged ones are skipped. Event
// capabilities are never sent here (they report occurrences only).
func (s *session) report(bs []*binding) {
	type msg struct {
		id    string
		state map[string]any
	}
	var msgs []msg
	s.mu.Lock()
	if !s.online {
		s.mu.Unlock()
		return
	}
	for _, b := range bs {
		id := s.capID(b)
		if id == "" {
			continue
		}
		st := s.stateOf(b)
		key := "x"
		if raw, err := json.Marshal(st); err == nil {
			key = string(raw)
		}
		if s.lastSent[id] == key {
			continue
		}
		s.lastSent[id] = key
		msgs = append(msgs, msg{id, st})
	}
	s.mu.Unlock()
	sort.Slice(msgs, func(i, j int) bool { return msgs[i].id < msgs[j].id })
	for _, m := range msgs {
		var rep any
		if len(m.state) > 0 {
			rep = m.state
		}
		if err := s.h.out.StateWithReason(m.id, pluginsdk.Available, "", rep); err != nil {
			s.logf("warn", "reporting a state failed: %v", err)
		}
	}
}

// onEvent handles EVENT/1.0 notifications from the reader goroutine.
func (s *session) onEvent(vals []charValue) {
	s.mu.Lock()
	changed := map[*binding]bool{}
	type press struct {
		id string
		v  any
	}
	var presses []press
	byRef := map[charRef][]*binding{}
	for _, b := range s.bindings {
		for _, r := range b.refs() {
			byRef[r] = append(byRef[r], b)
		}
	}
	for _, v := range vals {
		if v.Status != 0 {
			continue
		}
		for _, b := range byRef[v.charRef] {
			if b.event {
				presses = append(presses, press{s.capID(b), v.Value})
				continue
			}
			changed[b] = true
		}
		if v.Value != nil {
			s.vals[v.charRef] = v.Value
		}
	}
	s.mu.Unlock()
	var bs []*binding
	for b := range changed {
		bs = append(bs, b)
	}
	s.report(bs)
	for _, p := range presses {
		x, ok := toFloat(p.v)
		if !ok {
			continue
		}
		name := map[int]string{0: pluginsdk.EventPress, 1: pluginsdk.EventDoublePress, 2: pluginsdk.EventLongPress}[int(x)]
		if name == "" {
			name = fmt.Sprintf("event_%d", int(x))
		}
		_ = s.h.out.StateWithReason(p.id, pluginsdk.Available, "", map[string]any{"event": name, "seq": s.h.seq.Next(p.id)})
	}
}

// readInto reads characteristics in batches and stores the values.
func (s *session) readInto(ctx context.Context, c *hapConn, refs []charRef) error {
	for i := 0; i < len(refs); i += readBatch {
		rctx, cancel := context.WithTimeout(ctx, reqTimeout)
		vals, err := c.readChars(rctx, refs[i:min(i+readBatch, len(refs))])
		cancel()
		if err != nil {
			return err
		}
		s.mu.Lock()
		for _, v := range vals {
			if v.Status == 0 && v.Value != nil {
				s.vals[v.charRef] = v.Value
			}
		}
		s.mu.Unlock()
	}
	return nil
}

// pollRefs are the readable characteristics without event subscription (all
// that are readable when asked for everything).
func (s *session) pollRefs(all bool) []charRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[charRef]bool{}
	var out []charRef
	for _, b := range s.bindings {
		if b.event {
			continue
		}
		for _, r := range b.refs() {
			if !seen[r] && (all || !s.subbed[r]) {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AID != out[j].AID {
			return out[i].AID < out[j].AID
		}
		return out[i].IID < out[j].IID
	})
	return out
}

// poll refreshes characteristics without events; with nothing to poll it
// still reads one value, which detects a dead connection.
func (s *session) poll(ctx context.Context, c *hapConn) error {
	refs := s.pollRefs(false)
	if len(refs) == 0 {
		refs = s.pollRefs(true)
		if len(refs) > 1 {
			refs = refs[:1]
		}
	}
	if err := s.readInto(ctx, c, refs); err != nil {
		return err
	}
	s.reportAll()
	return nil
}

// command writes the characteristics a command needs and reads them back.
func (s *session) command(ctx context.Context, capID, name string, args map[string]any) error {
	s.mu.Lock()
	b, c := s.bindings[capID], s.conn
	if b == nil {
		s.mu.Unlock()
		return pluginsdk.Errorf("unknown_capability", "unknown capability")
	}
	if c == nil {
		s.mu.Unlock()
		return pluginsdk.ErrUnavailable
	}
	if b.cmd == nil {
		s.mu.Unlock()
		return pluginsdk.Errorf("unsupported", "no commands")
	}
	writes, err := b.cmd(b, name, args, s.valueFn)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, reqTimeout)
	defer cancel()
	if err := c.writeChars(wctx, writes); err != nil {
		var hs *hapStatusError
		if errors.As(err, &hs) {
			return pluginsdk.Errorf("device_error", "the accessory refused the command (status %d)", hs.Status)
		}
		return pluginsdk.ErrUnavailable
	}
	// Read back what the command touched; events keep it current afterwards.
	var refs []charRef
	for _, w := range writes {
		refs = append(refs, w.charRef)
	}
	for _, r := range b.refs() {
		refs = append(refs, r)
	}
	refs = uniqueRefs(refs)
	if err := s.readInto(ctx, c, refs); err == nil {
		s.report([]*binding{b})
	}
	return nil
}

func uniqueRefs(in []charRef) []charRef {
	seen := map[charRef]bool{}
	var out []charRef
	for _, r := range in {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

// unpair asks the accessory to forget this controller (best effort).
func (s *session) unpair(ctx context.Context) error {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		return c.removePairing(ctx, s.keys.ControllerID)
	}
	h, p := s.currentAddr()
	return unpairFresh(ctx, s.keys, h, p)
}

func (s *session) currentAddr() (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.p.Host, s.p.Port
}

// unpairFresh opens a connection just for removing the pairing.
func unpairFresh(ctx context.Context, k *pairingKeys, host string, port int) error {
	c, err := dialHAP(ctx, host, port)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.pairVerify(ctx, k); err != nil {
		return err
	}
	return c.removePairing(ctx, k.ControllerID)
}

// info is the overview entry of the session.
func (s *session) info() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"id": s.p.ID, "name": s.p.Name, "host": s.p.Host, "port": s.p.Port, "model": s.p.Model,
		"connected": s.online, "error": s.lastErr, "devices": len(s.devices)}
}

// deviceIDs lists the external IDs of the devices reported so far.
func (s *session) deviceIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id := range s.devices {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
