package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	adapterName    = "webchat"
	adapterVersion = "1.0.0"
)

type InstanceConfig struct {
	Name           string `json:"name"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	Token          string `json:"token"`
	HistoryPath    string `json:"history_path"`
	MaxHistory     int    `json:"max_history"`
	MediaDir       string `json:"media_dir"`
	MaxUploadBytes int64  `json:"max_upload_bytes"`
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
			"name":             "webchat",
			"host":             "127.0.0.1",
			"port":             18080,
			"max_history":      200,
			"max_upload_bytes": 10485760,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "webchat",
				Description: "Unique instance name; also used as the adapter bot_id."},
			{Key: "host", Label: "Listen host", Type: "text", Default: "127.0.0.1",
				Description: "Bind address for the standalone WebChat HTTP + WebSocket server. Use 0.0.0.0 to expose it."},
			{Key: "port", Label: "Listen port", Type: "number", Required: true, Default: 18080,
				Description: "Pick a port that does not collide with the wzai WebUI (default WebUI port is 6185)."},
			{Key: "token", Label: "Access token", Type: "secret",
				Description: "Optional bearer token required by /api/* and /ws. Empty means no authentication."},
			{Key: "history_path", Label: "History data file", Type: "text",
				Description: "Optional JSON file path for persistent chat history (atomic write). Empty keeps history in memory."},
			{Key: "max_history", Label: "Max history entries", Type: "number", Default: 200,
				Description: "Maximum retained history entries (1..5000)."},
			{Key: "media_dir", Label: "Uploaded media directory", Type: "text",
				Description: "Optional directory to persist uploaded attachments; empty keeps them in memory."},
			{Key: "max_upload_bytes", Label: "Max upload size (bytes)", Type: "number", Default: 10485760,
				Description: "Maximum attachment upload size in bytes (1..67108864)."},
		},
	}
}

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	if strings.TrimSpace(payload) == "" {
		return nil, fmt.Errorf("webchat: adapters.webchat.instances is required")
	}
	var env struct {
		Instances []InstanceConfig `json:"instances"`
	}
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		return nil, fmt.Errorf("webchat: bad config: %w", err)
	}
	if len(env.Instances) == 0 {
		return nil, fmt.Errorf("webchat: adapters.webchat.instances is required")
	}
	seen := map[string]int{}
	for i := range env.Instances {
		c := &env.Instances[i]
		normalizeInstance(c, i)
		if err := validateInstance(*c, i); err != nil {
			return nil, err
		}
		if prev, ok := seen[c.Name]; ok {
			return nil, fmt.Errorf("webchat: instances[%d].name %q duplicates instances[%d]", i, c.Name, prev)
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
	if strings.TrimSpace(c.Host) == "" {
		c.Host = "127.0.0.1"
	}
	c.Host = strings.TrimSpace(c.Host)
	if c.Port == 0 {
		c.Port = 18080
	}
	c.Token = strings.TrimSpace(c.Token)
	c.HistoryPath = strings.TrimSpace(c.HistoryPath)
	c.MediaDir = strings.TrimSpace(c.MediaDir)
	if c.MaxHistory <= 0 {
		c.MaxHistory = 200
	}
	if c.MaxUploadBytes <= 0 {
		c.MaxUploadBytes = 10 << 20
	}
}

func validateInstance(c InstanceConfig, index int) error {
	prefix := fmt.Sprintf("webchat: instances[%d]", index)
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("%s.port out of range", prefix)
	}
	if strings.TrimSpace(c.Host) == "" {
		return fmt.Errorf("%s.host is required", prefix)
	}
	if c.MaxHistory < 1 || c.MaxHistory > 5000 {
		return fmt.Errorf("%s.max_history must be between 1 and 5000", prefix)
	}
	if c.MaxUploadBytes < 1 || c.MaxUploadBytes > 64<<20 {
		return fmt.Errorf("%s.max_upload_bytes must be between 1 and 67108864", prefix)
	}
	return nil
}
