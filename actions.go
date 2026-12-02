package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

const pairTimeout = 60 * time.Second

func sortSessions(l []*session) {
	sort.Slice(l, func(i, j int) bool {
		a, b := strings.ToLower(l[i].name()), strings.ToLower(l[j].name())
		if a != b {
			return a < b
		}
		return l[i].id < l[j].id
	})
}

// Action runs the page actions (all admin-only, see plugin.yaml). Error codes
// are plain snake_case words the page translates.
func (h *handler) Action(ctx context.Context, action string, payload json.RawMessage) (json.RawMessage, error) {
	switch action {
	case "discover":
		return h.actDiscover(ctx)
	case "pair":
		return h.actPair(ctx, payload)
	case "list":
		return h.actList()
	case "remove":
		return h.actRemove(ctx, payload)
	}
	return nil, pluginsdk.Errorf("unknown_action", "unknown action %q", action)
}

func marshal(v any) (json.RawMessage, error) {
	b, err := json.Marshal(v)
	return b, err
}

// actDiscover searches the network for accessories (always fresh).
func (h *handler) actDiscover(ctx context.Context) (json.RawMessage, error) {
	list, err := h.browseCached(ctx, true)
	if err != nil && len(list) == 0 {
		return nil, pluginsdk.Errorf("discovery_failed", "search failed")
	}
	h.mu.Lock()
	added := map[string]bool{}
	for id := range h.sessions {
		added[id] = true
	}
	h.mu.Unlock()
	type row struct {
		found
		Added bool `json:"added"`
	}
	list = sortFound(list)
	rows := make([]row, 0, len(list))
	for _, f := range list {
		rows = append(rows, row{f, added[f.ID]})
	}
	return marshal(map[string]any{"devices": rows})
}

func (h *handler) actList() (json.RawMessage, error) {
	rows := []map[string]any{}
	for _, s := range h.sessionList() {
		rows = append(rows, s.info())
	}
	return marshal(map[string]any{"pairings": rows})
}

var nonDigit = regexp.MustCompile(`[^0-9]`)

// normalizeCode turns user input ("12345678", "123-45-678", spaces) into the
// setup code format XXX-XX-XXX.
func normalizeCode(in string) (string, bool) {
	in = strings.TrimSpace(in)
	if strings.Trim(in, "0123456789- ") != "" {
		return "", false
	}
	d := nonDigit.ReplaceAllString(in, "")
	if len(d) != 8 {
		return "", false
	}
	return d[:3] + "-" + d[3:5] + "-" + d[5:], true
}

// checkHost accepts literal private/loopback/link-local addresses and names
// that resolve only to such addresses: the plugin talks to the local network
// only.
func checkHost(ctx context.Context, host string) error {
	host = strings.TrimSpace(host)
	if host == "" || len(host) > 253 || strings.ContainsAny(host, "/?# @") {
		return errors.New("bad host")
	}
	if privateHost(host) {
		return nil
	}
	if net.ParseIP(host) != nil {
		return errors.New("not a local address")
	}
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(rctx, host)
	if err != nil || len(addrs) == 0 {
		return errors.New("host not found")
	}
	for _, a := range addrs {
		if !privateHost(a) {
			return errors.New("not a local address")
		}
	}
	return nil
}

type pairRequest struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Host  string `json:"host"`
	Port  int    `json:"port"`
	Code  string `json:"code"`
	Model string `json:"model"`
}

// actPair pairs with an accessory. The setup code is used for the pair-setup
// only: never stored, logged or returned.
func (h *handler) actPair(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
	var req pairRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, pluginsdk.Errorf("invalid_request", "invalid request")
	}
	code, ok := normalizeCode(req.Code)
	if !ok {
		return nil, pluginsdk.Errorf("bad_code", "the setup code needs 8 digits")
	}
	req.ID = strings.ToUpper(strings.TrimSpace(req.ID))
	if req.Port < 1 || req.Port > 65535 {
		return nil, pluginsdk.Errorf("bad_host", "host or port invalid")
	}
	if err := checkHost(ctx, req.Host); err != nil {
		return nil, pluginsdk.Errorf("bad_host", "host or port invalid")
	}
	if !h.pairMu.TryLock() {
		return nil, pluginsdk.Errorf("busy_here", "another pairing is running")
	}
	defer h.pairMu.Unlock()
	h.mu.Lock()
	_, dup := h.sessions[req.ID]
	h.mu.Unlock()
	if dup {
		return nil, pluginsdk.Errorf("already_added", "already added")
	}

	pctx, cancel := context.WithTimeout(ctx, pairTimeout)
	defer cancel()
	c, err := dialHAP(pctx, req.Host, req.Port)
	if err != nil {
		return nil, pluginsdk.Errorf("unreachable", "accessory not reachable")
	}
	keys, err := c.pairSetup(pctx, code)
	c.Close()
	if err != nil {
		var pe *pairErr
		if errors.As(err, &pe) {
			return nil, pluginsdk.Errorf(pe.Code, "pairing failed")
		}
		return nil, pluginsdk.Errorf("unreachable", "accessory not reachable")
	}
	h.mu.Lock()
	_, dup = h.sessions[keys.AccessoryID]
	h.mu.Unlock()
	if dup {
		return nil, pluginsdk.Errorf("already_added", "already added")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = h.accessoryName(pctx, keys, req.Host, req.Port)
	}
	if name == "" {
		name = keys.AccessoryID
	}
	p := newPairing(keys, name, req.Host, req.Port)
	p.Model = strings.TrimSpace(req.Model)
	if err := h.savePairing(p); err != nil {
		// The accessory is paired but the keys cannot be kept: give the slot back.
		uctx, ucancel := context.WithTimeout(ctx, 10*time.Second)
		_ = unpairFresh(uctx, keys, req.Host, req.Port)
		ucancel()
		h.out.Logf("error", "storing the pairing failed: %v", err)
		return nil, pluginsdk.Errorf("store_failed", "could not store the pairing")
	}
	h.addSession(p, keys)
	return marshal(map[string]any{"id": p.ID, "name": p.Name, "host": p.Host})
}

// accessoryName reads the name of the accessory (first accessory of the
// database); "" if that fails.
func (h *handler) accessoryName(ctx context.Context, k *pairingKeys, host string, port int) string {
	c, err := dialHAP(ctx, host, port)
	if err != nil {
		return ""
	}
	defer c.Close()
	if err := c.pairVerify(ctx, k); err != nil {
		return ""
	}
	raw, err := c.getAccessories(ctx)
	if err != nil {
		return ""
	}
	accs, err := parseAccessories(raw)
	if err != nil || len(accs) == 0 {
		return ""
	}
	d, ok := mapAccessory(k.AccessoryID, accs[0], h.localeValue())
	if ok {
		return d.device.Name
	}
	for _, s := range accs[0].Services {
		if s.Type == svcAccessoryInfo {
			if c := s.find(chName); c != nil {
				if v, ok := c.Value.(string); ok {
					return strings.TrimSpace(v)
				}
			}
		}
	}
	return ""
}

func (h *handler) savePairing(p pairing) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := store{h.dataDir}
	list, _, err := st.load()
	if err != nil {
		return err
	}
	kept := list[:0]
	for _, x := range list {
		if x.ID != p.ID {
			kept = append(kept, x)
		}
	}
	return st.save(append(kept, p))
}

// actRemove forgets an accessory: it is asked to drop this controller
// (best effort), the pairing is deleted and its devices are removed.
func (h *handler) actRemove(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, pluginsdk.Errorf("invalid_request", "invalid request")
	}
	h.mu.Lock()
	s := h.sessions[req.ID]
	h.mu.Unlock()
	if s == nil {
		return nil, pluginsdk.Errorf("not_found", "unknown accessory")
	}
	uctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	unpaired := s.unpair(uctx) == nil
	cancel()

	h.mu.Lock()
	st := store{h.dataDir}
	list, _, err := st.load()
	if err == nil {
		kept := list[:0]
		for _, x := range list {
			if x.ID != req.ID {
				kept = append(kept, x)
			}
		}
		err = st.save(kept)
	}
	h.mu.Unlock()
	if err != nil {
		h.out.Logf("error", "storing the removal failed: %v", err)
		return nil, pluginsdk.Errorf("store_failed", "could not store the change")
	}
	ids := s.deviceIDs()
	s.stop()
	h.mu.Lock()
	delete(h.sessions, req.ID)
	h.mu.Unlock()
	for _, id := range ids {
		_ = h.out.RemoveDevice(id)
	}
	return marshal(map[string]any{"removed": true, "unpaired": unpaired})
}
