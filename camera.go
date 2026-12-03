package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"net/url"
	"strconv"

	"github.com/Code-Sphere-Development/HomeSphere/sdk/go/pluginsdk"
)

// Camera services and characteristics (short HAP UUIDs).
const (
	svcCameraStream = "110" // Camera RTP Stream Management
	svcCameraMode   = "21A" // Camera Operating Mode
	chCameraActive  = "21B" // HomeKit Camera Active (the switch of the Home app)
)

// streamKindHomeKit is the stream source kind "homekit" (core 0.8.6): the
// core's go2rtc connects to the camera itself, with the pairing data in the
// URL.
const streamKindHomeKit = "homekit"

// Snapshot size asked from the camera. Cameras scale to what they can; the
// answer is a JPEG far below the 4 MiB limit.
const (
	snapshotWidth  = 1280
	snapshotHeight = 720
)

// camera maps a Camera RTP Stream Management service to a camera. The
// capability has no characteristics of its own: the video is not carried over
// HAP characteristics (see Stream) and the snapshot is a request of its own
// (see snapshot). Its TLV characteristics are not shown as diagnostics.
func (m *mapper) camera(s hapService, name string) {
	for _, c := range s.Chars {
		m.used[c.IID] = true
	}
	m.add(&binding{kind: "camera", svcName: name, chars: map[string]*hapChar{},
		state: func(*binding, valueSource) map[string]any { return map[string]any{} },
		cap:   pluginsdk.Capability{Type: pluginsdk.TypeCamera}})
}

// cameraMode maps the Camera Operating Mode service: HomeKit Camera Active
// becomes a switch (off: the camera stops streaming and recording, snapshots
// fail). Its other characteristics stay diagnostics.
func (m *mapper) cameraMode(s hapService, name string) {
	chars, ok := pick(s, map[string]string{"on": chCameraActive}, "on")
	if !ok || !chars["on"].writable() {
		return
	}
	m.add(&binding{kind: "camera_active", svcName: name, chars: chars, state: onState, cmd: switchCmd,
		cap: pluginsdk.Capability{Type: pluginsdk.TypeSwitch, ConfirmsState: true}})
}

// homekitAllowLoopback lets tests use a loopback fake; never set in
// production code.
var homekitAllowLoopback bool

// cameraAddrAllowed is the core's rule for the camera address of a homekit
// source: private unicast only (RFC 1918, fc00::/7). Loopback, link-local,
// unspecified, multicast, zones and IPv4-mapped IPv6 forms are refused (the
// core would reject the source anyway). Loopback only behind the test hook.
func cameraAddrAllowed(a netip.Addr) bool {
	if a.Is4In6() || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() {
		return false
	}
	if a.IsLoopback() {
		return homekitAllowLoopback
	}
	return a.IsPrivate() && !a.IsLinkLocalUnicast()
}

// homekitURL builds the go2rtc source of a paired camera:
// homekit://<ip>:<port>?client_id=..&client_private=..&device_id=..&device_public=..
// client_private is the 64-byte Ed25519 key (seed and public key) in hex,
// device_public the accessory's key in hex, the IDs go through unchanged.
// The URL contains the controller's private key: it is only ever handed to
// the core (never logged, never part of an error). The address must be a
// literal address of the local network.
func homekitURL(p pairing, k *pairingKeys) (string, error) {
	a, err := netip.ParseAddr(p.Host)
	if err != nil || !cameraAddrAllowed(a) || p.Port < 1 || p.Port > 65535 {
		return "", pluginsdk.ErrUnavailable
	}
	q := url.Values{
		"device_id":      {k.AccessoryID},
		"device_public":  {hex.EncodeToString(k.AccessoryLTPK)},
		"client_id":      {k.ControllerID},
		"client_private": {hex.EncodeToString(k.ControllerLTSK)},
	}
	u := url.URL{Scheme: "homekit", Host: net.JoinHostPort(a.String(), strconv.Itoa(p.Port)), RawQuery: q.Encode()}
	return u.String(), nil
}

// cameraBinding returns the camera binding of a capability.
func (s *session) cameraBinding(capID string) (*binding, *hapConn, pairing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.bindings[capID]
	if b == nil || b.cap.Type != pluginsdk.TypeCamera {
		return nil, nil, pairing{}, pluginsdk.Errorf("unknown_capability", "unknown camera")
	}
	if s.conn == nil {
		return nil, nil, pairing{}, pluginsdk.ErrUnavailable
	}
	return b, s.conn, s.p, nil
}

// streamSource is the source of the live video: go2rtc pairs-verifies with
// the camera on its own session, using this controller's identity (HAP
// allows several sessions of one controller).
func (s *session) streamSource(capID string) (pluginsdk.StreamSource, error) {
	_, _, p, err := s.cameraBinding(capID)
	if err != nil {
		return pluginsdk.StreamSource{}, err
	}
	u, err := homekitURL(p, s.keys)
	if err != nil {
		return pluginsdk.StreamSource{}, err
	}
	return pluginsdk.StreamSource{URL: u, Kind: streamKindHomeKit}, nil
}

// snapshot asks the camera for a JPEG (POST /resource) over the encrypted
// session the plugin already keeps.
func (s *session) snapshot(ctx context.Context, capID string) ([]byte, string, error) {
	b, c, _, err := s.cameraBinding(capID)
	if err != nil {
		return nil, "", err
	}
	body, _ := json.Marshal(map[string]any{"resource-type": "image", "aid": b.aid,
		"image-width": snapshotWidth, "image-height": snapshotHeight})
	m, err := c.request(ctx, "POST", "/resource", ctJSON, body)
	if err != nil {
		return nil, "", pluginsdk.ErrUnavailable
	}
	switch {
	case m.status != 200:
		return nil, "", pluginsdk.Errorf("device_error", "the camera refused the snapshot (HTTP %d)", m.status)
	case len(m.body) < 4 || m.body[0] != 0xFF || m.body[1] != 0xD8:
		return nil, "", pluginsdk.Errorf("device_error", "the camera did not answer with a JPEG image")
	case len(m.body) > pluginsdk.MaxSnapshotSize:
		return nil, "", pluginsdk.Errorf("device_error", "the snapshot is too large")
	}
	return m.body, "image/jpeg", nil
}

// owner finds the session that has the capability.
func (h *handler) owner(extCapID string) *session {
	for _, s := range h.sessionList() {
		s.mu.Lock()
		_, ok := s.bindings[extCapID]
		s.mu.Unlock()
		if ok {
			return s
		}
	}
	return nil
}

// Snapshot returns a still image of a camera.
func (h *handler) Snapshot(ctx context.Context, extCapID string) ([]byte, string, error) {
	s := h.owner(extCapID)
	if s == nil {
		return nil, "", pluginsdk.Errorf("unknown_capability", "unknown capability")
	}
	return s.snapshot(ctx, extCapID)
}

// Stream returns the live video source of a camera.
func (h *handler) Stream(_ context.Context, extCapID string) (pluginsdk.StreamSource, error) {
	s := h.owner(extCapID)
	if s == nil {
		return pluginsdk.StreamSource{}, pluginsdk.Errorf("unknown_capability", "unknown capability")
	}
	return s.streamSource(extCapID)
}
