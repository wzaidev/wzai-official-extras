package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	adapterName         = "misskey"
	version             = "1.0.0"
	adapterDescription  = "Misskey adapter (REST API + streaming WebSocket, ported from AstrBot)"
	defaultVisibility   = "public"
	defaultMaxMsgLength = 3000
)

// InstanceConfig mirrors the core AstrBot Misskey platform config. Short
// aliases (url / token / websocket) are also accepted.
type InstanceConfig struct {
	Name              string `json:"name"`
	MisskeyURL        string `json:"misskey_instance_url"`
	URL               string `json:"url"`
	MisskeyToken      string `json:"misskey_token"`
	Token             string `json:"token"`
	DefaultVisibility string `json:"misskey_default_visibility"`
	MaxMessageLength  int    `json:"max_message_length"`
	LocalOnly         *bool  `json:"misskey_local_only"`
	EnableChat        *bool  `json:"misskey_enable_chat"`
	EnableFileUpload  *bool  `json:"misskey_enable_file_upload"`
	UploadFolder      string `json:"misskey_upload_folder"`
	DefaultCW         string `json:"misskey_default_cw"`
	EnableTyping      *bool  `json:"misskey_enable_typing"`
	ReplayMissed      *bool  `json:"misskey_replay_missed"`

	Websocket        *bool `json:"websocket"`
	MisskeyWebsocket *bool `json:"misskey_websocket"`
	EnableStreaming  *bool `json:"misskey_enable_streaming"`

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

func boolOrDefault(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func normalizeInstance(c *InstanceConfig, index int) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		c.Name = defaultInstanceName(adapterName, index)
	}
	c.MisskeyURL = strings.TrimRight(strings.TrimSpace(firstNonEmpty(c.MisskeyURL, c.URL)), "/")
	c.MisskeyToken = strings.TrimSpace(firstNonEmpty(c.MisskeyToken, c.Token))
	visibility := strings.ToLower(strings.TrimSpace(c.DefaultVisibility))
	if visibility == "" {
		visibility = defaultVisibility
	}
	c.DefaultVisibility = visibility
	if c.MaxMessageLength <= 0 {
		c.MaxMessageLength = defaultMaxMsgLength
	}
	if c.LocalOnly == nil {
		off := false
		c.LocalOnly = &off
	}
	if c.EnableChat == nil {
		on := true
		c.EnableChat = &on
	}
	if c.EnableFileUpload == nil {
		on := true
		c.EnableFileUpload = &on
	}
	if c.EnableTyping == nil {
		off := false
		c.EnableTyping = &off
	}
	if c.ReplayMissed == nil {
		on := true
		c.ReplayMissed = &on
	}
	c.DefaultCW = strings.TrimSpace(c.DefaultCW)
	if c.Websocket == nil {
		switch {
		case c.MisskeyWebsocket != nil:
			c.Websocket = c.MisskeyWebsocket
		case c.EnableStreaming != nil:
			c.Websocket = c.EnableStreaming
		default:
			on := true
			c.Websocket = &on
		}
	}
	c.UploadFolder = strings.TrimSpace(c.UploadFolder)
	if c.ReconnectIntervalSeconds <= 0 {
		c.ReconnectIntervalSeconds = 5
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
	if c.MisskeyURL == "" {
		return fmt.Errorf("%s.misskey_instance_url is required", prefix)
	}
	if !isHTTPURL(c.MisskeyURL) {
		return fmt.Errorf("%s.misskey_instance_url must be a valid http(s) URL", prefix)
	}
	if c.MisskeyToken == "" {
		return fmt.Errorf("%s.misskey_token is required", prefix)
	}
	if strings.ContainsAny(c.MisskeyToken, " \t\r\n") {
		return fmt.Errorf("%s.misskey_token must not contain whitespace", prefix)
	}
	switch c.DefaultVisibility {
	case "public", "home", "followers", "specified":
	default:
		return fmt.Errorf("%s.misskey_default_visibility must be public, home, followers, or specified", prefix)
	}
	if c.MaxMessageLength <= 0 {
		return fmt.Errorf("%s.max_message_length must be positive", prefix)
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
			"misskey_default_visibility": "public",
			"max_message_length":         defaultMaxMsgLength,
			"misskey_local_only":         false,
			"misskey_enable_chat":        true,
			"misskey_enable_file_upload": true,
			"misskey_enable_typing":      false,
			"misskey_replay_missed":      true,
			"websocket":                  true,
			"reconnect":                  true,
			"reconnect_interval_seconds": 5,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "misskey-main",
				Description: "Unique instance name (defaults to misskey for a single unnamed instance)"},
			{Key: "misskey_instance_url", Label: "Instance URL", Type: "text", Required: true,
				Placeholder: "https://misskey.example.com",
				Description: "Misskey instance base URL (http/https). Alias: url"},
			{Key: "misskey_token", Label: "Access Token", Type: "secret", Required: true,
				Description: "Misskey API access token (sent as `i`). Alias: token"},
			{Key: "misskey_default_visibility", Label: "Default visibility", Type: "select",
				Options: []string{"public", "home", "followers", "specified"}, Default: "public"},
			{Key: "misskey_local_only", Label: "Local only", Type: "switch", Default: false},
			{Key: "misskey_enable_chat", Label: "Enable chat events", Type: "switch", Default: true,
				Description: "Subscribe to Messaging/MessagingIndex channels for chat messages"},
			{Key: "misskey_enable_file_upload", Label: "Enable file upload", Type: "switch", Default: true,
				Description: "Allow image segments to be uploaded via drive/files/create"},
			{Key: "misskey_upload_folder", Label: "Upload folder ID", Type: "text",
				Description: "Optional drive folder id for uploaded files"},
			{Key: "misskey_default_cw", Label: "Default CW", Type: "text",
				Description: "Optional content warning applied to notes/create when no cw segment is present"},
			{Key: "misskey_enable_typing", Label: "Send chat typing", Type: "switch", Default: false,
				Description: "Best-effort chat/typing call before sending private/room chat messages"},
			{Key: "misskey_replay_missed", Label: "Replay missed notifications", Type: "switch", Default: true,
				Description: "On streaming reconnect, replay missed mention/reply/quote notifications via i/notifications"},
			{Key: "websocket", Label: "WebSocket streaming", Type: "switch", Default: true,
				Description: "Connect to /streaming for inbound note/chat events; false = REST only (send/API only)"},
			{Key: "max_message_length", Label: "Max message length", Type: "number", Default: defaultMaxMsgLength},
			{Key: "reconnect", Label: "Reconnect on disconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: 5},
		},
	}
}
