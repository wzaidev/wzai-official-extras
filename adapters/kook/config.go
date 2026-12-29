package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const (
	adapterName    = "kook"
	adapterVersion = "1.0.0"
)

type InstanceConfig struct {
	Name               string `json:"name"`
	Token              string `json:"token"`
	LegacyBotToken     string `json:"kook_bot_token"`
	APIBaseURL         string `json:"api_base_url"`
	GatewayURL         string `json:"gateway_url,omitempty"`
	ReconnectDelay     int    `json:"reconnect_delay"`
	LegacyReconnect    int    `json:"kook_reconnect_delay"`
	MaxReconnectDelay  int    `json:"max_reconnect_delay"`
	LegacyMaxReconnect int    `json:"kook_max_reconnect_delay"`
	HeartbeatInterval  int    `json:"heartbeat_interval"`
	LegacyHeartbeat    int    `json:"kook_heartbeat_interval"`
	HeartbeatTimeout   int    `json:"heartbeat_timeout"`
	LegacyHBTimeout    int    `json:"kook_heartbeat_timeout"`
	MaxUploadBytes     int64  `json:"max_upload_bytes"`
	RoleCacheTTL       int    `json:"role_cache_ttl"`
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
			"name":                "kook",
			"api_base_url":        "https://www.kookapp.cn",
			"reconnect_delay":     1,
			"max_reconnect_delay": 60,
			"heartbeat_interval":  30,
			"heartbeat_timeout":   6,
			"max_upload_bytes":    10485760,
			"role_cache_ttl":      300,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "kook",
				Description: "Unique instance name; also used as bot_id fallback."},
			{Key: "token", Label: "Bot token", Type: "secret", Required: true,
				Description: "KOOK bot token (sent as Authorization: Bot <token>)."},
			{Key: "api_base_url", Label: "API base URL", Type: "text", Default: "https://www.kookapp.cn",
				Description: "KOOK OpenAPI base URL."},
			{Key: "gateway_url", Label: "Gateway URL override", Type: "text",
				Description: "Optional fixed WebSocket gateway URL; normally discovered via /gateway/index."},
			{Key: "reconnect_delay", Label: "Reconnect delay (s)", Type: "number", Default: 1},
			{Key: "max_reconnect_delay", Label: "Max reconnect delay (s)", Type: "number", Default: 60},
			{Key: "heartbeat_interval", Label: "Heartbeat interval (s)", Type: "number", Default: 30},
			{Key: "heartbeat_timeout", Label: "Heartbeat timeout (s)", Type: "number", Default: 6},
			{Key: "max_upload_bytes", Label: "Max upload size (bytes)", Type: "number", Default: 10485760,
				Description: "Maximum bytes accepted for local/attachment media uploads via /api/v3/asset/create."},
			{Key: "role_cache_ttl", Label: "Guild role cache TTL (s)", Type: "number", Default: 300,
				Description: "Cache lifetime for GET /api/v3/guild/role/list lookups."},
		},
	}
}

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	if strings.TrimSpace(payload) == "" {
		return nil, fmt.Errorf("kook: adapters.kook.instances is required")
	}
	var env struct {
		Instances []InstanceConfig `json:"instances"`
	}
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		return nil, fmt.Errorf("kook: bad config: %w", err)
	}
	if len(env.Instances) == 0 {
		return nil, fmt.Errorf("kook: adapters.kook.instances is required")
	}
	seen := map[string]int{}
	for i := range env.Instances {
		c := &env.Instances[i]
		normalizeInstance(c, i)
		if err := validateInstance(*c, i); err != nil {
			return nil, err
		}
		if prev, ok := seen[c.Name]; ok {
			return nil, fmt.Errorf("kook: instances[%d].name %q duplicates instances[%d]", i, c.Name, prev)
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
	if c.Token == "" {
		c.Token = c.LegacyBotToken
	}
	c.Token = strings.TrimSpace(c.Token)
	if c.ReconnectDelay <= 0 {
		c.ReconnectDelay = c.LegacyReconnect
	}
	if c.ReconnectDelay <= 0 {
		c.ReconnectDelay = 1
	}
	if c.MaxReconnectDelay <= 0 {
		c.MaxReconnectDelay = c.LegacyMaxReconnect
	}
	if c.MaxReconnectDelay <= 0 {
		c.MaxReconnectDelay = 60
	}
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = c.LegacyHeartbeat
	}
	if c.HeartbeatInterval <= 0 {
		c.HeartbeatInterval = 30
	}
	if c.HeartbeatTimeout <= 0 {
		c.HeartbeatTimeout = c.LegacyHBTimeout
	}
	if c.HeartbeatTimeout <= 0 {
		c.HeartbeatTimeout = 6
	}
	if c.MaxUploadBytes <= 0 {
		c.MaxUploadBytes = 10 << 20
	}
	if c.RoleCacheTTL <= 0 {
		c.RoleCacheTTL = 300
	}
	if strings.TrimSpace(c.APIBaseURL) == "" {
		c.APIBaseURL = "https://www.kookapp.cn"
	}
	c.APIBaseURL = strings.TrimRight(strings.TrimSpace(c.APIBaseURL), "/")
	c.GatewayURL = strings.TrimSpace(c.GatewayURL)
}

func validateInstance(c InstanceConfig, index int) error {
	prefix := fmt.Sprintf("kook: instances[%d]", index)
	if c.Token == "" {
		return fmt.Errorf("%s.token is required", prefix)
	}
	if err := validateHTTPURL(c.APIBaseURL); err != nil {
		return fmt.Errorf("%s.api_base_url: %w", prefix, err)
	}
	if c.GatewayURL != "" {
		if !strings.HasPrefix(c.GatewayURL, "ws://") && !strings.HasPrefix(c.GatewayURL, "wss://") {
			return fmt.Errorf("%s.gateway_url must start with ws:// or wss://", prefix)
		}
	}
	if c.ReconnectDelay < 1 || c.MaxReconnectDelay < c.ReconnectDelay {
		return fmt.Errorf("%s reconnect delays are out of range", prefix)
	}
	if c.HeartbeatInterval < 1 {
		return fmt.Errorf("%s.heartbeat_interval must be >= 1", prefix)
	}
	if c.MaxUploadBytes < 1 || c.MaxUploadBytes > 64<<20 {
		return fmt.Errorf("%s.max_upload_bytes must be between 1 and 67108864", prefix)
	}
	return nil
}

func validateHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("must be a valid http(s) URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("must start with http:// or https://")
	}
	return nil
}
