package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	adapterName        = "mattermost"
	version            = "1.0.0"
	adapterDescription = "Mattermost adapter (WebSocket + REST v4, ported from AstrBot)"
)

// InstanceConfig mirrors the core AstrBot Mattermost platform config.
// Short aliases (url / token / team) are also accepted.
type InstanceConfig struct {
	Name               string `json:"name"`
	MattermostURL      string `json:"mattermost_url"`
	URL                string `json:"url"`
	MattermostBotToken string `json:"mattermost_bot_token"`
	Token              string `json:"token"`
	MattermostTeam     string `json:"mattermost_team"`
	Team               string `json:"team"`

	ReconnectDelay *float64 `json:"mattermost_reconnect_delay"`

	Reconnect                *bool `json:"reconnect"`
	ReconnectIntervalSeconds int64 `json:"reconnect_interval_seconds"`
}

func (c InstanceConfig) reconnectEnabled() bool {
	return c.Reconnect == nil || *c.Reconnect
}

func (c InstanceConfig) reconnectInterval() time.Duration {
	if c.ReconnectIntervalSeconds <= 0 {
		return 5 * time.Second
	}
	return time.Duration(c.ReconnectIntervalSeconds) * time.Second
}

func normalizeInstance(c *InstanceConfig, index int) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		c.Name = defaultInstanceName(adapterName, index)
	}
	c.MattermostURL = strings.TrimRight(strings.TrimSpace(firstNonEmpty(c.MattermostURL, c.URL)), "/")
	c.MattermostBotToken = strings.TrimSpace(firstNonEmpty(c.MattermostBotToken, c.Token))
	c.MattermostTeam = strings.TrimSpace(firstNonEmpty(c.MattermostTeam, c.Team))
	if c.ReconnectIntervalSeconds <= 0 {
		secs := int64(5)
		if c.ReconnectDelay != nil && *c.ReconnectDelay > 0 {
			secs = int64(math.Ceil(*c.ReconnectDelay))
			if secs < 1 {
				secs = 1
			}
		}
		c.ReconnectIntervalSeconds = secs
	}
}

func validateInstance(c InstanceConfig, index int, seen map[string]int) error {
	prefix := fmt.Sprintf("%s: instances[%d]", adapterName, index)
	if c.Name == "" {
		return fmt.Errorf("%s.name is required", prefix)
	}
	if err := validateInstanceName(adapterName, c.Name); err != nil {
		return fmt.Errorf("%s.name: %w", prefix, err)
	}
	if prev, ok := seen[c.Name]; ok {
		return fmt.Errorf("%s.name %q duplicates instances[%d]", prefix, c.Name, prev)
	}
	seen[c.Name] = index
	if c.MattermostURL == "" {
		return fmt.Errorf("%s.mattermost_url is required", prefix)
	}
	if !isHTTPURL(c.MattermostURL) {
		return fmt.Errorf("%s.mattermost_url must be a valid http(s) URL", prefix)
	}
	if c.MattermostBotToken == "" {
		return fmt.Errorf("%s.mattermost_bot_token is required", prefix)
	}
	if strings.ContainsAny(c.MattermostBotToken, " \t\r\n") {
		return fmt.Errorf("%s.mattermost_bot_token must not contain whitespace", prefix)
	}
	if c.ReconnectDelay != nil && (math.IsNaN(*c.ReconnectDelay) || math.IsInf(*c.ReconnectDelay, 0) || *c.ReconnectDelay < 0) {
		return fmt.Errorf("%s.mattermost_reconnect_delay must be a non-negative number", prefix)
	}
	if c.ReconnectIntervalSeconds < 0 {
		return fmt.Errorf("%s.reconnect_interval_seconds must not be negative", prefix)
	}
	return nil
}

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	items, err := decodeInstancePayloads(adapterName, payload)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%s: instances is required", adapterName)
	}
	seen := map[string]int{}
	out := make([]InstanceConfig, 0, len(items))
	for i, raw := range items {
		var c InstanceConfig
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, fmt.Errorf("%s: instances[%d]: %w", adapterName, i, err)
		}
		normalizeInstance(&c, i)
		if err := validateInstance(c, i, seen); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func adapterSchema() AdapterSchema {
	return AdapterSchema{
		InstanceDefault: map[string]any{
			"mattermost_reconnect_delay": 5,
			"reconnect":                  true,
			"reconnect_interval_seconds": 5,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "mm-main",
				Description: "Unique instance name (defaults to mattermost for a single unnamed instance)"},
			{Key: "mattermost_url", Label: "Mattermost URL", Type: "text", Required: true,
				Placeholder: "https://chat.example.com",
				Description: "Mattermost server base URL (http/https). Aliases: url"},
			{Key: "mattermost_bot_token", Label: "Bot Token", Type: "secret", Required: true,
				Description: "Mattermost bot account access token. Alias: token"},
			{Key: "mattermost_team", Label: "Team", Type: "text",
				Description: "Optional team identifier/name stored for reference (alias: team)"},
			{Key: "mattermost_reconnect_delay", Label: "Reconnect delay (s)", Type: "number", Default: 5,
				Description: "WebSocket reconnect delay in seconds"},
			{Key: "reconnect", Label: "Reconnect on disconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: 5},
		},
	}
}
