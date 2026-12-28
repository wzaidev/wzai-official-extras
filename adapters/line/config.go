package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const (
	adapterName    = "line"
	adapterVersion = "1.0.0"
)

type InstanceConfig struct {
	Name               string `json:"name"`
	ChannelToken       string `json:"channel_token"`
	ChannelAccessToken string `json:"channel_access_token"`
	ChannelSecret      string `json:"channel_secret"`
	Host               string `json:"host"`
	Port               int    `json:"port"`
	Path               string `json:"path"`
	APIBaseURL         string `json:"api_base_url"`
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
			"name":         "line",
			"host":         "127.0.0.1",
			"port":         8080,
			"path":         "/line/webhook",
			"api_base_url": "https://api.line.me",
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "line",
				Description: "Unique instance name; also used as the adapter bot_id."},
			{Key: "channel_token", Label: "Channel access token", Type: "secret", Required: true,
				Description: "LINE Messaging API channel access token (alias: channel_access_token)."},
			{Key: "channel_secret", Label: "Channel secret", Type: "secret", Required: true,
				Description: "Used to verify X-Line-Signature webhook HMAC-SHA256."},
			{Key: "host", Label: "Webhook listen host", Type: "text", Default: "127.0.0.1"},
			{Key: "port", Label: "Webhook listen port", Type: "number", Default: 8080},
			{Key: "path", Label: "Webhook path", Type: "text", Default: "/line/webhook"},
			{Key: "api_base_url", Label: "LINE API base URL", Type: "text", Default: "https://api.line.me"},
		},
	}
}

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	if strings.TrimSpace(payload) == "" {
		return nil, fmt.Errorf("line: adapters.line.instances is required")
	}
	var env struct {
		Instances []InstanceConfig `json:"instances"`
	}
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		return nil, fmt.Errorf("line: bad config: %w", err)
	}
	if len(env.Instances) == 0 {
		return nil, fmt.Errorf("line: adapters.line.instances is required")
	}
	seen := map[string]int{}
	for i := range env.Instances {
		c := &env.Instances[i]
		normalizeInstance(c, i)
		if err := validateInstance(*c, i); err != nil {
			return nil, err
		}
		if prev, ok := seen[c.Name]; ok {
			return nil, fmt.Errorf("line: instances[%d].name %q duplicates instances[%d]", i, c.Name, prev)
		}
		seen[c.Name] = i
	}
	return env.Instances, nil
}

func normalizeInstance(c *InstanceConfig, index int) {
	if strings.TrimSpace(c.Name) == "" {
		if index == 0 {
			c.Name = adapterName
		} else {
			c.Name = fmt.Sprintf("%s-%d", adapterName, index+1)
		}
	}
	c.Name = strings.TrimSpace(c.Name)
	if strings.TrimSpace(c.ChannelToken) == "" {
		c.ChannelToken = c.ChannelAccessToken
	}
	c.ChannelToken = strings.TrimSpace(c.ChannelToken)
	c.ChannelSecret = strings.TrimSpace(c.ChannelSecret)
	if strings.TrimSpace(c.Host) == "" {
		c.Host = "127.0.0.1"
	}
	c.Host = strings.TrimSpace(c.Host)
	if c.Port == 0 {
		c.Port = 8080
	}
	if strings.TrimSpace(c.Path) == "" {
		c.Path = "/line/webhook"
	}
	c.Path = strings.TrimSpace(c.Path)
	if !strings.HasPrefix(c.Path, "/") {
		c.Path = "/" + c.Path
	}
	if strings.TrimSpace(c.APIBaseURL) == "" {
		c.APIBaseURL = "https://api.line.me"
	}
	c.APIBaseURL = strings.TrimRight(strings.TrimSpace(c.APIBaseURL), "/")
}

func validateInstance(c InstanceConfig, index int) error {
	prefix := fmt.Sprintf("line: instances[%d]", index)
	if c.ChannelToken == "" {
		return fmt.Errorf("%s.channel_token is required", prefix)
	}
	if c.ChannelSecret == "" {
		return fmt.Errorf("%s.channel_secret is required", prefix)
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("%s.port out of range", prefix)
	}
	if !strings.HasPrefix(c.Path, "/") {
		return fmt.Errorf("%s.path must start with /", prefix)
	}
	u, err := url.Parse(c.APIBaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%s.api_base_url must be a valid http(s) URL", prefix)
	}
	return nil
}
