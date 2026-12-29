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
	adapterName = "wecom_ai_bot"
	version     = "1.0.0"

	defaultPort         = 8649
	defaultCallbackHost = "0.0.0.0"
	defaultWebhookPath  = "/webhook/wecom-ai-bot"
	defaultWSURL        = "wss://openws.work.weixin.qq.com"
	defaultHeartbeat    = 30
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
	Name                    Str    `json:"name"`
	ConnectionMode          Str    `json:"connection_mode"`
	Token                   Str    `json:"token"`
	EncodingAESKey          Str    `json:"encoding_aes_key"`
	Port                    IntVal `json:"port"`
	CallbackHost            Str    `json:"callback_host"`
	WebhookPath             Str    `json:"webhook_path"`
	WSBotID                 Str    `json:"ws_bot_id"`
	WSSecret                Str    `json:"ws_secret"`
	WSURL                   Str    `json:"ws_url"`
	HeartbeatInterval       IntVal `json:"heartbeat_interval"`
	Reconnect               *bool  `json:"reconnect"`
	ReconnectIntervalSecond IntVal `json:"reconnect_interval_seconds"`
	MsgPushWebhookURL       Str    `json:"msg_push_webhook_url"`
	BotName                 Str    `json:"bot_name"`
	OnlyUseWebhookURL       bool   `json:"only_use_webhook_url_to_send"`
	PassiveReplyText        Str    `json:"passive_reply_text"`
	DownloadInboundMedia    bool   `json:"download_inbound_media"`
}

func (c InstanceConfig) reconnectEnabled() bool { return c.Reconnect == nil || *c.Reconnect }

func (c InstanceConfig) reconnectInterval() int {
	if int(c.ReconnectIntervalSecond) <= 0 {
		return 3
	}
	return int(c.ReconnectIntervalSecond)
}

func (c InstanceConfig) heartbeatInterval() int {
	if int(c.HeartbeatInterval) < 5 {
		return defaultHeartbeat
	}
	return int(c.HeartbeatInterval)
}

func (c InstanceConfig) port() int {
	if int(c.Port) == 0 {
		return defaultPort
	}
	return int(c.Port)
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

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("wecom_ai_bot: config.adapters.wecom_ai_bot.instances is required")
	}
	var rawList []map[string]any
	if trimmed[0] == '[' {
		if err := json.Unmarshal([]byte(trimmed), &rawList); err != nil {
			return nil, fmt.Errorf("wecom_ai_bot: bad config: %w", err)
		}
	} else {
		var raw map[string]any
		if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
			return nil, fmt.Errorf("wecom_ai_bot: bad config: %w", err)
		}
		scope := locateScope(raw, "wecom_ai_bot")
		list, ok := scope["instances"].([]any)
		if !ok {
			if len(scope) > 0 && hasInstanceKeys(scope) {
				rawList = []map[string]any{scope}
			} else {
				return nil, errors.New("wecom_ai_bot: config.adapters.wecom_ai_bot.instances is required")
			}
		} else {
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					return nil, errors.New("wecom_ai_bot: each entry of instances must be an object")
				}
				rawList = append(rawList, m)
			}
		}
	}
	if len(rawList) == 0 {
		return nil, errors.New("wecom_ai_bot: config.adapters.wecom_ai_bot.instances is required")
	}
	seen := map[string]int{}
	out := make([]InstanceConfig, 0, len(rawList))
	for i, m := range rawList {
		normalizeInstanceMap(m)
		encoded, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("wecom_ai_bot: bad config: %w", err)
		}
		var cfg InstanceConfig
		if err := json.Unmarshal(encoded, &cfg); err != nil {
			return nil, fmt.Errorf("wecom_ai_bot: bad config: %w", err)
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
	for _, k := range []string{"name", "connection_mode", "token", "encoding_aes_key", "wecom_ai_bot_connection_mode", "wecomaibot_token", "ws_bot_id", "wecomaibot_ws_bot_id"} {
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
	alias("wecom_ai_bot_connection_mode", "connection_mode")
	alias("wecomaibot_token", "token")
	alias("wecomaibot_encoding_aes_key", "encoding_aes_key")
	alias("callback_server_host", "callback_host")
	alias("path", "webhook_path")
	alias("wecomaibot_ws_bot_id", "ws_bot_id")
	alias("long_connection_bot_id", "ws_bot_id")
	alias("bot_id", "ws_bot_id")
	alias("wecomaibot_ws_secret", "ws_secret")
	alias("long_connection_secret", "ws_secret")
	alias("bot_secret", "ws_secret")
	alias("wecomaibot_ws_url", "ws_url")
	alias("wecomaibot_heartbeat_interval", "heartbeat_interval")
	alias("wecom_ai_bot_name", "bot_name")
	alias("initial_respond_text", "initial_respond_text")
}

func validateInstance(c *InstanceConfig, index int, seen map[string]int) error {
	prefix := fmt.Sprintf("wecom_ai_bot: instances[%d]", index)
	c.Name = Str(strings.TrimSpace(c.Name.String()))
	c.ConnectionMode = Str(strings.ToLower(strings.TrimSpace(c.ConnectionMode.String())))
	c.Token = Str(strings.TrimSpace(c.Token.String()))
	c.EncodingAESKey = Str(strings.TrimSpace(c.EncodingAESKey.String()))
	c.WSBotID = Str(strings.TrimSpace(c.WSBotID.String()))
	c.WSSecret = Str(strings.TrimSpace(c.WSSecret.String()))
	c.WSURL = Str(strings.TrimSpace(c.WSURL.String()))
	c.MsgPushWebhookURL = Str(strings.TrimSpace(c.MsgPushWebhookURL.String()))
	c.BotName = Str(strings.TrimSpace(c.BotName.String()))
	c.PassiveReplyText = Str(strings.TrimSpace(c.PassiveReplyText.String()))
	c.CallbackHost = Str(c.callbackHost())
	c.WebhookPath = Str(c.webhookPath())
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
	if c.ConnectionMode == "" {
		c.ConnectionMode = "webhook"
	}
	switch c.ConnectionMode.String() {
	case "webhook", "long_connection":
	default:
		return fmt.Errorf("%s.connection_mode must be webhook or long_connection", prefix)
	}
	port := c.port()
	if port < 1 || port > 65535 {
		return fmt.Errorf("%s.port must be between 1 and 65535", prefix)
	}
	c.Port = IntVal(port)
	if c.ConnectionMode == "webhook" {
		if c.Token == "" {
			return fmt.Errorf("%s.token is required in webhook mode", prefix)
		}
		if c.EncodingAESKey == "" {
			return fmt.Errorf("%s.encoding_aes_key is required in webhook mode", prefix)
		}
		if _, err := decodeAESKey(c.EncodingAESKey.String()); err != nil {
			return fmt.Errorf("%s.encoding_aes_key: %w", prefix, err)
		}
	} else {
		if c.WSBotID == "" {
			return fmt.Errorf("%s.ws_bot_id is required in long_connection mode", prefix)
		}
		if c.WSSecret == "" {
			return fmt.Errorf("%s.ws_secret is required in long_connection mode", prefix)
		}
		if c.WSURL == "" {
			c.WSURL = Str(defaultWSURL)
		}
		u, err := url.Parse(c.WSURL.String())
		if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
			return fmt.Errorf("%s.ws_url must be a valid ws(s) URL", prefix)
		}
		if int(c.HeartbeatInterval) != 0 && int(c.HeartbeatInterval) < 5 {
			return fmt.Errorf("%s.heartbeat_interval must be at least 5 seconds", prefix)
		}
		if int(c.HeartbeatInterval) == 0 {
			c.HeartbeatInterval = defaultHeartbeat
		}
	}
	if c.MsgPushWebhookURL != "" {
		u, err := url.Parse(c.MsgPushWebhookURL.String())
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("%s.msg_push_webhook_url must be a valid http(s) URL", prefix)
		}
		if strings.TrimSpace(u.Query().Get("key")) == "" {
			return fmt.Errorf("%s.msg_push_webhook_url must contain a key query parameter", prefix)
		}
	}
	if c.OnlyUseWebhookURL && c.MsgPushWebhookURL == "" {
		return fmt.Errorf("%s.msg_push_webhook_url is required when only_use_webhook_url_to_send is true", prefix)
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
			"connection_mode":            "webhook",
			"port":                       defaultPort,
			"callback_host":              defaultCallbackHost,
			"webhook_path":               defaultWebhookPath,
			"ws_url":                     defaultWSURL,
			"heartbeat_interval":         defaultHeartbeat,
			"reconnect":                  true,
			"reconnect_interval_seconds": 3,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Required: true,
				Placeholder: "wecom-ai-main", Description: "Unique name; also used as bot_id."},
			{Key: "connection_mode", Label: "Connection mode", Type: "select", Required: true,
				Options: []string{"webhook", "long_connection"}, Default: "webhook",
				Description: "long_connection uses the WeCom AI Bot WebSocket protocol; webhook uses encrypted JSON callbacks."},
			{Key: "token", Label: "Webhook Token", Type: "secret",
				Description: "Callback token (webhook mode)."},
			{Key: "encoding_aes_key", Label: "Webhook EncodingAESKey", Type: "secret",
				Description: "43-character base64 EncodingAESKey (webhook mode)."},
			{Key: "port", Label: "Webhook port", Type: "number", Default: defaultPort},
			{Key: "callback_host", Label: "Webhook host", Type: "text", Default: defaultCallbackHost},
			{Key: "webhook_path", Label: "Webhook path", Type: "text", Default: defaultWebhookPath},
			{Key: "ws_bot_id", Label: "WS Bot ID", Type: "text",
				Description: "Smart robot BotID for long_connection mode."},
			{Key: "ws_secret", Label: "WS Secret", Type: "secret",
				Description: "Smart robot Secret for long_connection mode."},
			{Key: "ws_url", Label: "WS URL", Type: "text", Default: defaultWSURL},
			{Key: "heartbeat_interval", Label: "Heartbeat interval (s)", Type: "number", Default: defaultHeartbeat},
			{Key: "reconnect", Label: "Reconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: 3},
			{Key: "msg_push_webhook_url", Label: "Message push webhook URL", Type: "secret",
				Placeholder: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=...",
				Description: "Group-robot webhook used for proactive/reply messages (markdown_v2/image)."},
			{Key: "bot_name", Label: "Bot name", Type: "text",
				Description: "Optional @mention name stripped from incoming text."},
			{Key: "only_use_webhook_url_to_send", Label: "Only send via webhook URL", Type: "switch", Default: false},
			{Key: "passive_reply_text", Label: "Webhook passive reply text", Type: "textarea",
				Description: "If set, webhook callbacks return an encrypted stream response with this content."},
			{Key: "download_inbound_media", Label: "Download/decrypt inbound media", Type: "switch", Default: false,
				Description: "Download image/file media URLs and decrypt with the provided aeskey into segment attachments."},
		},
	}
}
