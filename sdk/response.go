package sdk

import (
	"encoding/json"
	"fmt"
)

// Envelope is the standard plugin response envelope understood by
// pluginhost (see Handle.processPluginResponse):
//
//	{"result": ..., "host": [...], "error": "..."}
//
// The host serves every entry of "host" synchronously, turns a non-empty
// "error" into a Go error, and unwraps a non-null "result" for the caller.
// Responses that are not envelopes (e.g. a bare array from adapter.instances
// or the bare object from plugin.register) pass through unchanged.
type Envelope struct {
	Result any        `json:"result,omitempty"`
	Host   []HostCall `json:"host,omitempty"`
	Error  string     `json:"error,omitempty"`
}

// JSON marshals v without wrapping it in a response envelope. It is used for
// bare responses such as plugin.register info and adapter.instances arrays.
// If marshaling fails it returns an error envelope instead of an empty string.
func JSON(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ErrorfJSON("encode response: %v", err)
	}
	return string(raw)
}

// ResultJSON returns {"result": v}.
func ResultJSON(v any) string {
	raw, err := json.Marshal(struct {
		Result any `json:"result"`
	}{Result: v})
	if err != nil {
		return ErrorfJSON("encode result: %v", err)
	}
	return string(raw)
}

// ResultHostJSON returns {"result": v, "host": [...]}. "host" is omitted when
// calls is empty. Use it for adapter.start / adapter.stop / plugin.shutdown
// responses that both return a result and announce synchronous host calls
// (for example bot_connected / bot_disconnected).
func ResultHostJSON(v any, calls []HostCall) string {
	raw, err := json.Marshal(struct {
		Result any        `json:"result"`
		Host   []HostCall `json:"host,omitempty"`
	}{Result: v, Host: calls})
	if err != nil {
		return ErrorfJSON("encode result: %v", err)
	}
	return string(raw)
}

// HostJSON returns {"host": [...]} with "host" always present (an empty array
// when there are no calls). Use it for adapter.poll.
func HostJSON(calls []HostCall) string {
	if calls == nil {
		calls = []HostCall{}
	}
	raw, err := json.Marshal(struct {
		Host []HostCall `json:"host"`
	}{Host: calls})
	if err != nil {
		return ErrorfJSON("encode host calls: %v", err)
	}
	return string(raw)
}

// ErrorJSON returns {"error": msg}. A non-empty top-level "error" makes the
// host treat the call as failed.
func ErrorJSON(msg string) string {
	raw, _ := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: msg})
	return string(raw)
}

// ErrorfJSON returns {"error": fmt.Sprintf(format, args...)}.
func ErrorfJSON(format string, args ...any) string {
	return ErrorJSON(fmt.Sprintf(format, args...))
}

// OK returns {"ok":true}.
func OK() string {
	return `{"ok":true}`
}
