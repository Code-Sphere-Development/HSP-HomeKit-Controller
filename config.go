package main

import (
	"encoding/json"
	"fmt"
)

const (
	defaultPollSeconds = 30
	minPollSeconds     = 5
	maxPollSeconds     = 3600
)

// config is the plugin configuration (plugin/schema.json).
type config struct {
	// PollSeconds is how often characteristics without event support are read.
	PollSeconds int `json:"poll_seconds"`
}

// parseConfig reads the configuration; empty input gives the defaults.
func parseConfig(raw json.RawMessage) (config, error) {
	cfg := config{PollSeconds: defaultPollSeconds}
	if len(raw) == 0 || string(raw) == "null" {
		return cfg, nil
	}
	var in struct {
		PollSeconds *int `json:"poll_seconds"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return cfg, fmt.Errorf("configuration is not valid JSON: %w", err)
	}
	if in.PollSeconds != nil {
		if *in.PollSeconds < minPollSeconds || *in.PollSeconds > maxPollSeconds {
			return cfg, fmt.Errorf("poll_seconds must be between %d and %d", minPollSeconds, maxPollSeconds)
		}
		cfg.PollSeconds = *in.PollSeconds
	}
	return cfg, nil
}
