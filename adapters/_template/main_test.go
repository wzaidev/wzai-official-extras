package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wzaidev/wzai-official-extras/sdk"
)

func newTestMux(t *testing.T) *sdk.Mux {
	t.Helper()
	meta, err := sdk.ParseMetadata(metadataJSON)
	if err != nil {
		t.Fatalf("parse plugin.json: %v", err)
	}
	return buildMux(meta, newExampleAdapter())
}

func callJSON(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("response is not JSON: %v (%q)", err, raw)
	}
	return out
}

func TestTemplateProtocol(t *testing.T) {
	mux := newTestMux(t)

	// plugin.register returns name/kind/version/description/permissions/schema.
	reg := callJSON(t, mux.Dispatch(sdk.MethodPluginRegister, ""))
	if reg["name"] != "example" || reg["kind"] != "adapter" || reg["version"] == "" {
		t.Fatalf("register = %v", reg)
	}
	if _, ok := reg["schema"].(map[string]any); !ok {
		t.Fatalf("register schema missing: %v", reg)
	}

	// adapter.poll must work before start and return an (empty) host array.
	if got := mux.Dispatch(sdk.MethodAdapterPoll, ""); got != `{"host":[]}` {
		t.Fatalf("poll before start = %q", got)
	}

	// plugin.setup / shutdown.
	if got := mux.Dispatch(sdk.MethodPluginSetup, `{}`); got != `{"ok":true}` {
		t.Fatalf("setup = %q", got)
	}

	// adapter.validate rejects an empty config and accepts a valid one.
	if got := callJSON(t, mux.Dispatch(sdk.MethodAdapterValidate, `{}`)); got["error"] == nil {
		t.Fatalf("validate empty config should fail: %v", got)
	}
	if got := mux.Dispatch(sdk.MethodAdapterValidate, `{"instances":[{"name":"main"}]}`); got != `{"ok":true}` {
		t.Fatalf("validate = %q", got)
	}

	// adapter.start returns bot_connected host calls.
	start := callJSON(t, mux.Dispatch(sdk.MethodAdapterStart, `{"instances":[{"name":"main"}]}`))
	host, ok := start["host"].([]any)
	if !ok || len(host) < 1 {
		t.Fatalf("start missing host calls: %v", start)
	}
	first := host[0].(map[string]any)
	if first["method"] != sdk.MethodAdapterEmit {
		t.Fatalf("start host[0] = %v", first)
	}

	// adapter.instances returns a bare array.
	instRaw := mux.Dispatch(sdk.MethodAdapterInstances, "")
	var inst []sdk.InstanceInfo
	if err := json.Unmarshal([]byte(instRaw), &inst); err != nil || len(inst) != 1 || !inst[0].Online {
		t.Fatalf("instances = %q (err=%v)", instRaw, err)
	}

	// adapter.send returns a result and queues an async log call.
	send := callJSON(t, mux.Dispatch(sdk.MethodAdapterSend, `{"bot_id":"main","target":{"type":"private","user_id":"1"},"message":{"segments":[{"type":"text","data":{"text":"hi"}}]}}`))
	if send["error"] != nil {
		t.Fatalf("send = %v", send)
	}
	res, _ := send["result"].(map[string]any)
	if res["message_id"] == "" {
		t.Fatalf("send result = %v", send)
	}
	poll := callJSON(t, mux.Dispatch(sdk.MethodAdapterPoll, ""))
	if calls, _ := poll["host"].([]any); len(calls) != 1 {
		t.Fatalf("poll after send = %v", poll)
	}

	// adapter.api dispatches actions; unknown actions return an error.
	api := callJSON(t, mux.Dispatch(sdk.MethodAdapterAPI, `{"bot_id":"main","action":"ping"}`))
	if res, _ := api["result"].(map[string]any); res["pong"] != true {
		t.Fatalf("api ping = %v", api)
	}
	if got := callJSON(t, mux.Dispatch(sdk.MethodAdapterAPI, `{"action":"nope"}`)); got["error"] == nil {
		t.Fatalf("api unknown action should fail: %v", got)
	}

	// adapter.stop returns bot_disconnected host calls and clears state.
	stop := callJSON(t, mux.Dispatch(sdk.MethodAdapterStop, `{"reason":"test"}`))
	stopHost, _ := stop["host"].([]any)
	if len(stopHost) < 1 || !strings.Contains(mux.Dispatch(sdk.MethodAdapterStop, `{}`), "result") {
		t.Fatalf("stop = %v", stop)
	}
	if got := mux.Dispatch(sdk.MethodAdapterInstances, ""); got != "[]" {
		t.Fatalf("instances after stop = %q", got)
	}

	// Unknown methods produce an error envelope, not a panic.
	if got := callJSON(t, mux.Dispatch("adapter.nope", "")); got["error"] == nil {
		t.Fatalf("unknown method = %v", got)
	}
}

func TestTemplateShutdown(t *testing.T) {
	mux := newTestMux(t)
	_ = mux.Dispatch(sdk.MethodAdapterStart, `{"instances":[{"name":"a"}]}`)
	out := callJSON(t, mux.Dispatch(sdk.MethodPluginShutdown, ""))
	if out["error"] != nil {
		t.Fatalf("shutdown = %v", out)
	}
	if calls, _ := out["host"].([]any); len(calls) == 0 {
		t.Fatalf("shutdown should disconnect bots: %v", out)
	}
}
