package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const (
	adapterName    = "aiocqhttp"
	adapterVersion = "1.0.0"
)

const (
	protocolWS        = "ws"
	protocolWSReverse = "ws-reverse"
	protocolHTTP      = "http"
)

type InstanceConfig struct {
	Name                 string            `json:"name"`
	Protocol             string            `json:"protocol"`
	Host                 string            `json:"host"`
	Port                 int               `json:"port"`
	Path                 string            `json:"path"`
	Token                string            `json:"token"`
	AccessToken          string            `json:"access_token"`
	Reconnect            *bool             `json:"reconnect"`
	ReconnectInterval    int               `json:"reconnect_interval"`
	MaxReconnectAttempts int               `json:"max_reconnect_attempts"`
	Headers              map[string]string `json:"headers,omitempty"`
	APIBaseURL           string            `json:"api_base_url,omitempty"`
	SelfID               string            `json:"self_id,omitempty"`
	Secret               string            `json:"secret,omitempty"`
	SSEPath              string            `json:"sse_path,omitempty"`
	MessageFormat        string            `json:"message_format,omitempty"`
	MemberCacheTTL       int               `json:"member_cache_ttl,omitempty"`

	// AstrBot aiocqhttp legacy field names.
	WSReverseHost  string `json:"ws_reverse_host"`
	WSReversePort  int    `json:"ws_reverse_port"`
	WSReverseToken string `json:"ws_reverse_token"`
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
			"name":               "aiocqhttp",
			"protocol":           protocolWS,
			"host":               "127.0.0.1",
			"port":               3001,
			"path":               "/",
			"reconnect":          true,
			"reconnect_interval": 3000,
			"message_format":     "array",
			"member_cache_ttl":   300,
		},
		InstanceFields: []AdapterField{
			{Key: "name", Label: "Instance name", Type: "text", Placeholder: "aiocqhttp"},
			{Key: "protocol", Label: "Protocol", Type: "select", Default: protocolWS,
				Options:     []string{protocolWS, protocolWSReverse, protocolHTTP},
				Description: "ws = connect forward to OneBot v11 WS server; ws-reverse = listen for OneBot reverse WS; http = listen for OneBot HTTP POST events and call HTTP API."},
			{Key: "host", Label: "Host", Type: "text", Required: true, Default: "127.0.0.1",
				Description: "ws: OneBot server host; ws-reverse/http: local listen address."},
			{Key: "port", Label: "Port", Type: "number", Required: true, Default: 3001},
			{Key: "path", Label: "Path", Type: "text", Default: "/",
				Description: "WS/HTTP path; ws-reverse defaults to /, http defaults to /onebot."},
			{Key: "token", Label: "Token", Type: "secret",
				Description: "OneBot access token (Authorization: Bearer <token> / access_token query)."},
			{Key: "secret", Label: "HTTP X-Signature secret", Type: "secret",
				Description: "Optional HMAC-SHA1 secret for OneBot HTTP X-Signature validation (empty disables)."},
			{Key: "sse_path", Label: "HTTP SSE event path", Type: "text", Default: "/events",
				Description: "Optional GET SSE path on the HTTP event listener that streams received events."},
			{Key: "message_format", Label: "Outbound message format", Type: "select", Default: "array",
				Options:     []string{"array", "string"},
				Description: "array = OneBot segment array; string = CQ-code string."},
			{Key: "member_cache_ttl", Label: "Group member cache TTL (s)", Type: "number", Default: 300},
			{Key: "reconnect", Label: "Auto reconnect (ws)", Type: "switch", Default: true},
			{Key: "reconnect_interval", Label: "Reconnect interval (ms)", Type: "number", Default: 3000},
			{Key: "max_reconnect_attempts", Label: "Max reconnect attempts", Type: "number", Default: 0,
				Description: "0 means unlimited."},
			{Key: "api_base_url", Label: "HTTP API base URL (http mode)", Type: "text",
				Default: "http://127.0.0.1:5700", Description: "OneBot v11 HTTP API server for protocol=http."},
			{Key: "self_id", Label: "Self ID fallback", Type: "text",
				Description: "Optional bot account id fallback when get_login_info is unavailable."},
			{Key: "ws_reverse_host", Label: "AstrBot ws_reverse_host", Type: "text",
				Description: "Legacy alias; used when protocol=ws-reverse and host is empty."},
			{Key: "ws_reverse_port", Label: "AstrBot ws_reverse_port", Type: "number",
				Description: "Legacy alias; used when protocol=ws-reverse and port is 0."},
			{Key: "ws_reverse_token", Label: "AstrBot ws_reverse_token", Type: "secret",
				Description: "Legacy alias for token."},
		},
	}
}

func parseConfigPayload(payload string) ([]InstanceConfig, error) {
	if strings.TrimSpace(payload) == "" {
		return nil, fmt.Errorf("aiocqhttp: adapters.aiocqhttp.instances is required")
	}
	var env struct {
		Instances []InstanceConfig `json:"instances"`
	}
	if err := json.Unmarshal([]byte(payload), &env); err != nil {
		return nil, fmt.Errorf("aiocqhttp: bad config: %w", err)
	}
	if len(env.Instances) == 0 {
		return nil, fmt.Errorf("aiocqhttp: adapters.aiocqhttp.instances is required")
	}
	seen := map[string]int{}
	for i := range env.Instances {
		c := &env.Instances[i]
		normalizeInstance(c, i)
		if err := validateInstance(*c, i); err != nil {
			return nil, err
		}
		if prev, ok := seen[c.Name]; ok {
			return nil, fmt.Errorf("aiocqhttp: instances[%d].name %q duplicates instances[%d]", i, c.Name, prev)
		}
		seen[c.Name] = i
	}
	return env.Instances, nil
}

func normalizeInstance(c *InstanceConfig, index int) {
	if strings.TrimSpace(c.Protocol) == "" {
		if c.WSReverseHost != "" || c.WSReversePort != 0 || c.WSReverseToken != "" {
			c.Protocol = protocolWSReverse
		} else {
			c.Protocol = protocolWS
		}
	}
	c.Protocol = strings.ToLower(strings.TrimSpace(c.Protocol))
	if strings.TrimSpace(c.Host) == "" {
		c.Host = c.WSReverseHost
	}
	if strings.TrimSpace(c.Host) == "" {
		if c.Protocol == protocolWSReverse {
			c.Host = "0.0.0.0"
		} else {
			c.Host = "127.0.0.1"
		}
	}
	c.Host = strings.TrimSpace(c.Host)
	if c.Port == 0 {
		c.Port = c.WSReversePort
	}
	if c.Port == 0 {
		if c.Protocol == protocolWSReverse {
			c.Port = 6199
		} else {
			c.Port = 3001
		}
	}
	if strings.TrimSpace(c.Path) == "" {
		if c.Protocol == protocolHTTP {
			c.Path = "/onebot"
		} else {
			c.Path = "/"
		}
	}
	c.Path = strings.TrimSpace(c.Path)
	if !strings.HasPrefix(c.Path, "/") {
		c.Path = "/" + c.Path
	}
	if strings.TrimSpace(c.Token) == "" {
		c.Token = c.AccessToken
	}
	if strings.TrimSpace(c.Token) == "" {
		c.Token = c.WSReverseToken
	}
	c.Token = strings.TrimSpace(c.Token)
	if c.Reconnect == nil {
		v := true
		c.Reconnect = &v
	}
	if c.ReconnectInterval <= 0 {
		c.ReconnectInterval = 3000
	}
	if c.MaxReconnectAttempts < 0 {
		c.MaxReconnectAttempts = 0
	}
	if strings.TrimSpace(c.APIBaseURL) == "" {
		if c.Protocol == protocolHTTP {
			c.APIBaseURL = "http://127.0.0.1:5700"
		}
	}
	c.APIBaseURL = strings.TrimRight(strings.TrimSpace(c.APIBaseURL), "/")
	c.SelfID = strings.TrimSpace(c.SelfID)
	c.Secret = strings.TrimSpace(c.Secret)
	if strings.TrimSpace(c.SSEPath) == "" {
		c.SSEPath = "/events"
	}
	c.SSEPath = strings.TrimSpace(c.SSEPath)
	if !strings.HasPrefix(c.SSEPath, "/") {
		c.SSEPath = "/" + c.SSEPath
	}
	if strings.TrimSpace(c.MessageFormat) == "" {
		c.MessageFormat = "array"
	}
	c.MessageFormat = strings.ToLower(strings.TrimSpace(c.MessageFormat))
	if c.MemberCacheTTL <= 0 {
		c.MemberCacheTTL = 300
	}
	if strings.TrimSpace(c.Name) == "" {
		if index == 0 {
			c.Name = adapterName
		} else {
			c.Name = fmt.Sprintf("%s-%d", adapterName, index+1)
		}
	}
	c.Name = strings.TrimSpace(c.Name)
}

func validateInstance(c InstanceConfig, index int) error {
	prefix := fmt.Sprintf("aiocqhttp: instances[%d]", index)
	switch c.Protocol {
	case protocolWS, protocolWSReverse, protocolHTTP:
	default:
		return fmt.Errorf("%s.protocol must be %q, %q or %q", prefix, protocolWS, protocolWSReverse, protocolHTTP)
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("%s.port out of range", prefix)
	}
	if c.Protocol == protocolHTTP {
		u, err := url.Parse(c.APIBaseURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("%s.api_base_url must be a valid http(s) URL for protocol=http", prefix)
		}
	}
	if c.MessageFormat != "array" && c.MessageFormat != "string" {
		return fmt.Errorf("%s.message_format must be %q or %q", prefix, "array", "string")
	}
	return nil
}
