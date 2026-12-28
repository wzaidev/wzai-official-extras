package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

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

// decodeInstancePayloads accepts {"instances":[...]}, a bare array, an
// envelope wrapping the map in "config"/"adapters.<name>", or a single
// instance object.
func decodeInstancePayloads(adapter string, payload string) ([]json.RawMessage, error) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "null" {
		return nil, fmt.Errorf("%s: config with instances is required", adapter)
	}
	if trimmed[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
			return nil, fmt.Errorf("%s: bad config: %w", adapter, err)
		}
		return items, nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, fmt.Errorf("%s: bad config: %w", adapter, err)
	}
	if raw == nil {
		return nil, fmt.Errorf("%s: config with instances is required", adapter)
	}
	if cfg, ok := raw["config"].(map[string]any); ok {
		if _, ok := cfg["instances"]; ok {
			raw = cfg
		} else if adapters, ok := cfg["adapters"].(map[string]any); ok {
			if sub, ok := adapters[adapter].(map[string]any); ok {
				raw = sub
			}
		}
	}
	if adapters, ok := raw["adapters"].(map[string]any); ok {
		if sub, ok := adapters[adapter].(map[string]any); ok {
			raw = sub
		}
	}
	if v, ok := raw["instances"]; ok {
		encoded, _ := json.Marshal(v)
		var items []json.RawMessage
		if err := json.Unmarshal(encoded, &items); err != nil {
			return nil, fmt.Errorf("%s: bad instances: %w", adapter, err)
		}
		return items, nil
	}
	encoded, _ := json.Marshal(raw)
	return []json.RawMessage{json.RawMessage(encoded)}, nil
}

func defaultInstanceName(adapter string, index int) string {
	if index == 0 {
		return adapter
	}
	return fmt.Sprintf("%s-%d", adapter, index+1)
}

func validateInstanceName(adapter, name string) error {
	if name == "." || name == ".." {
		return fmt.Errorf("%s: instance name must not be . or ..", adapter)
	}
	if strings.ContainsAny(name, `/\\:*?"<>|`) {
		return fmt.Errorf("%s: instance name must not contain path separators or reserved characters", adapter)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s: instance name must not contain control characters", adapter)
		}
	}
	return nil
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func parseBoolFlag(raw json.RawMessage) (bool, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false, false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, true
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off":
			return false, true
		}
	}
	return false, false
}

func asMap(input any) map[string]any {
	if m, ok := input.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func toStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func parseOutgoingMessage(raw json.RawMessage) (*Message, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("bad message: %w", err)
		}
		return &Message{
			Segments: []Segment{{Type: "text", Data: map[string]string{"text": s}}},
			Raw:      s,
		}, nil
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("bad message: %w", err)
	}
	if len(m.Segments) == 0 {
		var alt struct {
			Text    string `json:"text"`
			Content string `json:"content"`
			Raw     string `json:"raw_message"`
		}
		_ = json.Unmarshal(raw, &alt)
		t := firstNonEmpty(alt.Text, alt.Content, alt.Raw)
		if t != "" {
			m.Segments = []Segment{{Type: "text", Data: map[string]string{"text": t}}}
			m.Raw = t
		}
	}
	for i := range m.Segments {
		if m.Segments[i].Data == nil {
			m.Segments[i].Data = map[string]string{}
		}
	}
	return &m, nil
}
