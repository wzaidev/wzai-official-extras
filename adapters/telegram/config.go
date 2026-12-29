package main

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	adapterName         = "telegram"
	version             = "1.0.0"
	adapterDescription  = "Telegram Bot API adapter (ported from AstrBot)"
	defaultTelegramBase = "https://api.telegram.org/bot"
	defaultTelegramFile = "https://api.telegram.org/file/bot"
)

// InstanceConfig mirrors the core AstrBot Telegram platform config. Short
// aliases (bot_token / token / api_base) are also accepted.
type InstanceConfig struct {
	Name          string `json:"name"`
	TelegramToken string `json:"telegram_token"`
	BotToken      string `json:"bot_token"`
	Token         string `json:"token"`

	APIBase       string `json:"telegram_api_base_url"`
	APIBaseAlias  string `json:"api_base"`
	FileBase      string `json:"telegram_file_base_url"`
	FileBaseAlias string `json:"file_base"`

	PollRestartDelay *float64 `json:"telegram_polling_restart_delay"`
	CommandRegister  *bool    `json:"telegram_command_register"`

	WebhookEnable      *bool  `json:"telegram_webhook_enable"`
	WebhookHost        string `json:"telegram_webhook_host"`
	WebhookPort        int    `json:"telegram_webhook_port"`
	WebhookPath        string `json:"telegram_webhook_path"`
	WebhookSecretToken string `json:"telegram_webhook_secret_token"`
	TextFormat         string `json:"telegram_text_format"`

	Reconnect                *bool `json:"reconnect"`
	ReconnectIntervalSeconds int64 `json:"reconnect_interval_seconds"`
}

func (c InstanceConfig) webhookEnabled() bool {
	return c.WebhookEnable != nil && *c.WebhookEnable
}

func (c InstanceConfig) textFormat() string {
	if strings.EqualFold(strings.TrimSpace(c.TextFormat), "markdownv2") {
		return "markdownv2"
	}
	return "plain"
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

func (c InstanceConfig) pollRestartDelay() time.Duration {
	d := 5.0
	if c.PollRestartDelay != nil {
		d = *c.PollRestartDelay
	}
	if d < 0.1 {
		d = 0.1
	}
	return time.Duration(d * float64(time.Second))
}

func normalizeInstance(c *InstanceConfig, index int) {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" {
		c.Name = defaultInstanceName(adapterName, index)
	}
	c.TelegramToken = strings.TrimSpace(firstNonEmpty(c.TelegramToken, c.BotToken, c.Token))
	c.APIBase = strings.TrimRight(strings.TrimSpace(firstNonEmpty(c.APIBase, c.APIBaseAlias, defaultTelegramBase)), "/")
	if !strings.HasSuffix(strings.ToLower(c.APIBase), "/bot") {
		c.APIBase += "/bot"
	}
	c.FileBase = strings.TrimRight(strings.TrimSpace(firstNonEmpty(c.FileBase, c.FileBaseAlias, defaultTelegramFile)), "/")
	if !strings.HasSuffix(strings.ToLower(c.FileBase), "/bot") {
		c.FileBase += "/bot"
	}
	if c.PollRestartDelay == nil {
		d := 5.0
		c.PollRestartDelay = &d
	}
	if c.ReconnectIntervalSeconds <= 0 {
		c.ReconnectIntervalSeconds = 5
	}
	c.WebhookHost = strings.TrimSpace(c.WebhookHost)
	if c.WebhookHost == "" {
		c.WebhookHost = "0.0.0.0"
	}
	if c.WebhookPort == 0 {
		c.WebhookPort = 8443
	}
	c.WebhookPath = strings.TrimSpace(c.WebhookPath)
	if c.WebhookPath == "" {
		c.WebhookPath = "/telegram/webhook"
	}
	if !strings.HasPrefix(c.WebhookPath, "/") {
		c.WebhookPath = "/" + c.WebhookPath
	}
	c.WebhookSecretToken = strings.TrimSpace(c.WebhookSecretToken)
	c.TextFormat = strings.ToLower(strings.TrimSpace(c.TextFormat))
	if c.TextFormat == "" {
		c.TextFormat = "plain"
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
	if c.TelegramToken == "" {
		return fmt.Errorf("%s.telegram_token is required", prefix)
	}
	if strings.ContainsAny(c.TelegramToken, " \t\r\n") {
		return fmt.Errorf("%s.telegram_token must not contain whitespace", prefix)
	}
	if !isHTTPURL(c.APIBase) {
		return fmt.Errorf("%s.telegram_api_base_url must be a valid http(s) URL", prefix)
	}
	if !isHTTPURL(c.FileBase) {
		return fmt.Errorf("%s.telegram_file_base_url must be a valid http(s) URL", prefix)
	}
	if c.PollRestartDelay != nil && (math.IsNaN(*c.PollRestartDelay) || math.IsInf(*c.PollRestartDelay, 0) || *c.PollRestartDelay <= 0) {
		return fmt.Errorf("%s.telegram_polling_restart_delay must be a positive number", prefix)
	}
	if c.ReconnectIntervalSeconds < 0 {
		return fmt.Errorf("%s.reconnect_interval_seconds must not be negative", prefix)
	}
	if c.webhookEnabled() {
		if c.WebhookPort < 1 || c.WebhookPort > 65535 {
			return fmt.Errorf("%s.telegram_webhook_port must be between 1 and 65535", prefix)
		}
		if c.WebhookHost == "" {
			return fmt.Errorf("%s.telegram_webhook_host is required", prefix)
		}
		if !strings.HasPrefix(c.WebhookPath, "/") {
			return fmt.Errorf("%s.telegram_webhook_path must start with /", prefix)
		}
		if strings.ContainsAny(c.WebhookSecretToken, " \t\r\n") {
			return fmt.Errorf("%s.telegram_webhook_secret_token must not contain whitespace", prefix)
		}
	}
	switch c.TextFormat {
	case "plain", "markdownv2":
	default:
		return fmt.Errorf("%s.telegram_text_format must be plain or markdownv2", prefix)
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
			"telegram_api_base_url":          defaultTelegramBase,
			"telegram_file_base_url":         defaultTelegramFile,
			"telegram_polling_restart_delay": 5,
			"telegram_command_register":      true,
			"telegram_webhook_enable":        false,
			"telegram_webhook_host":          "0.0.0.0",
			"telegram_webhook_port":          8443,
			"telegram_webhook_path":          "/telegram/webhook",
			"telegram_text_format":           "plain",
			"reconnect":                      true,
			"reconnect_interval_seconds":     5,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "实例名称", Type: "text", Placeholder: "telegram-main",
				Description: "实例唯一名称，作为 bot 的配置名称（单实例可留空，默认 telegram）"},
			{Key: "telegram_token", Label: "Bot Token", Type: "secret", Required: true,
				Placeholder: "123456789:AA...", Description: "Telegram BotFather 签发的 Bot Token"},
			{Key: "telegram_api_base_url", Label: "Bot API Base URL", Type: "text",
				Default: defaultTelegramBase, Description: "Telegram Bot API 地址，默认官方地址；自建/反代时可修改，末尾需保留 /bot"},
			{Key: "telegram_file_base_url", Label: "File API Base URL", Type: "text",
				Default: defaultTelegramFile, Description: "Telegram 文件下载接口地址，默认官方地址"},
			{Key: "telegram_polling_restart_delay", Label: "断线重连间隔（秒）", Type: "number",
				Default: 5, Description: "getUpdates 轮询失败后的重启等待秒数，最小 0.1"},
			{Key: "telegram_command_register", Label: "注册 Bot 命令", Type: "switch",
				Default: true, Description: "兼容 AstrBot 配置字段；外置适配器当前仅保存配置，不自动上传命令列表"},
			{Key: "telegram_webhook_enable", Label: "Enable webhook mode", Type: "switch", Default: false,
				Description: "When enabled, receive updates from a local Telegram webhook HTTP server instead of getUpdates polling"},
			{Key: "telegram_webhook_host", Label: "Webhook host", Type: "text", Default: "0.0.0.0"},
			{Key: "telegram_webhook_port", Label: "Webhook port", Type: "number", Default: 8443},
			{Key: "telegram_webhook_path", Label: "Webhook path", Type: "text", Default: "/telegram/webhook"},
			{Key: "telegram_webhook_secret_token", Label: "Webhook secret token", Type: "secret",
				Description: "Optional X-Telegram-Bot-Api-Secret-Token value required on inbound webhook requests"},
			{Key: "telegram_text_format", Label: "Outbound text format", Type: "select",
				Options: []string{"plain", "markdownv2"}, Default: "plain",
				Description: "plain keeps text unescaped; markdownv2 escapes text and sets parse_mode=MarkdownV2"},
			{Key: "reconnect", Label: "断线自动重连", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "重连间隔（秒）", Type: "number", Default: 5},
		},
	}
}
