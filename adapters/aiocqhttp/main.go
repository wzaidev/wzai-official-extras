package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

var defaultAdapter = newPluginAdapter()

func handleCall(method, payload string) (resp string) {
	defer func() {
		if r := recover(); r != nil {
			resp = errorJSON(fmt.Errorf("panic: %v", r))
		}
	}()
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
		return jsonString(map[string]any{"result": "ok", "host": defaultAdapter.Poll()})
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
		return jsonString(map[string]any{"host": defaultAdapter.Poll()})
	default:
		return errorJSON(fmt.Errorf("unknown method: %s", method))
	}
}

func registerResponse() string {
	return jsonString(map[string]any{
		"name":        adapterName,
		"kind":        "adapter",
		"version":     adapterVersion,
		"description": "OneBot v11 / aiocqhttp adapter (forward/reverse WebSocket and HTTP, AstrBot aiocqhttp port)",
		"permissions": []string{"adapter", "events", "log", "send_message", "network"},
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
