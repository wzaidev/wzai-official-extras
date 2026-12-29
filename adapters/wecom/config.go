package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const (
	adapterName = "wecom"
	version     = "1.0.0"

	defaultPort         = 8648
	defaultCallbackHost = "0.0.0.0"
	defaultWebhookPath  = "/callback/command"
	defaultAPIBaseURL   = "https://qyapi.weixin.qq.com/cgi-bin/"
)

// Str accepts a JSON string or number (the WebUI may submit numeric IDs).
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

// IntVal accepts a JSON number or numeric string.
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
	Name                 Str    `json:"name"`
	CorpID               Str    `json:"corp_id"`
	AgentID              Str    `json:"agent_id"`
	Secret               Str    `json:"secret"`
	Token                Str    `json:"token"`
	EncodingAESKey       Str    `json:"encoding_aes_key"`
	AESKeyAlias          Str    `json:"aes_key"`
	Port                 IntVal `json:"port"`
	CallbackHost         Str    `json:"callback_host"`
	WebhookPath          Str    `json:"webhook_path"`
	APIBaseURL           Str    `json:"api_base_url"`
	BotUserID            Str    `json:"bot_user_id"`
	KFName               Str    `json:"kf_name"`
	PassiveReplyText     Str    `json:"passive_reply_text"`
	PassiveReplyEncrypt  *bool  `json:"passive_reply_encrypt"`
	DownloadInboundMedia bool   `json:"download_inbound_media"`
}

func (c InstanceConfig) passiveReplyEncrypt() bool {
	if c.PassiveReplyEncrypt == nil {
		return true
	}
	return *c.PassiveReplyEncrypt
}

func (c InstanceConfig) encodingKey() string {
	if strings.TrimSpace(c.EncodingAESKey.String()) != "" {
		return strings.TrimSpace(c.EncodingAESKey.String())
	}
	return strings.TrimSpace(c.AESKeyAlias.String())
}

func (c InstanceConfig) callbackHost() string {
	if strings.TrimSpace(c.CallbackHost.String()) != "" {
		return strings.TrimSpace(c.CallbackHost.String())
	}
	return defaultCallbackHost
}

func (c InstanceConfig) webhookPath() string {
	p := strings.TrimSpace(c.WebhookPath.String())
	if p == "" {
		return defaultWebhookPath
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func (c InstanceConfig) port() int {
	if int(c.Port) == 0 {
		return defaultPort
	}
	return int(c.Port)
}

func normalizeAPIBase(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		s = defaultAPIBaseURL
	}
	s = strings.TrimRight(s, "/")
	if !strings.HasSuffix(s, "/cgi-bin") {
		s += "/cgi-bin"
	}
	return s + "/"
}

// parseConfigPayload accepts {"instances":[...]}, a bare instances array, or
// an envelope wrapping the map in "config"/"wecom"/"adapters.wecom".
func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("wecom: config.adapters.wecom.instances is required")
	}
	var rawList []map[string]any
	if trimmed[0] == '[' {
		if err := json.Unmarshal([]byte(trimmed), &rawList); err != nil {
			return nil, fmt.Errorf("wecom: bad config: %w", err)
		}
	} else {
		var raw map[string]any
		if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
			return nil, fmt.Errorf("wecom: bad config: %w", err)
		}
		scope := locateScope(raw, "wecom")
		list, ok := scope["instances"].([]any)
		if !ok {
			if len(scope) > 0 && hasInstanceKeys(scope) {
				rawList = []map[string]any{scope}
			} else {
				return nil, errors.New("wecom: config.adapters.wecom.instances is required")
			}
		} else {
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					return nil, errors.New("wecom: each entry of instances must be an object")
				}
				rawList = append(rawList, m)
			}
		}
	}
	if len(rawList) == 0 {
		return nil, errors.New("wecom: config.adapters.wecom.instances is required")
	}
	seen := map[string]int{}
	out := make([]InstanceConfig, 0, len(rawList))
	for i, m := range rawList {
		normalizeInstanceMap(m)
		encoded, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("wecom: bad config: %w", err)
		}
		var cfg InstanceConfig
		if err := json.Unmarshal(encoded, &cfg); err != nil {
			return nil, fmt.Errorf("wecom: bad config: %w", err)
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
	for _, k := range []string{"name", "corp_id", "corpid", "secret", "token", "encoding_aes_key", "port"} {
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
	alias("corpid", "corp_id")
	alias("agentid", "agent_id")
	alias("callback_server_host", "callback_host")
	alias("aes_key", "encoding_aes_key")
	alias("path", "webhook_path")
}

func validateInstance(c *InstanceConfig, index int, seen map[string]int) error {
	prefix := fmt.Sprintf("wecom: instances[%d]", index)
	c.Name = Str(strings.TrimSpace(c.Name.String()))
	c.CorpID = Str(strings.TrimSpace(c.CorpID.String()))
	c.AgentID = Str(strings.TrimSpace(c.AgentID.String()))
	c.Secret = Str(strings.TrimSpace(c.Secret.String()))
	c.Token = Str(strings.TrimSpace(c.Token.String()))
	c.EncodingAESKey = Str(c.encodingKey())
	c.CallbackHost = Str(c.callbackHost())
	c.WebhookPath = Str(c.webhookPath())
	c.APIBaseURL = Str(normalizeAPIBase(c.APIBaseURL.String()))
	c.KFName = Str(strings.TrimSpace(c.KFName.String()))
	c.PassiveReplyText = Str(strings.TrimSpace(c.PassiveReplyText.String()))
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
	if c.CorpID == "" {
		return fmt.Errorf("%s.corp_id is required", prefix)
	}
	if c.Secret == "" {
		return fmt.Errorf("%s.secret is required", prefix)
	}
	if c.Token == "" {
		return fmt.Errorf("%s.token is required", prefix)
	}
	if _, err := decodeAESKey(c.EncodingAESKey.String()); err != nil {
		return fmt.Errorf("%s.encoding_aes_key: %w", prefix, err)
	}
	if c.AgentID != "" {
		n, err := strconv.ParseInt(c.AgentID.String(), 10, 64)
		if err != nil || n <= 0 {
			return fmt.Errorf("%s.agent_id must be a positive integer", prefix)
		}
	}
	port := c.port()
	if port < 1 || port > 65535 {
		return fmt.Errorf("%s.port must be between 1 and 65535", prefix)
	}
	c.Port = IntVal(port)
	if c.KFName != "" {
		if strings.ContainsAny(c.KFName.String(), " \t\r\n") {
			return fmt.Errorf("%s.kf_name: must not contain whitespace", prefix)
		}
	}
	u, err := url.Parse(c.APIBaseURL.String())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s.api_base_url must be a valid http(s) URL", prefix)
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

func decodeAESKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("is required")
	}
	if strings.ContainsAny(s, " \t\r\n") {
		return nil, errors.New("must not contain whitespace")
	}
	padded := s
	if m := len(padded) % 4; m != 0 {
		padded += strings.Repeat("=", 4-m)
	}
	key, err := base64.StdEncoding.DecodeString(padded)
	if err != nil {
		return nil, fmt.Errorf("must be base64: %v", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("decoded length is %d, want 32", len(key))
	}
	return key, nil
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
			"port":          defaultPort,
			"callback_host": defaultCallbackHost,
			"webhook_path":  defaultWebhookPath,
			"api_base_url":  defaultAPIBaseURL,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Required: true,
				Placeholder: "wecom-main", Description: "Unique name; also used as bot_id."},
			{Key: "corp_id", Label: "Corp ID", Type: "text", Required: true,
				Description: "Enterprise WeChat CorpID (receiveid for callback encryption)."},
			{Key: "agent_id", Label: "Agent ID", Type: "text",
				Description: "Self-built app AgentID/AgentId. Learned from callbacks if omitted."},
			{Key: "secret", Label: "App Secret", Type: "secret", Required: true,
				Description: "Self-built app secret for gettoken/message-send."},
			{Key: "token", Label: "Callback Token", Type: "secret", Required: true,
				Description: "Callback verification token configured in WeCom."},
			{Key: "encoding_aes_key", Label: "EncodingAESKey", Type: "secret", Required: true,
				Description: "43-character base64 EncodingAESKey."},
			{Key: "port", Label: "Webhook port", Type: "number", Default: defaultPort,
				Description: "HTTP listen port for callbacks."},
			{Key: "callback_host", Label: "Webhook host", Type: "text", Default: defaultCallbackHost},
			{Key: "webhook_path", Label: "Webhook path", Type: "text", Default: defaultWebhookPath},
			{Key: "api_base_url", Label: "API base URL", Type: "text", Default: defaultAPIBaseURL},
			{Key: "bot_user_id", Label: "Bot user id (optional)", Type: "text",
				Description: "Inbound messages from this user id are dropped as self messages."},
			{Key: "kf_name", Label: "WeChat KF open_kfid (optional)", Type: "text",
				Description: "Enable WeChat customer-service (KF) mode: callback kf_msg_or_event triggers kf/sync_msg and replies use kf/send_msg."},
			{Key: "passive_reply_text", Label: "Passive reply text (optional)", Type: "textarea",
				Description: "If set, callbacks synchronously return a passive reply XML (encrypted by default)."},
			{Key: "passive_reply_encrypt", Label: "Encrypt passive reply", Type: "switch", Default: true},
			{Key: "download_inbound_media", Label: "Download inbound media", Type: "switch", Default: false,
				Description: "Download inbound image/voice/video/file media via media/get and attach bytes to the event segment."},
		},
	}
}
