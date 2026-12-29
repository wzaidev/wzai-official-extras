package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	adapterName = "dingtalk"
	version     = "1.0.0"
)

// InstanceConfig is one DingTalk robot instance using Stream mode.
type InstanceConfig struct {
	Name                     string `json:"name"`
	ClientID                 string `json:"client_id"`
	ClientSecret             string `json:"client_secret"`
	RobotCode                string `json:"robot_code"`
	Markdown                 bool   `json:"markdown"`
	BotID                    string `json:"bot_id"`
	Reconnect                *bool  `json:"reconnect"`
	ReconnectIntervalSeconds int64  `json:"reconnect_interval_seconds"`
	EnableEvents             *bool  `json:"enable_events"`
	DownloadInboundMedia     *bool  `json:"download_inbound_media"`
	MediaMaxBytes            int64  `json:"media_max_bytes"`
}

func (c InstanceConfig) botID() string {
	if v := strings.TrimSpace(c.BotID); v != "" {
		return v
	}
	return strings.TrimSpace(c.ClientID)
}

func (c InstanceConfig) robotCode() string {
	if v := strings.TrimSpace(c.RobotCode); v != "" {
		return v
	}
	return strings.TrimSpace(c.ClientID)
}

func (c InstanceConfig) reconnectEnabled() bool {
	return c.Reconnect == nil || *c.Reconnect
}

func (c InstanceConfig) reconnectInterval() int64 {
	if c.ReconnectIntervalSeconds > 0 {
		return c.ReconnectIntervalSeconds
	}
	return 10
}

func (c InstanceConfig) eventsEnabled() bool {
	return c.EnableEvents == nil || *c.EnableEvents
}

func (c InstanceConfig) downloadInboundMedia() bool {
	return c.DownloadInboundMedia == nil || *c.DownloadInboundMedia
}

func (c InstanceConfig) mediaMaxBytes() int64 {
	if c.MediaMaxBytes > 0 {
		return c.MediaMaxBytes
	}
	return 10 << 20
}

// parseConfigPayload accepts {"instances":[...]}, a bare instances array, or
// an envelope that wraps the map in "config"/"dingtalk"/"adapters".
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
	if v, ok := copyMap["client_id"]; !ok || strings.TrimSpace(toString(v)) == "" {
		if alias, ok := copyMap["app_key"]; ok {
			copyMap["client_id"] = alias
		}
	}
	if v, ok := copyMap["client_secret"]; !ok || strings.TrimSpace(toString(v)) == "" {
		if alias, ok := copyMap["app_secret"]; ok {
			copyMap["client_secret"] = alias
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
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.ClientSecret = strings.TrimSpace(c.ClientSecret)
	c.RobotCode = strings.TrimSpace(c.RobotCode)
	c.BotID = strings.TrimSpace(c.BotID)
	if c.Reconnect == nil {
		v := true
		c.Reconnect = &v
	}
	if c.ReconnectIntervalSeconds == 0 {
		c.ReconnectIntervalSeconds = 10
	}
	if c.EnableEvents == nil {
		v := true
		c.EnableEvents = &v
	}
	if c.DownloadInboundMedia == nil {
		v := true
		c.DownloadInboundMedia = &v
	}
	if c.MediaMaxBytes == 0 {
		c.MediaMaxBytes = 10 << 20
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
	if c.ClientID == "" {
		return fmt.Errorf("%s.client_id is required", prefix)
	}
	if c.ClientSecret == "" {
		return fmt.Errorf("%s.client_secret is required", prefix)
	}
	if c.ReconnectIntervalSeconds < 0 {
		return fmt.Errorf("%s.reconnect_interval_seconds must not be negative", prefix)
	}
	if c.MediaMaxBytes < 0 || c.MediaMaxBytes > 100<<20 {
		return fmt.Errorf("%s.media_max_bytes must be between 0 and %d", prefix, 100<<20)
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
			"markdown":                   false,
			"reconnect":                  true,
			"reconnect_interval_seconds": 10,
			"enable_events":              true,
			"download_inbound_media":     true,
			"media_max_bytes":            10 << 20,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Required: true,
				Placeholder: "ding-main", Description: "Unique instance name."},
			{Key: "client_id", Label: "Client ID (AppKey)", Type: "text", Required: true,
				Description: "DingTalk robot app ClientID/AppKey (AstrBot: client_id)."},
			{Key: "client_secret", Label: "Client Secret (AppSecret)", Type: "secret", Required: true,
				Description: "DingTalk robot app ClientSecret/AppSecret (AstrBot: client_secret)."},
			{Key: "robot_code", Label: "Robot code", Type: "text",
				Description: "Robot code used for sending; defaults to client_id."},
			{Key: "markdown", Label: "Use markdown", Type: "switch", Default: false,
				Description: "Send sampleMarkdown instead of sampleText."},
			{Key: "reconnect", Label: "Reconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Initial reconnect delay (s)", Type: "number", Default: 10},
			{Key: "enable_events", Label: "Subscribe event topics", Type: "switch", Default: true,
				Description: "Subscribe to EVENT topic frames and convert them to host events."},
			{Key: "download_inbound_media", Label: "Download inbound media", Type: "switch", Default: true,
				Description: "Resolve downloadCode/fileKey via the robot media API and attach URL/base64 metadata."},
			{Key: "media_max_bytes", Label: "Media size limit (bytes)", Type: "number", Default: 10 << 20,
				Description: "Maximum inbound/outbound media size accepted (default 10 MiB)."},
		},
	}
}
