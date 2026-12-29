package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	adapterName = "qqofficial"
	version     = "1.0.0"
)

// InstanceConfig is one QQ official bot instance.
type InstanceConfig struct {
	Name                     string `json:"name"`
	AppID                    string `json:"app_id"`
	AppSecret                string `json:"app_secret"`
	Sandbox                  bool   `json:"sandbox"`
	EnableGroupC2C           *bool  `json:"enable_group_c2c"`
	EnableGuildDirectMessage bool   `json:"enable_guild_direct_message"`
	BotID                    string `json:"bot_id"`
	Reconnect                *bool  `json:"reconnect"`
	ReconnectIntervalSeconds int64  `json:"reconnect_interval_seconds"`
	MediaMaxBytes            int64  `json:"media_max_bytes"`
	ProfileCacheSeconds      int64  `json:"profile_cache_seconds"`
	EnableProfileEnrichment  *bool  `json:"enable_profile_enrichment"`
}

func (c InstanceConfig) botID() string {
	if v := strings.TrimSpace(c.BotID); v != "" {
		return v
	}
	return strings.TrimSpace(c.AppID)
}

func (c InstanceConfig) groupC2CEnabled() bool {
	return c.EnableGroupC2C == nil || *c.EnableGroupC2C
}

func (c InstanceConfig) reconnectEnabled() bool {
	return c.Reconnect == nil || *c.Reconnect
}

func (c InstanceConfig) reconnectInterval() int64 {
	if c.ReconnectIntervalSeconds > 0 {
		return c.ReconnectIntervalSeconds
	}
	return 5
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

func (c InstanceConfig) profileEnrichmentEnabled() bool {
	return c.EnableProfileEnrichment == nil || *c.EnableProfileEnrichment
}

func (c InstanceConfig) intents() int {
	intents := 1 << 26 // INTERACTION
	intents |= 1 << 30 // PUBLIC_GUILD_MESSAGES
	if c.groupC2CEnabled() {
		intents |= 1 << 25 // PUBLIC_MESSAGES (group/C2C)
	}
	if c.EnableGuildDirectMessage {
		intents |= 1 << 12 // DIRECT_MESSAGE
	}
	return intents
}

// parseConfigPayload accepts {"instances":[...]}, a bare instances array, or
// an envelope that wraps the map in "config"/"qqofficial"/"adapters".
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
	for i := range instances {
		normalizeInstance(&instances[i])
		if err := validateInstance(instances[i], i, seen, seenBot); err != nil {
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
	// AstrBot uses appid/secret; accept them as aliases.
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
	if c.EnableGroupC2C == nil {
		v := true
		c.EnableGroupC2C = &v
	}
	if c.Reconnect == nil {
		v := true
		c.Reconnect = &v
	}
	if c.ReconnectIntervalSeconds == 0 {
		c.ReconnectIntervalSeconds = 5
	}
	if c.MediaMaxBytes == 0 {
		c.MediaMaxBytes = 10 << 20
	}
	if c.ProfileCacheSeconds == 0 {
		c.ProfileCacheSeconds = 600
	}
	if c.EnableProfileEnrichment == nil {
		v := true
		c.EnableProfileEnrichment = &v
	}
}

func validateInstance(c InstanceConfig, index int, seen, seenBot map[string]int) error {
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
	if c.ReconnectIntervalSeconds < 0 {
		return fmt.Errorf("%s.reconnect_interval_seconds must not be negative", prefix)
	}
	if c.MediaMaxBytes < 0 || c.MediaMaxBytes > 100<<20 {
		return fmt.Errorf("%s.media_max_bytes must be between 0 and %d", prefix, 100<<20)
	}
	if c.ProfileCacheSeconds < 0 {
		return fmt.Errorf("%s.profile_cache_seconds must not be negative", prefix)
	}
	botID := c.botID()
	if prev, ok := seenBot[botID]; ok {
		return fmt.Errorf("%s.bot_id %q duplicates instances[%d]", prefix, botID, prev)
	}
	seenBot[botID] = index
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
			"sandbox":                     false,
			"enable_group_c2c":            true,
			"enable_guild_direct_message": false,
			"reconnect":                   true,
			"reconnect_interval_seconds":  5,
			"media_max_bytes":             10 << 20,
			"profile_cache_seconds":       600,
			"enable_profile_enrichment":   true,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Required: true,
				Placeholder: "qq-main", Description: "Unique instance name."},
			{Key: "app_id", Label: "App ID", Type: "text", Required: true,
				Description: "QQ Open Platform bot AppID (AstrBot: appid)."},
			{Key: "app_secret", Label: "App Secret", Type: "secret", Required: true,
				Description: "QQ Open Platform bot AppSecret (AstrBot: secret)."},
			{Key: "sandbox", Label: "Sandbox", Type: "switch", Default: false,
				Description: "Use the QQ sandbox API/gateway domain."},
			{Key: "enable_group_c2c", Label: "Group / C2C messages", Type: "switch", Default: true,
				Description: "Subscribe to GROUP_AT_MESSAGE_CREATE / C2C_MESSAGE_CREATE."},
			{Key: "enable_guild_direct_message", Label: "Guild direct messages", Type: "switch", Default: false,
				Description: "Subscribe to DIRECT_MESSAGE_CREATE."},
			{Key: "reconnect", Label: "Reconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: 5},
			{Key: "media_max_bytes", Label: "Media size limit (bytes)", Type: "number", Default: 10 << 20,
				Description: "Maximum inbound/outbound media size accepted (default 10 MiB)."},
			{Key: "profile_cache_seconds", Label: "Profile cache TTL (s)", Type: "number", Default: 600,
				Description: "Cache lifetime for /v2/users/{id}/info lookups."},
			{Key: "enable_profile_enrichment", Label: "Profile enrichment", Type: "switch", Default: true,
				Description: "Fill missing sender nickname/role via the user info API (cached)."},
		},
	}
}
