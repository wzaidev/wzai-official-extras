// Package ycommon holds small helpers shared by the yenai assistant,
// group-admin and moderation modules: alias-aware mutable config overrides,
// permission checks, the shared moderation list store, Chinese number/time
// parsing and a lifecycle hook used on plugin shutdown.
package ycommon

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// Cfg is a small layer over ykit.Runtime.Config() that keeps command-modified
// values in memory. Values that were modified at runtime win over the plugin
// config until the plugin is restarted. Lookups accept both top-level keys
// (config/groupAdmin.yaml style) and keys nested under a "groupAdmin" object.
type Cfg struct {
	rt *ykit.Runtime

	mu        sync.RWMutex
	overrides map[string]any
}

// NewCfg creates a Cfg bound to rt (rt.Config() is read dynamically).
func NewCfg(rt *ykit.Runtime) *Cfg {
	return &Cfg{rt: rt, overrides: map[string]any{}}
}

func normKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	return s
}

func pathKey(path ...string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = normKey(p)
	}
	return strings.Join(parts, "/")
}

func (c *Cfg) override(path []string) (any, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	v, ok := c.overrides[pathKey(path...)]
	return v, ok
}

func (c *Cfg) configValue(path []string) (any, bool) {
	if c == nil || c.rt == nil {
		return nil, false
	}
	cfg := c.rt.Config()
	if cfg == nil {
		return nil, false
	}
	if len(path) > 0 && normKey(path[0]) != "groupadmin" {
		if cfg.Has(path...) {
			return cfg.Any(path...), true
		}
		alt := append([]string{"groupAdmin"}, path...)
		if cfg.Has(alt...) {
			return cfg.Any(alt...), true
		}
		return nil, false
	}
	if cfg.Has(path...) {
		return cfg.Any(path...), true
	}
	return nil, false
}

// Get returns the raw value at path, checking runtime overrides first.
func (c *Cfg) Get(path ...string) (any, bool) {
	if c == nil {
		return nil, false
	}
	if v, ok := c.override(path); ok {
		return v, true
	}
	return c.configValue(path)
}

// Set stores an in-memory override for path.
func (c *Cfg) Set(v any, path ...string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.overrides == nil {
		c.overrides = map[string]any{}
	}
	c.overrides[pathKey(path...)] = v
	c.mu.Unlock()
}

func (c *Cfg) StringOr(def string, path ...string) string {
	v, ok := c.Get(path...)
	if !ok || v == nil {
		return def
	}
	s := AnyToString(v)
	if s == "" {
		return def
	}
	return s
}

func (c *Cfg) BoolOr(def bool, path ...string) bool {
	v, ok := c.Get(path...)
	if !ok {
		return def
	}
	b, ok := anyToBool(v)
	if !ok {
		return def
	}
	return b
}

func (c *Cfg) IntOr(def int, path ...string) int {
	v, ok := c.Get(path...)
	if !ok {
		return def
	}
	n, ok := AnyToInt(v)
	if !ok {
		return def
	}
	return n
}

func (c *Cfg) Float64Or(def float64, path ...string) float64 {
	v, ok := c.Get(path...)
	if !ok {
		return def
	}
	switch x := v.(type) {
	case float64:
		return x
	case float32:
		return float64(x)
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, err := x.Float64()
		if err == nil {
			return f
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f
		}
	}
	return def
}

func (c *Cfg) StringList(path ...string) []string {
	v, ok := c.Get(path...)
	if !ok || v == nil {
		return nil
	}
	return AnyToStringList(v)
}

func (c *Cfg) SetStringList(list []string, path ...string) {
	cp := append([]string(nil), list...)
	c.Set(cp, path...)
}

func (c *Cfg) Map(path ...string) map[string]any {
	v, ok := c.Get(path...)
	if !ok {
		return nil
	}
	switch m := v.(type) {
	case map[string]any:
		return m
	case map[string]string:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	}
	return nil
}

// StringMap returns a string-keyed scalar map (used by groupVerify.SuccessMsgs).
func (c *Cfg) StringMap(path ...string) map[string]string {
	m := c.Map(path...)
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = AnyToString(v)
	}
	return out
}

// AnyToString converts scalars to their compact string form.
func AnyToString(v any) string {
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

// AnyToInt parses ints, numeric floats and numeric strings.
func AnyToInt(v any) (int, bool) {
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
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
		if f, err := x.Float64(); err == nil {
			return int(f), true
		}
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

// AnyToStringList converts arrays or comma/newline separated strings to IDs.
func AnyToStringList(v any) []string {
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
			if s := strings.TrimSpace(AnyToString(item)); s != "" {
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
		if s := strings.TrimSpace(AnyToString(v)); s != "" {
			return []string{s}
		}
		return nil
	}
}

// AnyToMap converts a decoded JSON object to map[string]any.
func AnyToMap(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case map[string]string:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out
	}
	return nil
}
