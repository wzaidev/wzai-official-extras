package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const (
	adapterName    = "satori"
	adapterVersion = "1.0.0"
)

const (
	defaultSatoriEndpoint = "ws://localhost:5140/satori/v1/events"
	defaultSatoriAPIBase  = "http://localhost:5140/satori/v1"
)

type InstanceConfig struct {
	Name                 string `json:"name"`
	Endpoint             string `json:"endpoint"`
	LegacyEndpoint       string `json:"satori_endpoint"`
	APIBaseURL           string `json:"api_base_url"`
	LegacyAPIBaseURL     string `json:"satori_api_base_url"`
	Token                string `json:"token"`
	LegacyToken          string `json:"satori_token"`
	AutoReconnect        *bool  `json:"auto_reconnect"`
	LegacyAutoReconnect  *bool  `json:"satori_auto_reconnect"`
	HeartbeatInterval    int    `json:"heartbeat_interval"`
	LegacyHeartbeat      int    `json:"satori_heartbeat_interval"`
	ReconnectDelay       int    `json:"reconnect_delay"`
	LegacyReconnectDelay int    `json:"satori_reconnect_delay"`
	MaxUploadBytes       int64  `json:"max_upload_bytes"`
	CacheTTL             int    `json:"cache_ttl"`
}

type AdapterField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Type        string   `json:"type"`
	Required    bool     `json:"required,omitempty"`
	Default     any      `json:"default,omitempty"`
	Description string   `json:"description,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []string `json:"options,omitempty"`
}

type AdapterSchema struct {
	AdapterFields   []AdapterField `json:"adapter_fields,omitempty"`
	InstanceFields  []AdapterField `json:"instance_fields"`
	InstanceDefault map[string]any `json:"instance_default,omitempty"`
}

func adapterSchema() AdapterSchema {
	return AdapterSchema{
		InstanceDefault: map[string]any{
			"name":               "satori",
			"endpoint":           defaultSatoriEndpoint,
			"api_base_url":       defaultSatoriAPIBase,
			"auto_reconnect":     true,
			"heartbeat_interval": 10,
			"reconnect_delay":    5,
			"max_upload_bytes":   10485760,
			"cache_ttl":          300,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "satori"},
			{Key: "endpoint", Label: "Event WebSocket endpoint", Type: "text", Required: true,
				Default: defaultSatoriEndpoint, Placeholder: defaultSatoriEndpoint,
				Description: "Satori event WebSocket URL (ws:// or wss://)."},
			{Key: "api_base_url", Label: "HTTP API base URL", Type: "text",
				Default: defaultSatoriAPIBase, Placeholder: defaultSatoriAPIBase,
				Description: "Satori HTTP API base URL (for message.create / message.delete)."},
			{Key: "token", Label: "Token", Type: "secret",
				Description: "Satori access token (sent in IDENTIFY and bearer auth)."},
			{Key: "auto_reconnect", Label: "Auto reconnect", Type: "switch", Default: true},
			{Key: "heartbeat_interval", Label: "Heartbeat interval (s)", Type: "number", Default: 10},
			{Key: "reconnect_delay", Label: "Reconnect delay (s)", Type: "number", Default: 5},
			{Key: "max_upload_bytes", Label: "Max upload size (bytes)", Type: "number", Default: 10485760,
				Description: "Maximum bytes accepted for /upload media uploads."},
			{Key: "cache_ttl", Label: "Info cache TTL (s)", Type: "number", Default: 300,
				Description: "Cache lifetime for guild/member.list lookups."},
		},
	}
}

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	if strings.TrimSpace(payload) == "" {
		return nil, fmt.Errorf("satori: adapters.satori.instances is required")
	}
	var env struct {
		Instances []InstanceConfig `json:"instances"`
	}
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		return nil, fmt.Errorf("satori: bad config: %w", err)
	}
	if len(env.Instances) == 0 {
		return nil, fmt.Errorf("satori: adapters.satori.instances is required")
	}
	seen := map[string]int{}
	for i := range env.Instances {
		c := &env.Instances[i]
		normalizeInstance(c, i)
		if err := validateInstance(*c, i); err != nil {
			return nil, err
		}
		if prev, ok := seen[c.Name]; ok {
			return nil, fmt.Errorf("satori: instances[%d].name %q duplicates instances[%d]", i, c.Name, prev)
		}
		seen[c.Name] = i
	}
	return env.Instances, nil
}

func normalizeInstance(c *InstanceConfig, index int) {
	if strings.TrimSpace(c.Name) == "" {
		if index == 0 {
			c.Name = adapterName
		} else {
			c.Name = fmt.Sprintf("%s-%d", adapterName, index+1)
		}
	}
	c.Name = strings.TrimSpace(c.Name)
	if strings.TrimSpace(c.Endpoint) == "" {
		c.Endpoint = c.LegacyEndpoint
	}
	if strings.TrimSpace(c.Endpoint) == "" {
		c.Endpoint = defaultSatoriEndpoint
	}
	c.Endpoint = strings.TrimSpace(c.Endpoint)
	if strings.TrimSpace(c.APIBaseURL) == "" {
		c.APIBaseURL = c.LegacyAPIBaseURL
	}
	if strings.TrimSpace(c.APIBaseURL) == "" {
		c.APIBaseURL = defaultSatoriAPIBase
	}
	c.APIBaseURL = strings.TrimRight(strings.TrimSpace(c.APIBaseURL), "/")
	if c.Token == "" {
		c.Token = c.LegacyToken
	}
	c.Token = strings.TrimSpace(c.Token)
	autoReconnect := true
	if c.AutoReconnect != nil {
		autoReconnect = *c.AutoReconnect
	} else if c.LegacyAutoReconnect != nil {
		autoReconnect = *c.LegacyAutoReconnect
	}
	c.AutoReconnect = &autoReconnect
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = c.LegacyHeartbeat
	}
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = 10
	}
	if c.HeartbeatInterval < 1 {
		c.HeartbeatInterval = 1
	}
	if c.ReconnectDelay <= 0 {
		c.ReconnectDelay = c.LegacyReconnectDelay
	}
	if c.ReconnectDelay <= 0 {
		c.ReconnectDelay = 5
	}
	if c.ReconnectDelay < 1 {
		c.ReconnectDelay = 1
	}
	if c.MaxUploadBytes <= 0 {
		c.MaxUploadBytes = 10 << 20
	}
	if c.CacheTTL <= 0 {
		c.CacheTTL = 300
	}
}

func validateInstance(c InstanceConfig, index int) error {
	prefix := fmt.Sprintf("satori: instances[%d]", index)
	if !strings.HasPrefix(c.Endpoint, "ws://") && !strings.HasPrefix(c.Endpoint, "wss://") {
		return fmt.Errorf("%s.endpoint must start with ws:// or wss://", prefix)
	}
	if _, err := url.ParseRequestURI(c.Endpoint); err != nil {
		return fmt.Errorf("%s.endpoint is not a valid URL", prefix)
	}
	u, err := url.Parse(c.APIBaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%s.api_base_url must be a valid http(s) URL", prefix)
	}
	if c.MaxUploadBytes < 1 || c.MaxUploadBytes > 64<<20 {
		return fmt.Errorf("%s.max_upload_bytes must be between 1 and 67108864", prefix)
	}
	return nil
}
