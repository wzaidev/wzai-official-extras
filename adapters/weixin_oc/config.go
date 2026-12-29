package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const (
	adapterName = "weixin_oc"
	version     = "1.0.0"

	defaultBaseURL         = "https://ilinkai.weixin.qq.com"
	defaultCDNBaseURL      = "https://novac2c.cdn.weixin.qq.com/c2c"
	defaultAPITimeoutMS    = 15000
	defaultLongPollMS      = 35000
	minTimeoutMS           = 1000
	defaultReconnectSecond = 3
)

type Str string

func (s Str) String() string { return string(s) }

func (s *Str) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*s = ""
		return nil
	}
	if b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = Str(v)
		return nil
	}
	*s = Str(string(b))
	return nil
}

type IntVal int

func (i *IntVal) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*i = 0
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*i = 0
			return nil
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return fmt.Errorf("invalid number %q", s)
		}
		*i = IntVal(n)
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*i = IntVal(n)
	return nil
}

type InstanceConfig struct {
	Name                 Str               `json:"name"`
	BaseURL              Str               `json:"base_url"`
	Token                Str               `json:"token"`
	AccountID            Str               `json:"account_id"`
	CDNBaseURL           Str               `json:"cdn_base_url"`
	SyncBuf              Str               `json:"sync_buf"`
	ContextTokens        map[string]string `json:"context_tokens"`
	APITimeoutMS         IntVal            `json:"api_timeout_ms"`
	LongPollMS           IntVal            `json:"long_poll_timeout_ms"`
	Reconnect            *bool             `json:"reconnect"`
	ReconnectSecs        IntVal            `json:"reconnect_interval_seconds"`
	StateFile            Str               `json:"state_file"`
	MediaDir             Str               `json:"media_dir"`
	DownloadInboundMedia bool              `json:"download_inbound_media"`
	AllowedLoginHosts    []string          `json:"allowed_login_hosts"`
}

func (c InstanceConfig) reconnectEnabled() bool { return c.Reconnect == nil || *c.Reconnect }

func (c InstanceConfig) reconnectSeconds() int {
	if int(c.ReconnectSecs) <= 0 {
		return defaultReconnectSecond
	}
	return int(c.ReconnectSecs)
}

func (c InstanceConfig) apiTimeoutMS() int {
	if int(c.APITimeoutMS) <= 0 {
		return defaultAPITimeoutMS
	}
	return int(c.APITimeoutMS)
}

func (c InstanceConfig) longPollMS() int {
	if int(c.LongPollMS) <= 0 {
		return defaultLongPollMS
	}
	return int(c.LongPollMS)
}

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("weixin_oc: config.adapters.weixin_oc.instances is required")
	}
	var rawList []map[string]any
	if trimmed[0] == '[' {
		if err := json.Unmarshal([]byte(trimmed), &rawList); err != nil {
			return nil, fmt.Errorf("weixin_oc: bad config: %w", err)
		}
	} else {
		var raw map[string]any
		if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
			return nil, fmt.Errorf("weixin_oc: bad config: %w", err)
		}
		scope := locateScope(raw, "weixin_oc")
		list, ok := scope["instances"].([]any)
		if !ok {
			if len(scope) > 0 && hasInstanceKeys(scope) {
				rawList = []map[string]any{scope}
			} else {
				return nil, errors.New("weixin_oc: config.adapters.weixin_oc.instances is required")
			}
		} else {
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					return nil, errors.New("weixin_oc: each entry of instances must be an object")
				}
				rawList = append(rawList, m)
			}
		}
	}
	if len(rawList) == 0 {
		return nil, errors.New("weixin_oc: config.adapters.weixin_oc.instances is required")
	}
	seen := map[string]int{}
	out := make([]InstanceConfig, 0, len(rawList))
	for i, m := range rawList {
		normalizeInstanceMap(m)
		encoded, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("weixin_oc: bad config: %w", err)
		}
		var cfg InstanceConfig
		if err := json.Unmarshal(encoded, &cfg); err != nil {
			return nil, fmt.Errorf("weixin_oc: bad config: %w", err)
		}
		if err := validateInstance(&cfg, i, seen); err != nil {
			return nil, err
		}
		out = append(out, cfg)
	}
	return out, nil
}

func locateScope(raw map[string]any, name string) map[string]any {
	if _, ok := raw["instances"]; ok {
		return raw
	}
	if cfg, ok := raw["config"].(map[string]any); ok {
		if _, ok := cfg["instances"]; ok {
			return cfg
		}
		if adapters, ok := cfg["adapters"].(map[string]any); ok {
			if sc, ok := adapters[name].(map[string]any); ok {
				return sc
			}
		}
	}
	if sc, ok := raw[name].(map[string]any); ok {
		return sc
	}
	if adapters, ok := raw["adapters"].(map[string]any); ok {
		if sc, ok := adapters[name].(map[string]any); ok {
			return sc
		}
	}
	return raw
}

func hasInstanceKeys(m map[string]any) bool {
	for _, k := range []string{"name", "token", "weixin_oc_token", "base_url", "weixin_oc_base_url", "account_id"} {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

func normalizeInstanceMap(m map[string]any) {
	alias := func(from, to string) {
		if _, ok := m[to]; !ok {
			if v, ok := m[from]; ok {
				m[to] = v
			}
		}
	}
	alias("weixin_oc_base_url", "base_url")
	alias("weixin_oc_token", "token")
	alias("weixin_oc_account_id", "account_id")
	alias("weixin_oc_cdn_base_url", "cdn_base_url")
	alias("weixin_oc_sync_buf", "sync_buf")
	alias("weixin_oc_context_tokens", "context_tokens")
	alias("weixin_oc_api_timeout_ms", "api_timeout_ms")
	alias("weixin_oc_long_poll_timeout_ms", "long_poll_timeout_ms")
	alias("weixin_oc_state_file", "state_file")
	alias("weixin_oc_media_dir", "media_dir")
	alias("weixin_oc_download_inbound_media", "download_inbound_media")
}

func validateInstance(c *InstanceConfig, index int, seen map[string]int) error {
	prefix := fmt.Sprintf("weixin_oc: instances[%d]", index)
	c.Name = Str(strings.TrimSpace(c.Name.String()))
	c.BaseURL = Str(strings.TrimRight(strings.TrimSpace(c.BaseURL.String()), "/"))
	c.Token = Str(strings.TrimSpace(c.Token.String()))
	c.AccountID = Str(strings.TrimSpace(c.AccountID.String()))
	c.CDNBaseURL = Str(strings.TrimRight(strings.TrimSpace(c.CDNBaseURL.String()), "/"))
	c.SyncBuf = Str(strings.TrimSpace(c.SyncBuf.String()))
	c.StateFile = Str(strings.TrimSpace(c.StateFile.String()))
	c.MediaDir = Str(strings.TrimSpace(c.MediaDir.String()))
	if strings.ContainsRune(c.StateFile.String(), '\x00') {
		return fmt.Errorf("%s.state_file contains NUL", prefix)
	}
	if strings.ContainsRune(c.MediaDir.String(), '\x00') {
		return fmt.Errorf("%s.media_dir contains NUL", prefix)
	}
	if len(c.AllowedLoginHosts) > 0 {
		hosts := make([]string, 0, len(c.AllowedLoginHosts))
		for _, h := range c.AllowedLoginHosts {
			h = strings.ToLower(strings.TrimSpace(h))
			if h == "" || strings.ContainsAny(h, "/\\ \t\r\n") {
				return fmt.Errorf("%s.allowed_login_hosts contains an invalid host", prefix)
			}
			hosts = append(hosts, h)
		}
		c.AllowedLoginHosts = hosts
	}
	if c.Name == "" {
		return fmt.Errorf("%s.name is required", prefix)
	}
	if err := validateInstanceName(c.Name.String()); err != nil {
		return fmt.Errorf("%s.name: %w", prefix, err)
	}
	if prev, ok := seen[c.Name.String()]; ok {
		return fmt.Errorf("%s.name %q duplicates instances[%d]", prefix, c.Name, prev)
	}
	seen[c.Name.String()] = index
	if c.Token == "" {
		return fmt.Errorf("%s.token is required", prefix)
	}
	if c.BaseURL == "" {
		c.BaseURL = defaultBaseURL
	}
	if u, err := url.Parse(c.BaseURL.String()); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s.base_url must be a valid http(s) URL", prefix)
	}
	if c.CDNBaseURL == "" {
		c.CDNBaseURL = defaultCDNBaseURL
	}
	if u, err := url.Parse(c.CDNBaseURL.String()); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s.cdn_base_url must be a valid http(s) URL", prefix)
	}
	if v := int(c.APITimeoutMS); v != 0 && v < minTimeoutMS {
		return fmt.Errorf("%s.api_timeout_ms must be at least %d", prefix, minTimeoutMS)
	}
	if v := int(c.LongPollMS); v != 0 && v < minTimeoutMS {
		return fmt.Errorf("%s.long_poll_timeout_ms must be at least %d", prefix, minTimeoutMS)
	}
	if v := int(c.ReconnectSecs); v < 0 {
		return fmt.Errorf("%s.reconnect_interval_seconds must not be negative", prefix)
	}
	if c.ContextTokens != nil {
		normalized := make(map[string]string, len(c.ContextTokens))
		for uid, tok := range c.ContextTokens {
			uid = strings.TrimSpace(uid)
			tok = strings.TrimSpace(tok)
			if uid != "" && tok != "" {
				normalized[uid] = tok
			}
		}
		c.ContextTokens = normalized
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
			"base_url":                   defaultBaseURL,
			"cdn_base_url":               defaultCDNBaseURL,
			"api_timeout_ms":             defaultAPITimeoutMS,
			"long_poll_timeout_ms":       defaultLongPollMS,
			"reconnect":                  true,
			"reconnect_interval_seconds": defaultReconnectSecond,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Required: true,
				Placeholder: "weixin-main", Description: "Unique name; also used as bot_id."},
			{Key: "base_url", Label: "iLink base URL", Type: "text", Default: defaultBaseURL},
			{Key: "token", Label: "Bot token", Type: "secret", Required: true,
				Description: "iLink bot token (from the QR login flow); sent as Bearer token."},
			{Key: "account_id", Label: "Account ID", Type: "text",
				Description: "Bot account id (ilink_bot_id). Optional; used to filter self messages."},
			{Key: "cdn_base_url", Label: "CDN base URL", Type: "text", Default: defaultCDNBaseURL},
			{Key: "sync_buf", Label: "Initial sync buffer", Type: "text",
				Description: "Optional get_updates_buf persisted from a previous session."},
			{Key: "api_timeout_ms", Label: "API timeout (ms)", Type: "number", Default: defaultAPITimeoutMS},
			{Key: "long_poll_timeout_ms", Label: "Long-poll timeout (ms)", Type: "number", Default: defaultLongPollMS},
			{Key: "reconnect", Label: "Reconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: defaultReconnectSecond},
			{Key: "state_file", Label: "State file (optional)", Type: "text",
				Placeholder: "data/weixin_oc/weixin-main/state.json",
				Description: "Persist sync_buf and context tokens atomically with 0600 permissions."},
			{Key: "media_dir", Label: "Inbound media dir (optional)", Type: "text",
				Description: "Directory to save decrypted inbound media (files written with 0600 permissions)."},
			{Key: "download_inbound_media", Label: "Download inbound media", Type: "switch", Default: false,
				Description: "Download and decrypt iLink CDN media into attachment bytes (and media_dir if set)."},
			{Key: "allowed_login_hosts", Label: "Allowed login redirect hosts (optional)", Type: "textarea",
				Description: "Comma-separated extra hosts accepted in get_qrcode_status base_url/redirect_host."},
		},
	}
}
