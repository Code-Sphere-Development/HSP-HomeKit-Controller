package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The accessory database of GET /accessories.

type hapChar struct {
	IID         int      `json:"iid"`
	Type        string   `json:"type"`
	Perms       []string `json:"perms"`
	Format      string   `json:"format"`
	Unit        string   `json:"unit"`
	Value       any      `json:"value"`
	MinValue    *float64 `json:"minValue"`
	MaxValue    *float64 `json:"maxValue"`
	MinStep     *float64 `json:"minStep"`
	ValidValues []int    `json:"valid-values"`
	Description string   `json:"description"`
}

type hapService struct {
	IID    int       `json:"iid"`
	Type   string    `json:"type"`
	Hidden bool      `json:"hidden"`
	Chars  []hapChar `json:"characteristics"`
}

type hapAccessory struct {
	AID      int          `json:"aid"`
	Services []hapService `json:"services"`
}

// parseAccessories decodes the database; types are normalised (see shortUUID)
// and everything is sorted by id, so results do not depend on the order the
// accessory happens to send.
func parseAccessories(b []byte) ([]hapAccessory, error) {
	var doc struct {
		Accessories []hapAccessory `json:"accessories"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	for ai := range doc.Accessories {
		a := &doc.Accessories[ai]
		for si := range a.Services {
			s := &a.Services[si]
			s.Type = shortUUID(s.Type)
			for ci := range s.Chars {
				s.Chars[ci].Type = shortUUID(s.Chars[ci].Type)
			}
			sort.SliceStable(s.Chars, func(i, j int) bool { return s.Chars[i].IID < s.Chars[j].IID })
		}
		sort.SliceStable(a.Services, func(i, j int) bool { return a.Services[i].IID < a.Services[j].IID })
	}
	sort.SliceStable(doc.Accessories, func(i, j int) bool { return doc.Accessories[i].AID < doc.Accessories[j].AID })
	return doc.Accessories, nil
}

const appleBase = "-0000-1000-8000-0026BB765291"

// shortUUID returns the HAP type in the short form Apple types use ("43" for
// the light bulb): upper case, no leading zeros. Vendor UUIDs stay complete.
func shortUUID(u string) string {
	u = strings.ToUpper(strings.TrimSpace(u))
	if rest, ok := strings.CutSuffix(u, appleBase); ok && len(rest) == 8 {
		u = rest
	}
	if !strings.Contains(u, "-") {
		if t := strings.TrimLeft(u, "0"); t != "" {
			return t
		}
		return "0"
	}
	return u
}

func (c hapChar) can(perm string) bool {
	for _, p := range c.Perms {
		if p == perm {
			return true
		}
	}
	return false
}

func (c hapChar) readable() bool { return c.can("pr") }
func (c hapChar) writable() bool { return c.can("pw") }
func (c hapChar) events() bool   { return c.can("ev") }

// find returns the first characteristic of a type.
func (s hapService) find(typ string) *hapChar {
	for i := range s.Chars {
		if s.Chars[i].Type == typ {
			return &s.Chars[i]
		}
	}
	return nil
}

// toFloat reads a JSON number or a HAP boolean as a number.
func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int:
		return float64(x), true
	}
	return 0, false
}

// toBool reads a HAP boolean, which some accessories send as 0 or 1.
func toBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case float64:
		return x != 0, true
	}
	return false, false
}

func (r charRef) String() string { return fmt.Sprintf("%d.%d", r.AID, r.IID) }
