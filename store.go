package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// storeFile holds the pairings in the plugin's data directory. It contains
// the long-term secret keys of this controller: mode 0600, never logged and
// never part of an action result.
const storeFile = "pairings.json"

// pairing is one paired accessory (an IP accessory or a bridge).
type pairing struct {
	ID    string `json:"id"` // the accessory's pairing ID
	Name  string `json:"name"`
	Host  string `json:"host"` // last known address
	Port  int    `json:"port"`
	Model string `json:"model,omitempty"`
	// Keys, hex encoded.
	AccessoryLTPK string `json:"accessory_ltpk"`
	ControllerID  string `json:"controller_id"`
	ControllerKey string `json:"controller_seed"` // Ed25519 seed
}

type storedList struct {
	Pairings []pairing `json:"pairings"`
}

func (p pairing) keys() (*pairingKeys, error) {
	pub, err := hex.DecodeString(p.AccessoryLTPK)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("accessory key invalid")
	}
	seed, err := hex.DecodeString(p.ControllerKey)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("controller key invalid")
	}
	if p.ControllerID == "" || p.ID == "" {
		return nil, errors.New("identifier missing")
	}
	return &pairingKeys{AccessoryID: p.ID, AccessoryLTPK: pub, ControllerID: p.ControllerID,
		ControllerLTSK: ed25519.NewKeyFromSeed(seed)}, nil
}

func newPairing(k *pairingKeys, name, host string, port int) pairing {
	return pairing{ID: k.AccessoryID, Name: name, Host: host, Port: port,
		AccessoryLTPK: hex.EncodeToString(k.AccessoryLTPK), ControllerID: k.ControllerID,
		ControllerKey: hex.EncodeToString(k.ControllerLTSK.Seed())}
}

// store persists the pairings. A zero dir means no storage.
type store struct{ dir string }

func (s store) path() string { return filepath.Join(s.dir, storeFile) }

// load reads the pairings sorted by name. A missing file is an empty list;
// records with invalid keys are skipped and reported as "#<n>: reason".
func (s store) load() (list []pairing, skipped []string, err error) {
	if s.dir == "" {
		return nil, nil, nil
	}
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var l storedList
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, nil, fmt.Errorf("%s is not valid JSON: %w", storeFile, err)
	}
	seen := map[string]bool{}
	for i, p := range l.Pairings {
		if _, err := p.keys(); err != nil {
			skipped = append(skipped, fmt.Sprintf("#%d: %v", i+1, err))
			continue
		}
		if seen[p.ID] {
			skipped = append(skipped, fmt.Sprintf("#%d: pairing repeated", i+1))
			continue
		}
		seen[p.ID] = true
		list = append(list, p)
	}
	sortPairings(list)
	return list, skipped, nil
}

// sortPairings orders by name (case-insensitive), then ID.
func sortPairings(l []pairing) {
	sort.Slice(l, func(i, j int) bool {
		a, b := strings.ToLower(l[i].Name), strings.ToLower(l[j].Name)
		if a != b {
			return a < b
		}
		return l[i].ID < l[j].ID
	})
}

// save writes the list atomically (temporary file, synced, renamed) with 0600.
func (s store) save(list []pairing) error {
	if s.dir == "" {
		return errors.New("no data directory")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	l := storedList{Pairings: append([]pairing{}, list...)}
	sortPairings(l.Pairings)
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, storeFile+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path())
}
