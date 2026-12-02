// Command plugin-homekit is a HomeKit controller for HomeSphere: it pairs
// with HomeKit IP accessories (HAP) and shows their services as devices (see
// plugin/plugin.yaml).
package main

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginutil"
)

const (
	defaultBackoffMin = 2 * time.Second
	defaultBackoffMax = time.Minute
	browseCacheTTL    = 15 * time.Second
)

type handler struct {
	mu       sync.Mutex
	out      sink
	ctx      context.Context
	locale   string
	dataDir  string
	sessions map[string]*session
	pairMu   sync.Mutex // one pairing at a time
	poll     atomic.Int64
	seq      *pluginutil.SeqGen

	// mDNS lookups are shared and cached for a short time.
	browseMu    sync.Mutex
	browseAt    time.Time
	browseCache []found

	// Seams (zero values select the real ones).
	browse     func(ctx context.Context) ([]found, error)
	bMin, bMax time.Duration
}

func main() { pluginsdk.Run("homekit", &handler{}) }

func (h *handler) backoffMin() time.Duration {
	if h.bMin > 0 {
		return h.bMin
	}
	return defaultBackoffMin
}

func (h *handler) backoffMax() time.Duration {
	if h.bMax > 0 {
		return h.bMax
	}
	return defaultBackoffMax
}

func (h *handler) pollInterval() time.Duration {
	return time.Duration(h.poll.Load()) * time.Millisecond
}

func (h *handler) localeValue() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.locale
}

func (h *handler) Start(ctx context.Context, c *pluginsdk.Client, raw json.RawMessage) error {
	h.mu.Lock()
	h.locale = c.Locale()
	if h.dataDir == "" {
		h.dataDir = os.Getenv(pluginsdk.EnvData)
	}
	h.mu.Unlock()
	return h.start(ctx, c, raw)
}

// start loads the pairings and connects to each accessory in the background.
func (h *handler) start(ctx context.Context, out sink, raw json.RawMessage) error {
	h.mu.Lock()
	h.out, h.ctx = out, ctx
	h.sessions = map[string]*session{}
	h.seq = pluginutil.NewSeqGen(time.Now())
	h.mu.Unlock()
	cfg, err := parseConfig(raw)
	if err != nil {
		out.Logf("warn", "HomeKit plugin configuration invalid: %v", err)
		cfg = config{PollSeconds: defaultPollSeconds}
	}
	h.poll.Store(int64(cfg.PollSeconds) * 1000)
	list, skipped, err := store{h.dataDir}.load()
	if err != nil {
		out.Logf("warn", "reading the pairings failed: %v", err)
	}
	for _, s := range skipped {
		out.Logf("warn", "skipped a stored pairing, %s", s)
	}
	for _, p := range list {
		keys, err := p.keys()
		if err != nil {
			continue
		}
		h.addSession(p, keys)
	}
	return nil
}

func (h *handler) addSession(p pairing, k *pairingKeys) {
	s := newSession(h, p, k)
	h.mu.Lock()
	h.sessions[p.ID] = s
	ctx := h.ctx
	h.mu.Unlock()
	s.start(ctx)
}

// ConfigChanged applies a new configuration live; an invalid one is rejected.
func (h *handler) ConfigChanged(_ context.Context, raw json.RawMessage) error {
	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	h.poll.Store(int64(cfg.PollSeconds) * 1000)
	return nil
}

// sessionList returns the sessions sorted by name.
func (h *handler) sessionList() []*session {
	h.mu.Lock()
	var l []*session
	for _, s := range h.sessions {
		l = append(l, s)
	}
	h.mu.Unlock()
	sortSessions(l)
	return l
}

func (h *handler) Command(ctx context.Context, extCapID, name string, args map[string]any) error {
	for _, s := range h.sessionList() {
		s.mu.Lock()
		_, ok := s.bindings[extCapID]
		s.mu.Unlock()
		if ok {
			return s.command(ctx, extCapID, name, args)
		}
	}
	return pluginsdk.Errorf("unknown_capability", "unknown capability")
}

func (h *handler) Snapshot(context.Context, string) ([]byte, string, error) {
	return nil, "", pluginsdk.Errorf("unsupported", "no snapshots")
}

// lookup finds an accessory's current address by mDNS; searches are shared.
func (h *handler) lookup(ctx context.Context, id string) (string, int, bool) {
	list, err := h.browseCached(ctx, false)
	if err != nil && len(list) == 0 {
		return "", 0, false
	}
	for _, f := range list {
		if f.ID == id {
			return f.Host, f.Port, true
		}
	}
	return "", 0, false
}

// browseCached runs an mDNS search unless a recent result exists.
func (h *handler) browseCached(ctx context.Context, fresh bool) ([]found, error) {
	h.browseMu.Lock()
	defer h.browseMu.Unlock()
	if !fresh && time.Since(h.browseAt) < browseCacheTTL {
		return h.browseCache, nil
	}
	bctx, cancel := context.WithTimeout(ctx, browseTimeout+2*time.Second)
	defer cancel()
	fn := h.browse
	if fn == nil {
		fn = browseHAP
	}
	list, err := fn(bctx)
	if err == nil || len(list) > 0 {
		h.browseAt, h.browseCache = time.Now(), list
	}
	return list, err
}

// persistAddress remembers a changed address of a pairing.
func (h *handler) persistAddress(id, host string, port int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := store{h.dataDir}
	list, _, err := st.load()
	if err != nil {
		return
	}
	for i := range list {
		if list[i].ID == id && (list[i].Host != host || list[i].Port != port) {
			list[i].Host, list[i].Port = host, port
			_ = st.save(list)
			return
		}
	}
}
