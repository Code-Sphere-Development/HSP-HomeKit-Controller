package main

import (
	"context"
	"io"
	"log"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/mdns"
)

const (
	browseTimeout  = 4 * time.Second // one mDNS search
	hapServiceName = "_hap._tcp"
)

// found is an accessory announced on the network (_hap._tcp).
type found struct {
	ID       string `json:"id"`   // device ID (TXT id), the accessory's pairing ID
	Name     string `json:"name"` // instance name
	Model    string `json:"model,omitempty"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Category int    `json:"category,omitempty"`
	// Pairable: not paired with any controller (status flag sf=1).
	Pairable bool `json:"pairable"`
}

// parseTXT reads the key=value fields of a TXT record.
func parseTXT(fields []string) map[string]string {
	m := map[string]string{}
	for _, f := range fields {
		if k, v, ok := strings.Cut(f, "="); ok {
			m[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	return m
}

// entryToFound reads an mDNS answer of _hap._tcp. Link-local IPv6 addresses
// need a zone and are not usable; entries without an address or a device ID
// are skipped.
func entryToFound(e *mdns.ServiceEntry) (found, bool) {
	var host string
	switch {
	case len(e.AddrV4) > 0:
		host = e.AddrV4.String()
	case len(e.AddrV6) > 0 && !e.AddrV6.IsLinkLocalUnicast():
		host = e.AddrV6.String()
	default:
		return found{}, false
	}
	txt := parseTXT(e.InfoFields)
	id := strings.ToUpper(txt["id"])
	if id == "" || e.Port <= 0 || e.Port > 65535 {
		return found{}, false
	}
	name := e.Name
	if i := strings.Index(name, "."+hapServiceName); i > 0 {
		name = name[:i]
	}
	name = strings.ReplaceAll(name, `\`, "")
	sf, _ := strconv.Atoi(txt["sf"])
	ci, _ := strconv.Atoi(txt["ci"])
	return found{ID: id, Name: name, Model: txt["md"], Host: host, Port: e.Port, Category: ci, Pairable: sf&1 == 1}, true
}

// browseHAP finds accessories by mDNS, sorted by name; duplicates (same ID)
// keep the first address seen. The search ends at the timeout or the context.
func browseHAP(ctx context.Context) ([]found, error) {
	entries := make(chan *mdns.ServiceEntry, 32)
	errc := make(chan error, 1)
	go func() {
		p := mdns.DefaultParams(hapServiceName)
		p.Entries, p.Timeout = entries, browseTimeout
		p.Logger = log.New(io.Discard, "", 0)
		errc <- mdns.Query(p)
		close(entries)
	}()
	var list []found
	for {
		select {
		case <-ctx.Done():
			go func() { // let the query finish, drain its channel
				for range entries {
				}
			}()
			return sortFound(list), ctx.Err()
		case e, ok := <-entries:
			if !ok {
				return sortFound(list), <-errc
			}
			if f, ok := entryToFound(e); ok {
				list = append(list, f)
			}
		}
	}
}

// sortFound sorts by name (case-insensitive), then ID, and drops repeated IDs.
func sortFound(list []found) []found {
	seen := map[string]bool{}
	out := make([]found, 0, len(list))
	for _, f := range list {
		if !seen[f.ID] {
			seen[f.ID] = true
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// privateHost reports whether host is a literal private, loopback or
// link-local address (the plugin only talks to the local network).
func privateHost(host string) bool {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()
}
