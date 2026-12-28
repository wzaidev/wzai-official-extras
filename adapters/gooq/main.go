// Command gooq_adapter is an optional external wzai adapter plugin backed by
// github.com/wzaidev/gooq. It is compiled as a native shared library and is a
// separate Go module with its own AGPL-3.0-only license; see README.md.
package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

var defaultAdapter = newPluginAdapter()

func handleCall(method, payload string) string {
	switch method {
	case "plugin.register":
		return registerResponse()
	case "plugin.setup":
		return `{"ok":true}`
	case "plugin.shutdown":
		calls := defaultAdapter.Stop("plugin shutdown")
		return jsonString(map[string]any{"ok": true, "host": calls})
	case "adapter.validate":
		if _, err := parseConfigPayload(payload); err != nil {
			return errorJSON(err)
		}
		return `{"ok":true}`
	case "adapter.start":
		if err := defaultAdapter.Start([]byte(payload)); err != nil {
			return errorJSON(err)
		}
		return `{"result":"ok"}`
	case "adapter.stop":
		var req struct {
			Reason string `json:"reason"`
		}
		if strings.TrimSpace(payload) != "" {
			_ = json.Unmarshal([]byte(payload), &req)
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = "stopped"
		}
		calls := defaultAdapter.Stop(reason)
		return jsonString(map[string]any{"result": "ok", "host": calls})
	case "adapter.instances":
		return jsonString(defaultAdapter.Instances())
	case "adapter.send":
		sent, err := defaultAdapter.Send([]byte(payload))
		if err != nil {
			return errorJSON(err)
		}
		return jsonString(map[string]any{"result": sent})
	case "adapter.api":
		res, err := defaultAdapter.API([]byte(payload))
		if err != nil {
			return errorJSON(err)
		}
		return jsonString(map[string]any{"result": res})
	case "adapter.poll":
		// Background gooq goroutines enqueue adapter.emit calls; the host
		// periodically polls this method and serves the returned host array.
		calls := defaultAdapter.Poll()
		return jsonString(map[string]any{"host": calls})
	default:
		return errorJSON(fmt.Errorf("unknown method: %s", method))
	}
}

func registerResponse() string {
	return jsonString(map[string]any{
		"name":        adapterName,
		"kind":        "adapter",
		"version":     version,
		"description": "gooq QQ PC protocol adapter (external plugin, AGPL-3.0-only)",
		"permissions": []string{"adapter", "log", "events"},
		"schema":      adapterSchema(),
	})
}

func errorJSON(err error) string {
	raw, _ := json.Marshal(map[string]any{"error": err.Error()})
	return string(raw)
}

func jsonString(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return errorJSON(err)
	}
	return string(raw)
}
