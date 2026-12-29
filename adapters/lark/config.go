package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

const (
	adapterName = "lark"
	version     = "1.0.0"
)

const (
	defaultLarkDomain = "https://open.feishu.cn"
	defaultLarkPath   = "/lark/webhook"
)

// InstanceConfig is one Feishu/Lark bot instance using webhook event callbacks.
type InstanceConfig struct {
	Name              string `json:"name"`
	AppID             string `json:"app_id"`
	AppSecret         string `json:"app_secret"`
	VerificationToken string `json:"verification_token"`
	EncryptKey        string `json:"encrypt_key"`
	Domain            string `json:"domain"`
	Host              string `json:"host"`
	Port              int    `json:"port"`
	Path              string `json:"path"`
	BotID             string `json:"bot_id"`
	BotOpenID         string `json:"bot_open_id"`
	ConnectionMode    string `json:"connection_mode"`
	DownloadDir       string `json:"download_dir"`
	AutoDownloadMedia *bool  `json:"auto_download_media"`
	EnrichUserNames   *bool  `json:"enrich_user_names"`
	UserCacheSeconds  int64  `json:"user_cache_seconds"`
	MaxDownloadBytes  int64  `json:"max_download_bytes"`
}

func (c InstanceConfig) connectionMode() string {
	v := strings.ToLower(strings.TrimSpace(c.ConnectionMode))
	if v == "" {
		return "webhook"
	}
	if v == "ws" {
		return "socket"
	}
	return v
}

func (c InstanceConfig) webhookEnabled() bool {
	m := c.connectionMode()
	return m == "webhook" || m == "both"
}

func (c InstanceConfig) socketEnabled() bool {
	m := c.connectionMode()
	return m == "socket" || m == "both"
}

func (c InstanceConfig) autoDownloadMedia() bool {
	return c.AutoDownloadMedia != nil && *c.AutoDownloadMedia
}

func (c InstanceConfig) enrichUserNames() bool {
	return c.EnrichUserNames != nil && *c.EnrichUserNames
}

func (c InstanceConfig) userCacheSeconds() int64 {
	if c.UserCacheSeconds > 0 {
		return c.UserCacheSeconds
	}
	return 600
}

func (c InstanceConfig) maxDownloadBytes() int64 {
	if c.MaxDownloadBytes > 0 {
		return c.MaxDownloadBytes
	}
	return 10 << 20
}

func (c InstanceConfig) botID() string {
	if v := strings.TrimSpace(c.BotID); v != "" {
		return v
	}
	return strings.TrimSpace(c.AppID)
}

func (c InstanceConfig) domainURL() string {
	if v := strings.TrimSpace(c.Domain); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultLarkDomain
}

func (c InstanceConfig) listenAddr() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// parseConfigPayload accepts {"instances":[...]}, a bare instances array, or
// an envelope that wraps the map in "config"/"lark"/"adapters".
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
	if v, ok := copyMap["verification_token"]; !ok || strings.TrimSpace(toString(v)) == "" {
		if alias, ok := copyMap["lark_verification_token"]; ok {
			copyMap["verification_token"] = alias
		}
	}
	if v, ok := copyMap["encrypt_key"]; !ok || strings.TrimSpace(toString(v)) == "" {
		if alias, ok := copyMap["lark_encrypt_key"]; ok {
			copyMap["encrypt_key"] = alias
		}
	}
	if v, ok := copyMap["port"]; ok {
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
	c.VerificationToken = strings.TrimSpace(c.VerificationToken)
	c.EncryptKey = strings.TrimSpace(c.EncryptKey)
	c.Domain = strings.TrimSpace(c.Domain)
	c.Host = strings.TrimSpace(c.Host)
	c.Path = strings.TrimSpace(c.Path)
	c.BotID = strings.TrimSpace(c.BotID)
	c.BotOpenID = strings.TrimSpace(c.BotOpenID)
	c.ConnectionMode = strings.ToLower(strings.TrimSpace(c.ConnectionMode))
	if c.ConnectionMode == "ws" {
		c.ConnectionMode = "socket"
	}
	if c.ConnectionMode == "" {
		c.ConnectionMode = "webhook"
	}
	c.DownloadDir = strings.TrimSpace(c.DownloadDir)
	if c.AutoDownloadMedia == nil {
		v := false
		c.AutoDownloadMedia = &v
	}
	if c.EnrichUserNames == nil {
		v := false
		c.EnrichUserNames = &v
	}
	if c.UserCacheSeconds == 0 {
		c.UserCacheSeconds = 600
	}
	if c.MaxDownloadBytes == 0 {
		c.MaxDownloadBytes = 10 << 20
	}
	if c.Domain == "" {
		c.Domain = defaultLarkDomain
	}
	if c.Host == "" {
		c.Host = "0.0.0.0"
	}
	if c.Path == "" {
		c.Path = defaultLarkPath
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
	if c.Domain != "" {
		u, err := url.Parse(c.Domain)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%s.domain must be a valid http(s) URL", prefix)
		}
	}
	if c.Port < 0 || c.Port > 65535 {
		return fmt.Errorf("%s.port must be between 0 and 65535", prefix)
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
	switch c.connectionMode() {
	case "webhook", "socket", "both":
	default:
		return fmt.Errorf("%s.connection_mode must be webhook, socket, or both", prefix)
	}
	if c.MaxDownloadBytes < 0 || c.MaxDownloadBytes > 100<<20 {
		return fmt.Errorf("%s.max_download_bytes must be between 0 and %d", prefix, 100<<20)
	}
	if c.UserCacheSeconds < 0 {
		return fmt.Errorf("%s.user_cache_seconds must not be negative", prefix)
	}
	if c.DownloadDir != "" {
		if strings.ContainsRune(c.DownloadDir, 0) {
			return fmt.Errorf("%s.download_dir contains invalid character", prefix)
		}
	}
	botID := c.botID()
	if prev, ok := seenBot[botID]; ok {
		return fmt.Errorf("%s.bot_id %q duplicates instances[%d]", prefix, botID, prev)
	}
	seenBot[botID] = index
	if c.Port != 0 && c.webhookEnabled() {
		addr := c.listenAddr()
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
			"domain":              defaultLarkDomain,
			"host":                "0.0.0.0",
			"port":                8080,
			"path":                defaultLarkPath,
			"connection_mode":     "webhook",
			"auto_download_media": false,
			"enrich_user_names":   false,
			"user_cache_seconds":  600,
			"max_download_bytes":  10 << 20,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Required: true,
				Placeholder: "lark-main", Description: "Unique instance name."},
			{Key: "app_id", Label: "App ID", Type: "text", Required: true,
				Description: "Feishu/Lark open platform App ID."},
			{Key: "app_secret", Label: "App Secret", Type: "secret", Required: true,
				Description: "Feishu/Lark open platform App Secret."},
			{Key: "verification_token", Label: "Verification Token", Type: "secret",
				Description: "Event subscription Verification Token; verified when configured (AstrBot: lark_verification_token)."},
			{Key: "encrypt_key", Label: "Encrypt Key", Type: "secret",
				Description: "Event subscription Encrypt Key; enables AES-256-CBC decryption and signature verification (AstrBot: lark_encrypt_key)."},
			{Key: "domain", Label: "Open platform domain", Type: "text", Default: defaultLarkDomain,
				Description: "Use https://open.feishu.cn (Feishu) or https://open.larksuite.com (Lark)."},
			{Key: "host", Label: "Listen host", Type: "text", Default: "0.0.0.0"},
			{Key: "port", Label: "Listen port", Type: "number", Default: 8080},
			{Key: "path", Label: "Callback path", Type: "text", Default: defaultLarkPath},
			{Key: "bot_open_id", Label: "Bot open_id", Type: "text",
				Description: "Optional; auto-detected via /open-apis/bot/v3/info after startup."},
			{Key: "connection_mode", Label: "Connection mode", Type: "select", Default: "webhook", Options: []string{"webhook", "socket", "both"},
				Description: "webhook, long-connection WebSocket (socket), or both."},
			{Key: "download_dir", Label: "Media download directory", Type: "text",
				Description: "Optional directory used to save inbound message resources."},
			{Key: "auto_download_media", Label: "Auto download inbound media", Type: "switch", Default: false,
				Description: "Download inbound image/file/audio/video resources; saves to download_dir when configured."},
			{Key: "enrich_user_names", Label: "Enrich user names", Type: "switch", Default: false,
				Description: "Look up sender nicknames via contact API (cached; falls back to open_id on failure)."},
			{Key: "user_cache_seconds", Label: "User cache TTL (s)", Type: "number", Default: 600},
			{Key: "max_download_bytes", Label: "Download size limit (bytes)", Type: "number", Default: 10 << 20},
		},
	}
}
