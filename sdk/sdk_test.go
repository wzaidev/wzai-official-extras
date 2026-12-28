package sdk

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestResponseBuilders(t *testing.T) {
	if got := OK(); got != `{"ok":true}` {
		t.Fatalf("OK() = %q", got)
	}
	if got := ErrorJSON("boom"); got != `{"error":"boom"}` {
		t.Fatalf("ErrorJSON() = %q", got)
	}
	if got := ErrorfJSON("bad %d", 7); got != `{"error":"bad 7"}` {
		t.Fatalf("ErrorfJSON() = %q", got)
	}
	if got := JSON([]string{"a", "b"}); got != `["a","b"]` {
		t.Fatalf("JSON() = %q", got)
	}
	if got := ResultJSON(map[string]string{"message_id": "m1"}); got != `{"result":{"message_id":"m1"}}` {
		t.Fatalf("ResultJSON() = %q", got)
	}
	if got := ResultHostJSON("ok", nil); got != `{"result":"ok"}` {
		t.Fatalf("ResultHostJSON(nil) = %q", got)
	}
	calls := []HostCall{{ID: "h1", Method: MethodAdapterEmit, Payload: EmitPayload{Action: EmitActionLog, Msg: "hi"}}}
	if got := ResultHostJSON("ok", calls); !strings.Contains(got, `"host":[{"id":"h1","method":"adapter.emit"`) {
		t.Fatalf("ResultHostJSON(calls) = %q", got)
	}
	if got := HostJSON(nil); got != `{"host":[]}` {
		t.Fatalf("HostJSON(nil) = %q", got)
	}
}

func TestHostCallQueue(t *testing.T) {
	q := NewHostCallQueueWithCapacity(2)
	q.EmitLog("one")
	q.EmitBotConnected("bot-1", "Bot One", 10001)
	q.EmitEvent(EventPayload{Kind: "message", Type: "message.group", BotID: "bot-1", Text: "hello"})

	if q.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", q.Len())
	}
	if q.Dropped() != 1 {
		t.Fatalf("Dropped() = %d, want 1", q.Dropped())
	}

	calls := q.Drain()
	if len(calls) != 2 {
		t.Fatalf("Drain() len = %d, want 2", len(calls))
	}
	if calls[0].Method != MethodAdapterEmit || calls[0].ID == "" {
		t.Fatalf("first call = %+v", calls[0])
	}
	raw, err := json.Marshal(calls[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	var emit EmitPayload
	if err := json.Unmarshal(raw, &emit); err != nil {
		t.Fatal(err)
	}
	if emit.Action != EmitActionBotConnected || emit.BotID != "bot-1" || emit.Nickname != "Bot One" {
		t.Fatalf("first emit = %+v", emit)
	}
	if calls[0].ID == calls[1].ID {
		t.Fatalf("auto IDs should be unique: %q", calls[0].ID)
	}

	if got := q.Drain(); got == nil || len(got) != 0 {
		t.Fatalf("second Drain() = %#v, want non-nil empty slice", got)
	}
	q.EmitLog("again")
	q.Clear()
	if q.Len() != 0 {
		t.Fatalf("Len() after Clear = %d", q.Len())
	}
}

func TestMuxDispatch(t *testing.T) {
	mux := NewMux()
	mux.Handle("echo", func(payload json.RawMessage) string {
		return ResultJSON(string(payload))
	})
	mux.Handle("panic", func(json.RawMessage) string {
		panic("kaboom")
	})
	if got := mux.Dispatch("echo", `{"a":1}`); got != `{"result":"{\"a\":1}"}` {
		t.Fatalf("echo = %q", got)
	}
	if got := mux.Dispatch("missing", ""); !strings.Contains(got, "unknown method: missing") {
		t.Fatalf("missing = %q", got)
	}
	if got := mux.Dispatch("panic", ""); !strings.Contains(got, "plugin panic in panic: kaboom") {
		t.Fatalf("panic = %q", got)
	}
}

func TestMetadata(t *testing.T) {
	meta, err := ParseMetadata([]byte(`{
		"id": "demo",
		"description": "Demo adapter",
		"version": "1.0.0",
		"permissions": ["adapter", "log"],
		"schema": {"instance_fields": []}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Name != "demo" || meta.Kind != "adapter" {
		t.Fatalf("defaults not applied: %+v", meta)
	}
	info := meta.Info()
	if info.Name != "demo" || info.Kind != "adapter" || info.Version != "1.0.0" || len(info.Schema) == 0 {
		t.Fatalf("Info() = %+v", info)
	}
	if _, err := ParseMetadata([]byte(`{"name":"no-id","version":"1"}`)); err == nil {
		t.Fatal("expected error for missing id")
	}
	if _, err := ParseMetadata([]byte(`{"id":"no-version"}`)); err == nil {
		t.Fatal("expected error for missing version")
	}
}

func TestPermissionHelpers(t *testing.T) {
	if !IsSensitivePermission(" Network ") || IsSensitivePermission("adapter") {
		t.Fatal("IsSensitivePermission mismatch")
	}
	if !IsKnownPermission("send_message") || IsKnownPermission("unknown") {
		t.Fatal("IsKnownPermission mismatch")
	}
}
