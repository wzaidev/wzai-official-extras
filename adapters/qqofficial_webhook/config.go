package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	adapterName = "qqofficial_webhook"
	version     = "1.0.0"
)

// InstanceConfig is one QQ official webhook bot instance.
type InstanceConfig struct {
	Name                string `json:"name"`
	AppID               string `json:"app_id"`
	AppSecret           string `json:"app_secret"`
	Sandbox             bool   `json:"sandbox"`
	Host                string `json:"host"`
	Port                int    `json:"port"`
	Path                string `json:"path"`
	BotID               string `json:"bot_id"`
	ReplayWindowSeconds int64  `json:"replay_window_seconds"`
	MediaMaxBytes       int64  `json:"media_max_bytes"`
	ProfileCacheSeconds int64  `json:"profile_cache_seconds"`
}

func (c InstanceConfig) replayWindowSeconds() int64 {
	if c.ReplayWindowSeconds > 0 {
		return c.ReplayWindowSeconds
	}
	return 300
}

func (c InstanceConfig) mediaMaxBytes() int64 {
	if c.MediaMaxBytes > 0 {
		return c.MediaMaxBytes
	}
	return 10 << 20
}

func (c InstanceConfig) profileCacheSeconds() int64 {
	if c.ProfileCacheSeconds > 0 {
		return c.ProfileCacheSeconds
	}
	return 600
}

func (c InstanceConfig) botID() string {
	if v := strings.TrimSpace(c.BotID); v != "" {
		return v
	}
	return strings.TrimSpace(c.AppID)
}

func (c InstanceConfig) listenAddr() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// parseConfigPayload accepts {"instances":[...]}, a bare instances array, or
// an envelope that wraps the map in "config"/"qqofficial_webhook"/"adapters".
func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("%s: config.adapters.%s.instances is required", adapterName, adapterName)
	}
	if trimmed[0] == '[' {
		var rawInstances []map[string]any
		if err := json.Unmarshal([]byte(trimmed), &rawInstances); err != nil {
			return nil, fmt.Errorf("%s: bad config: %w", adapterName, err)
		}
		encoded, _ := json.Marshal(map[string]any{"instances": rawInstances})
		raw := map[string]any{}
		_ = json.Unmarshal(encoded, &raw)
		return parseConfig(raw)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, fmt.Errorf("%s: bad config: %w", adapterName, err)
	}
	if _, ok := raw["instances"]; !ok {
		if cfg, ok := raw["config"].(map[string]any); ok {
			if _, ok := cfg["instances"]; ok {
				return parseConfig(cfg)
			}
		}
		if g, ok := raw[adapterName].(map[string]any); ok {
			return parseConfig(g)
		}
		if adapters, ok := raw["adapters"].(map[string]any); ok {
			if g, ok := adapters[adapterName].(map[string]any); ok {
				return parseConfig(g)
			}
		}
	}
	return parseConfig(raw)
}

func parseConfig(raw map[string]any) ([]InstanceConfig, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: config.adapters.%s.instances is required", adapterName, adapterName)
	}
	rawInstances, ok := raw["instances"].([]any)
	if !ok || len(rawInstances) == 0 {
		return nil, fmt.Errorf("%s: config.adapters.%s.instances is required", adapterName, adapterName)
	}
	instances := make([]InstanceConfig, 0, len(rawInstances))
	for i, item := range rawInstances {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: instances[%d] must be an object", adapterName, i)
		}
		cfg, err := decodeInstance(m)
		if err != nil {
			return nil, fmt.Errorf("%s: instances[%d]: %w", adapterName, i, err)
		}
		instances = append(instances, cfg)
	}
	seen := map[string]int{}
	seenBot := map[string]int{}
	seenAddr := map[string]int{}
	for i := range instances {
		normalizeInstance(&instances[i])
		if err := validateInstance(instances[i], i, seen, seenBot, seenAddr); err != nil {
			return nil, err
		}
	}
	return instances, nil
}

func decodeInstance(m map[string]any) (InstanceConfig, error) {
	copyMap := make(map[string]any, len(m))
	for k, v := range m {
		copyMap[k] = v
	}
	if v, ok := copyMap["app_id"]; !ok || strings.TrimSpace(toString(v)) == "" {
		if alias, ok := copyMap["appid"]; ok {
			copyMap["app_id"] = alias
		}
	}
	if v, ok := copyMap["app_secret"]; !ok || strings.TrimSpace(toString(v)) == "" {
		if alias, ok := copyMap["secret"]; ok {
			copyMap["app_secret"] = alias
		}
	}
	if v, ok := copyMap["host"]; !ok || strings.TrimSpace(toString(v)) == "" {
		if alias, ok := copyMap["callback_server_host"]; ok {
			copyMap["host"] = alias
		}
	}
	if v, ok := copyMap["port"]; ok {
		// Accept numeric strings such as "6196".
		if s, ok := v.(string); ok {
			var p int
			if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d", &p); err == nil {
				copyMap["port"] = p
			}
		}
	}
	encoded, err := json.Marshal(copyMap)
	if err != nil {
		return InstanceConfig{}, err
	}
	var cfg InstanceConfig
	if err := json.Unmarshal(encoded, &cfg); err != nil {
		return InstanceConfig{}, err
	}
	return cfg, nil
}

func normalizeInstance(c *InstanceConfig) {
	c.Name = strings.TrimSpace(c.Name)
	c.AppID = strings.TrimSpace(c.AppID)
	c.AppSecret = strings.TrimSpace(c.AppSecret)
	c.BotID = strings.TrimSpace(c.BotID)
	c.Host = strings.TrimSpace(c.Host)
	c.Path = strings.TrimSpace(c.Path)
	if c.Host == "" {
		c.Host = "0.0.0.0"
	}
	if c.Path == "" {
		c.Path = "/astrbot-qo-webhook/callback"
	}
	if c.ReplayWindowSeconds == 0 {
		c.ReplayWindowSeconds = 300
	}
	if c.MediaMaxBytes == 0 {
		c.MediaMaxBytes = 10 << 20
	}
	if c.ProfileCacheSeconds == 0 {
		c.ProfileCacheSeconds = 600
	}
}

func validateInstance(c InstanceConfig, index int, seen, seenBot, seenAddr map[string]int) error {
	prefix := fmt.Sprintf("%s: instances[%d]", adapterName, index)
	if c.Name == "" {
		return fmt.Errorf("%s.name is required", prefix)
	}
	if err := validateInstanceName(c.Name); err != nil {
		return fmt.Errorf("%s.name: %w", prefix, err)
	}
	if prev, ok := seen[c.Name]; ok {
		return fmt.Errorf("%s.name %q duplicates instances[%d]", prefix, c.Name, prev)
	}
	seen[c.Name] = index
	if c.AppID == "" {
		return fmt.Errorf("%s.app_id is required", prefix)
	}
	if c.AppSecret == "" {
		return fmt.Errorf("%s.app_secret is required", prefix)
	}
	if c.Port < 0 || c.Port > 65535 {
		return fmt.Errorf("%s.port must be between 0 and 65535", prefix)
	}
	if c.ReplayWindowSeconds < 0 || c.ReplayWindowSeconds > 3600 {
		return fmt.Errorf("%s.replay_window_seconds must be between 0 and 3600", prefix)
	}
	if c.MediaMaxBytes < 0 || c.MediaMaxBytes > 100<<20 {
		return fmt.Errorf("%s.media_max_bytes must be between 0 and %d", prefix, 100<<20)
	}
	if c.ProfileCacheSeconds < 0 {
		return fmt.Errorf("%s.profile_cache_seconds must not be negative", prefix)
	}
	if !strings.HasPrefix(c.Path, "/") {
		return fmt.Errorf("%s.path must start with /", prefix)
	}
	if strings.ContainsAny(c.Path, " \t\r\n?#") {
		return fmt.Errorf("%s.path must not contain whitespace, query, or fragment", prefix)
	}
	if c.Host == "" {
		return fmt.Errorf("%s.host is required", prefix)
	}
	botID := c.botID()
	if prev, ok := seenBot[botID]; ok {
		return fmt.Errorf("%s.bot_id %q duplicates instances[%d]", prefix, botID, prev)
	}
	seenBot[botID] = index
	addr := c.listenAddr()
	if c.Port != 0 {
		if prev, ok := seenAddr[addr]; ok {
			return fmt.Errorf("%s listen address %q duplicates instances[%d]", prefix, addr, prev)
		}
		seenAddr[addr] = index
	}
	return nil
}

func validateInstanceName(name string) error {
	if name == "." || name == ".." {
		return errors.New("must not be . or ..")
	}
	if strings.ContainsAny(name, `/\\:*?"<>|`) {
		return errors.New("must not contain path separators or reserved filename characters")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return fmt.Sprintf("%.0f", x)
	case int:
		return fmt.Sprintf("%d", x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

// ---- adapter schema (mirrors core.AdapterSchema JSON) ----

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
			"sandbox":               false,
			"host":                  "0.0.0.0",
			"port":                  6196,
			"path":                  "/astrbot-qo-webhook/callback",
			"replay_window_seconds": 300,
			"media_max_bytes":       10 << 20,
			"profile_cache_seconds": 600,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Required: true,
				Placeholder: "qq-webhook", Description: "Unique instance name."},
			{Key: "app_id", Label: "App ID", Type: "text", Required: true,
				Description: "QQ Open Platform bot AppID (AstrBot: appid)."},
			{Key: "app_secret", Label: "App Secret", Type: "secret", Required: true,
				Description: "QQ Open Platform bot AppSecret; also used as the Ed25519 webhook signature key (AstrBot: secret)."},
			{Key: "sandbox", Label: "Sandbox", Type: "switch", Default: false,
				Description: "Use the QQ sandbox REST domain for outbound messages."},
			{Key: "host", Label: "Listen host", Type: "text", Default: "0.0.0.0",
				Description: "Webhook callback listen address (AstrBot: callback_server_host)."},
			{Key: "port", Label: "Listen port", Type: "number", Default: 6196,
				Description: "Webhook callback listen port (AstrBot: port)."},
			{Key: "path", Label: "Callback path", Type: "text", Default: "/astrbot-qo-webhook/callback",
				Description: "HTTP POST callback path."},
			{Key: "replay_window_seconds", Label: "Signature replay window (s)", Type: "number", Default: 300,
				Description: "Reject signed callbacks whose timestamp is outside this window and cache signatures/event IDs."},
			{Key: "media_max_bytes", Label: "Media size limit (bytes)", Type: "number", Default: 10 << 20,
				Description: "Maximum media/attachment size accepted (default 10 MiB)."},
			{Key: "profile_cache_seconds", Label: "Profile cache TTL (s)", Type: "number", Default: 600,
				Description: "Cache lifetime for /v2/users/{id}/info lookups."},
		},
	}
}
