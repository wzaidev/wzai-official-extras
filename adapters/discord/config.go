package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	adapterName        = "discord"
	version            = "1.0.0"
	adapterDescription = "Discord Gateway/REST adapter (ported from AstrBot)"
	defaultDiscordAPI  = "https://discord.com/api/v10"
)

// InstanceConfig mirrors the core AstrBot Discord platform config. Short
// aliases (bot_token / token / proxy) are also accepted.
type InstanceConfig struct {
	Name         string `json:"name"`
	DiscordToken string `json:"discord_token"`
	BotToken     string `json:"bot_token"`
	Token        string `json:"token"`

	DiscordProxy string `json:"discord_proxy"`
	Proxy        string `json:"proxy"`

	APIBase      string `json:"discord_api_base"`
	GatewayURL   string `json:"discord_gateway_url"`
	AllowBotMsgs bool   `json:"discord_allow_bot_messages"`

	CommandRegister *bool `json:"discord_command_register"`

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
	c.DiscordToken = strings.TrimSpace(firstNonEmpty(c.DiscordToken, c.BotToken, c.Token))
	c.DiscordProxy = strings.TrimSpace(firstNonEmpty(c.DiscordProxy, c.Proxy))
	c.APIBase = strings.TrimRight(strings.TrimSpace(firstNonEmpty(c.APIBase, defaultDiscordAPI)), "/")
	c.GatewayURL = strings.TrimSpace(c.GatewayURL)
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
	if c.DiscordToken == "" {
		return fmt.Errorf("%s.discord_token is required", prefix)
	}
	if strings.ContainsAny(c.DiscordToken, " \t\r\n") {
		return fmt.Errorf("%s.discord_token must not contain whitespace", prefix)
	}
	if !isHTTPURL(c.APIBase) {
		return fmt.Errorf("%s.discord_api_base must be a valid http(s) URL", prefix)
	}
	if c.DiscordProxy != "" {
		u, err := url.Parse(c.DiscordProxy)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
			return fmt.Errorf("%s.discord_proxy must be a valid http(s) or socks5 URL", prefix)
		}
	}
	if c.GatewayURL != "" {
		u, err := url.Parse(c.GatewayURL)
		if err != nil || u.Host == "" || (u.Scheme != "ws" && u.Scheme != "wss" && u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("%s.discord_gateway_url must be a valid ws(s) URL", prefix)
		}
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
			"discord_api_base":           defaultDiscordAPI,
			"discord_allow_bot_messages": false,
			"discord_command_register":   true,
			"reconnect":                  true,
			"reconnect_interval_seconds": 5,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "discord-main",
				Description: "Unique instance name (defaults to discord for a single unnamed instance)"},
			{Key: "discord_token", Label: "Bot Token", Type: "secret", Required: true,
				Description: "Discord Bot Token from the Developer Portal"},
			{Key: "discord_proxy", Label: "Proxy", Type: "text",
				Placeholder: "http://127.0.0.1:7890",
				Description: "Optional HTTP(S)/SOCKS5 proxy used for REST and Gateway connections"},
			{Key: "discord_allow_bot_messages", Label: "Allow bot messages", Type: "switch", Default: false,
				Description: "Whether to forward messages authored by other bots (own messages are always filtered)"},
			{Key: "discord_command_register", Label: "Register slash commands", Type: "switch", Default: true,
				Description: "Accepted for AstrBot compatibility; slash command registration is not implemented"},
			{Key: "discord_api_base", Label: "REST API base", Type: "text", Default: defaultDiscordAPI,
				Description: "Discord REST API base URL (override for proxies/tests)"},
			{Key: "discord_gateway_url", Label: "Gateway URL override", Type: "text",
				Description: "Optional explicit WebSocket gateway URL; normally discovered via /gateway/bot"},
			{Key: "reconnect", Label: "Reconnect on disconnect", Type: "switch", Default: true},
			{Key: "reconnect_interval_seconds", Label: "Reconnect interval (s)", Type: "number", Default: 5},
		},
	}
}
