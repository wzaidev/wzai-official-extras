package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	adapterName         = "slack"
	version             = "1.0.0"
	adapterDescription  = "Slack adapter (Socket Mode / Events webhook, ported from AstrBot)"
	defaultSlackAPIBase = "https://slack.com/api"
	defaultWebhookHost  = "0.0.0.0"
	defaultWebhookPort  = 3000
	defaultWebhookPath  = "/astrbot-slack-webhook/callback"
)

// InstanceConfig mirrors the core AstrBot Slack platform config.
type InstanceConfig struct {
	Name           string          `json:"name"`
	BotToken       string          `json:"bot_token"`
	AppToken       string          `json:"app_token"`
	SigningSecret  string          `json:"signing_secret"`
	ConnectionMode string          `json:"slack_connection_mode"`
	SocketMode     json.RawMessage `json:"socket_mode"`
	WebhookHost    string          `json:"slack_webhook_host"`
	WebhookPort    int             `json:"slack_webhook_port"`
	WebhookPath    string          `json:"slack_webhook_path"`
	APIBase        string          `json:"slack_api_base"`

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

func normalizeInstance(c *InstanceConfig, index int) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		c.Name = defaultInstanceName(adapterName, index)
	}
	c.BotToken = strings.TrimSpace(c.BotToken)
	c.AppToken = strings.TrimSpace(c.AppToken)
	c.SigningSecret = strings.TrimSpace(c.SigningSecret)
	mode := strings.ToLower(strings.TrimSpace(c.ConnectionMode))
	if mode == "" {
		if raw := strings.TrimSpace(string(c.SocketMode)); raw != "" && raw != "null" {
			if b, ok := parseBoolFlag(c.SocketMode); ok {
				if b {
					mode = "socket"
				} else {
					mode = "webhook"
				}
			} else {
				var s string
				if json.Unmarshal(c.SocketMode, &s) == nil {
					mode = strings.ToLower(strings.TrimSpace(s))
				}
			}
		}
	}
	if mode == "" {
		mode = "socket"
	}
	c.ConnectionMode = mode
	if strings.TrimSpace(c.WebhookHost) == "" {
		c.WebhookHost = defaultWebhookHost
	}
	if c.WebhookPort == 0 {
		c.WebhookPort = defaultWebhookPort
	}
	if strings.TrimSpace(c.WebhookPath) == "" {
		c.WebhookPath = defaultWebhookPath
	}
	c.WebhookPath = strings.TrimSpace(c.WebhookPath)
	if !strings.HasPrefix(c.WebhookPath, "/") {
		c.WebhookPath = "/" + c.WebhookPath
	}
	c.APIBase = strings.TrimRight(strings.TrimSpace(firstNonEmpty(c.APIBase, defaultSlackAPIBase)), "/")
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
	if c.BotToken == "" {
		return fmt.Errorf("%s.bot_token is required", prefix)
	}
	if strings.ContainsAny(c.BotToken, " \t\r\n") {
		return fmt.Errorf("%s.bot_token must not contain whitespace", prefix)
	}
	switch c.ConnectionMode {
	case "socket":
		if c.AppToken == "" {
			return fmt.Errorf("%s.app_token is required for socket mode (slack_connection_mode=socket)", prefix)
		}
		if strings.ContainsAny(c.AppToken, " \t\r\n") {
			return fmt.Errorf("%s.app_token must not contain whitespace", prefix)
		}
	case "webhook":
		if c.SigningSecret == "" {
			return fmt.Errorf("%s.signing_secret is required for webhook mode", prefix)
		}
		if c.WebhookPort < 1 || c.WebhookPort > 65535 {
			return fmt.Errorf("%s.slack_webhook_port must be between 1 and 65535", prefix)
		}
		if c.WebhookHost == "" {
			return fmt.Errorf("%s.slack_webhook_host is required", prefix)
		}
		if !strings.HasPrefix(c.WebhookPath, "/") {
			return fmt.Errorf("%s.slack_webhook_path must start with /", prefix)
		}
	default:
		return fmt.Errorf("%s.slack_connection_mode must be socket or webhook", prefix)
	}
	if !isHTTPURL(c.APIBase) {
		return fmt.Errorf("%s.slack_api_base must be a valid http(s) URL", prefix)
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
			"slack_connection_mode":      "socket",
			"slack_webhook_host":         defaultWebhookHost,
			"slack_webhook_port":         defaultWebhookPort,
			"slack_webhook_path":         defaultWebhookPath,
			"slack_api_base":             defaultSlackAPIBase,
			"reconnect":                  true,
			"reconnect_interval_seconds": 5,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "slack-main",
				Description: "Unique instance name (defaults to slack for a single unnamed instance)"},
			{Key: "bot_token", Label: "Bot Token", Type: "secret", Required: true,
				Placeholder: "xoxb-...", Description: "Slack Bot User OAuth Token"},
			{Key: "app_token", Label: "App Token", Type: "secret",
				Placeholder: "xapp-...", Description: "App-Level Token for Socket Mode (required in socket mode)"},
			{Key: "slack_connection_mode", Label: "Connection mode", Type: "select",
				Options: []string{"socket", "webhook"}, Default: "socket",
				Description: "socket = Socket Mode WebSocket; webhook = local Events API HTTP server"},
			{Key: "signing_secret", Label: "Signing Secret", Type: "secret",
				Description: "Slack app signing secret (required in webhook mode)"},
			{Key: "slack_webhook_host", Label: "Webhook host", Type: "text", Default: defaultWebhookHost,
				Description: "Bind host for webhook mode"},
			{Key: "slack_webhook_port", Label: "Webhook port", Type: "number", Default: defaultWebhookPort,
				Description: "Bind port for webhook mode"},
			{Key: "slack_webhook_path", Label: "Webhook path", Type: "text", Default: defaultWebhookPath,
				Description: "HTTP path for Events API callbacks"},
			{Key: "slack_api_base", Label: "Web API base", Type: "text", Default: defaultSlackAPIBase,
				Description: "Slack Web API base URL (override for proxies/tests)"},
			{Key: "reconnect", Label: "Reconnect on disconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: 5},
		},
	}
}
