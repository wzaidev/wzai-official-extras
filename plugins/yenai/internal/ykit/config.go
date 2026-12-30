// Package ykit is the shared bridge layer for the yenai wzai plugin.
//
// It provides:
//   - Event parsing and message helpers (event.go)
//   - An asynchronous HostClient driven by the host plugin.poll bridge (host.go)
//   - Config lookup with camelCase / snake_case aliases (config.go)
//   - A command / passive-event Dispatcher (dispatch.go)
//   - Runtime counters (stats.go) and a small TTL cache (cache.go)
//
// Feature modules (status panel, assistant, groupAdmin, ...) should import
// this package instead of talking to the host protocol directly.
package ykit

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Config is a read-only view over a JSON object (for example the map returned
// by host.getPluginConfig). Lookups accept camelCase, snake_case and
// kebab-case spellings interchangeably at every path segment.
type Config struct {
	m map[string]any
}

// NewConfig wraps a decoded JSON object. A nil map yields an empty config.
func NewConfig(m map[string]any) *Config {
	if m == nil {
		m = map[string]any{}
	}
	return &Config{m: m}
}

// EmptyConfig returns a config with no keys.
func EmptyConfig() *Config { return &Config{m: map[string]any{}} }

// ParseConfig decodes a JSON object. Empty / null input yields an empty config
// and no error.
func ParseConfig(raw []byte) (*Config, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return EmptyConfig(), nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return nil, fmt.Errorf("ykit: bad config JSON: %w", err)
	}
	return NewConfig(m), nil
}

// ParseConfigJSON is like ParseConfig but never fails: malformed input returns
// an empty config alongside the error.
func ParseConfigJSON(raw json.RawMessage) (*Config, error) {
	return ParseConfig(raw)
}

// Map returns the underlying map. Callers must not mutate it.
func (c *Config) Map() map[string]any {
	if c == nil {
		return map[string]any{}
	}
	return c.m
}

// Unwrap returns the underlying map (same as Map) so it can be embedded in
// other config structures.
func (c *Config) Unwrap() map[string]any { return c.Map() }

func normKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	return s
}

// lookupMap finds key in m using exact match first and normalized alias match
// otherwise. It returns the value, the actual key and whether it was found.
func lookupMap(m map[string]any, key string) (any, string, bool) {
	if m == nil {
		return nil, "", false
	}
	if v, ok := m[key]; ok {
		return v, key, true
	}
	want := normKey(key)
	if want == "" {
		return nil, "", false
	}
	for k, v := range m {
		if normKey(k) == want {
			return v, k, true
		}
	}
	return nil, "", false
}

// lookup walks nested maps along path.
func (c *Config) lookup(path ...string) (any, bool) {
	if c == nil {
		return nil, false
	}
	var cur any = c.m
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		v, _, ok := lookupMap(m, key)
		if !ok {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

// Has reports whether the path exists (even if its value is null).
func (c *Config) Has(path ...string) bool {
	_, ok := c.lookup(path...)
	return ok
}

// Get returns the raw value at path.
func (c *Config) Get(path ...string) (any, bool) {
	return c.lookup(path...)
}

// Any returns the raw value at path or nil.
func (c *Config) Any(path ...string) any {
	v, _ := c.lookup(path...)
	return v
}

// String returns the value at path as a string. Booleans become "true"/"false"
// and numbers use their shortest decimal representation. Missing values return
// "".
func (c *Config) String(path ...string) string {
	v, ok := c.lookup(path...)
	if !ok || v == nil {
		return ""
	}
	return anyToString(v)
}

// StringOr returns String(path) or def when the key is missing or empty.
func (c *Config) StringOr(def string, path ...string) string {
	v, ok := c.lookup(path...)
	if !ok || v == nil {
		return def
	}
	s := anyToString(v)
	if s == "" {
		return def
	}
	return s
}

// Bool interprets the value at path as a boolean. Strings accept
// true/false/1/0/yes/no/on/off (case-insensitive).
func (c *Config) Bool(path ...string) bool {
	v, ok := c.lookup(path...)
	if !ok {
		return false
	}
	b, _ := anyToBool(v)
	return b
}

// BoolOr returns Bool(path) or def when missing or unparseable.
func (c *Config) BoolOr(def bool, path ...string) bool {
	v, ok := c.lookup(path...)
	if !ok {
		return def
	}
	b, ok := anyToBool(v)
	if !ok {
		return def
	}
	return b
}

// Int interprets the value at path as an integer.
func (c *Config) Int(path ...string) int {
	v, ok := c.lookup(path...)
	if !ok {
		return 0
	}
	n, _ := anyToInt(v)
	return n
}

// IntOr returns Int(path) or def when missing or unparseable.
func (c *Config) IntOr(def int, path ...string) int {
	v, ok := c.lookup(path...)
	if !ok {
		return def
	}
	n, ok := anyToInt(v)
	if !ok {
		return def
	}
	return n
}

// Float64 interprets the value at path as a float64.
func (c *Config) Float64(path ...string) float64 {
	v, ok := c.lookup(path...)
	if !ok {
		return 0
	}
	f, _ := anyToFloat(v)
	return f
}

// Float64Or returns Float64(path) or def when missing or unparseable.
func (c *Config) Float64Or(def float64, path ...string) float64 {
	v, ok := c.lookup(path...)
	if !ok {
		return def
	}
	f, ok := anyToFloat(v)
	if !ok {
		return def
	}
	return f
}

// StringList returns the value at path as a string slice. A scalar value
// becomes a single-element list; a comma/newline separated string is split.
// Missing values return nil.
func (c *Config) StringList(path ...string) []string {
	v, ok := c.lookup(path...)
	if !ok || v == nil {
		return nil
	}
	return anyToStringList(v)
}

// Map returns the value at path as a map (nil when missing or not an object).
func (c *Config) MapAt(path ...string) map[string]any {
	v, ok := c.lookup(path...)
	if !ok {
		return nil
	}
	m, _ := v.(map[string]any)
	return m
}

// Sub returns a nested object at path as its own Config view.
func (c *Config) Sub(path ...string) *Config {
	m := c.MapAt(path...)
	if m == nil {
		return EmptyConfig()
	}
	return &Config{m: m}
}

func anyToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case json.Number:
		return x.String()
	case fmt.Stringer:
		return x.String()
	default:
		return ""
	}
}

func anyToBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "1", "yes", "on", "enable", "enabled":
			return true, true
		case "false", "0", "no", "off", "disable", "disabled", "":
			return false, true
		}
		return false, false
	case float64:
		return x != 0, true
	case int:
		return x != 0, true
	case int64:
		return x != 0, true
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return false, false
		}
		return f != 0, true
	}
	return false, false
}

func anyToInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case int32:
		return int(x), true
	case float64:
		return int(x), true
	case float32:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			f, ferr := x.Float64()
			if ferr != nil {
				return 0, false
			}
			return int(f), true
		}
		return int(n), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if n, err := strconv.Atoi(s); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f), true
		}
	}
	return 0, false
}

func anyToFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func anyToStringList(v any) []string {
	switch x := v.(type) {
	case []string:
		out := make([]string, 0, len(x))
		for _, s := range x {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s := strings.TrimSpace(anyToString(item))
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		fields := strings.FieldsFunc(x, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r'
		})
		out := make([]string, 0, len(fields))
		for _, f := range fields {
			if f = strings.TrimSpace(f); f != "" {
				out = append(out, f)
			}
		}
		return out
	case nil:
		return nil
	default:
		s := strings.TrimSpace(anyToString(v))
		if s == "" {
			return nil
		}
		return []string{s}
	}
}
