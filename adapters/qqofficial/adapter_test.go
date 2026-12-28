package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestParseConfigValidation(t *testing.T) {
	if _, err := parseConfigPayload(""); err == nil {
		t.Fatal("empty config must fail")
	}
	if _, err := parseConfigPayload(`{"instances":[]}`); err == nil {
		t.Fatal("empty instances must fail")
	}
	cases := []string{
		`{"instances":[{"name":"a","app_id":"1"}]}`,
		`{"instances":[{"name":"a","app_secret":"s"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s"},{"name":"a","app_id":"2","app_secret":"s"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s"},{"name":"b","app_id":"1","app_secret":"s"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s","reconnect_interval_seconds":-1}]}`,
	}
	for _, c := range cases {
		if _, err := parseConfigPayload(c); err == nil {
			t.Fatalf("expected error for %s", c)
		}
	}
	insts, err := parseConfigPayload(`{"instances":[{"name":"main","appid":"app1","secret":"sec1","enable_group_c2c":false,"enable_guild_direct_message":true}]}`)
	if err != nil {
		t.Fatalf("alias config: %v", err)
	}
	if len(insts) != 1 || insts[0].AppID != "app1" || insts[0].AppSecret != "sec1" || insts[0].botID() != "app1" {
		t.Fatalf("unexpected parsed config: %+v", insts)
	}
	if insts[0].groupC2CEnabled() {
		t.Fatal("enable_group_c2c=false not honored")
	}
	// INTERACTION | PUBLIC_GUILD_MESSAGES | DIRECT_MESSAGE, no PUBLIC_MESSAGES
	want := (1 << 26) | (1 << 30) | (1 << 12)
	if got := insts[0].intents(); got != want {
		t.Fatalf("intents=%d want %d", got, want)
	}
	defaults, err := parseConfigPayload(`[{"name":"d","app_id":"a","app_secret":"s"}]`)
	if err != nil {
		t.Fatalf("bare array config: %v", err)
	}
	if !defaults[0].groupC2CEnabled() || !defaults[0].reconnectEnabled() || defaults[0].reconnectInterval() != 5 {
		t.Fatalf("defaults wrong: %+v", defaults[0])
	}
	if defaults[0].intents()&(1<<25) == 0 {
		t.Fatal("PUBLIC_MESSAGES intent missing by default")
	}
	if _, err := parseConfigPayload(`{"adapters":{"qqofficial":{"instances":[{"name":"x","app_id":"a","app_secret":"s"}]}}}`); err != nil {
		t.Fatalf("envelope config: %v", err)
	}
}

func TestConvertQQGroupEvent(t *testing.T) {
	raw := json.RawMessage(`{
		"id":"msg-1",
		"content":" <@!bot-openid> hi <faceType=4,faceId=\"\",ext=\"eyJ0ZXh0Ijoi5b+r5LmQIOS4jeimgemUjSJ9\"/> <@!other>",
		"timestamp":"1700000000000",
		"group_openid":"group-1",
		"group_name":"Test Group",
		"author":{"member_openid":"user-1","member_nickname":"Alice"},
		"mentions":[
			{"id":"bot-openid","is_you":true,"username":"Bot"},
			{"id":"other","is_you":false,"username":"Bob"}
		],
		"attachments":[{"content_type":"image/png","filename":"a.png","url":"multimedia.nt.qq.com/a.png"}],
		"message_reference":{"message_id":"quoted-1"}
	}`)
	ev, scene, ok := convertQQEvent("GROUP_AT_MESSAGE_CREATE", raw, "bot-openid", "app-1", 123)
	if !ok || ev == nil {
		t.Fatal("event should convert")
	}
	if scene != "group" || ev.MessageType != "group" || ev.GroupID != "group-1" || ev.GroupName != "Test Group" {
		t.Fatalf("bad routing fields: %+v scene=%s", ev, scene)
	}
	if ev.UserID != "user-1" || ev.Sender.Nickname != "Alice" || ev.MessageID != "msg-1" || ev.Time != 1700000000 {
		t.Fatalf("bad sender/time: %+v", ev)
	}
	if ev.BotID != "app-1" || ev.Adapter != "qqofficial" || ev.Type != "message.group" {
		t.Fatalf("bad identity: %+v", ev)
	}
	if !ev.IsToMe || ev.QuoteID != "quoted-1" {
		t.Fatalf("expected IsToMe and quote: %+v", ev)
	}
	if strings.Contains(ev.Text, "bot-openid") || !strings.Contains(ev.Text, "hi") || !strings.Contains(ev.Text, "表情") || !strings.Contains(ev.Text, "Bob") {
		t.Fatalf("unexpected text %q", ev.Text)
	}
	// reply, at, text, image
	var types []string
	for _, s := range ev.Message.Segments {
		types = append(types, s.Type)
	}
	joined := strings.Join(types, ",")
	for _, want := range []string{"reply", "at", "text", "image"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("segments %v missing %s", types, want)
		}
	}
	if len(ev.At) == 0 || ev.At[0] != "other" {
		t.Fatalf("at list wrong: %v", ev.At)
	}
	for _, s := range ev.Message.Segments {
		if s.Type == "image" && !strings.HasPrefix(s.Data["url"], "https://") {
			t.Fatalf("attachment url not normalized: %+v", s)
		}
		if s.Type == "at" && s.Data["qq"] == "bot-openid" {
			t.Fatal("bot self mention must be stripped from at segments")
		}
	}
}

func TestConvertQQFiltersSelfAndHandlesC2C(t *testing.T) {
	selfRaw := json.RawMessage(`{"id":"m","content":"hi","author":{"member_openid":"bot-openid"}}`)
	if _, _, ok := convertQQEvent("GROUP_AT_MESSAGE_CREATE", selfRaw, "bot-openid", "app", 1); ok {
		t.Fatal("self event must be filtered")
	}
	botRaw := json.RawMessage(`{"id":"m","content":"hi","author":{"id":"x","bot":true}}`)
	if _, _, ok := convertQQEvent("C2C_MESSAGE_CREATE", botRaw, "bot", "app", 1); ok {
		t.Fatal("bot-authored event must be filtered")
	}
	raw := json.RawMessage(`{"id":"m2","content":"hello","author":{"user_openid":"user-2","username":"Bob"}}`)
	ev, scene, ok := convertQQEvent("C2C_MESSAGE_CREATE", raw, "bot", "app", 42)
	if !ok || scene != "friend" || ev.MessageType != "private" || ev.UserID != "user-2" || ev.GroupID != "" {
		t.Fatalf("bad c2c event: %+v scene=%s", ev, scene)
	}
	if ev.Time != 42 || !ev.IsToMe {
		t.Fatalf("bad c2c defaults: %+v", ev)
	}
	guildRaw := json.RawMessage(`{"id":"m3","content":"chan","channel_id":"123456","channel_name":"general","author":{"id":"u3","username":"Carol"}}`)
	ev, scene, ok = convertQQEvent("AT_MESSAGE_CREATE", guildRaw, "bot", "app", 0)
	if !ok || scene != "channel" || ev.MessageType != "group" || ev.GroupID != "123456" || ev.GroupName != "general" {
		t.Fatalf("bad channel event: %+v scene=%s", ev, scene)
	}
}

func TestOutgoingTextConversion(t *testing.T) {
	msg, err := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"reply","data":{"id":"m0"}},{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"qq":"u1"}},{"type":"image","data":{"url":"https://example.com/a.png"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	text, reply, images := buildQQText(msg.Segments)
	if text != "hi <@!u1>" || reply != "m0" || len(images) != 1 || images[0] != "https://example.com/a.png" {
		t.Fatalf("got text=%q reply=%q images=%v", text, reply, images)
	}
	if _, err := parseOutgoingMessage(json.RawMessage(`null`)); err == nil {
		t.Fatal("null message must fail")
	}
	if m, err := parseOutgoingMessage(json.RawMessage(`"plain"`)); err != nil || len(m.Segments) != 1 || m.Segments[0].Data["text"] != "plain" {
		t.Fatalf("string message parse failed: %+v %v", m, err)
	}
}

func TestQQClientSendAndTokenRefresh(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var authHeaders []string
	tokenCount := 0
	unauthorizedOnce := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" body="+string(body))
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		switch {
		case r.URL.Path == "/token":
			tokenCount++
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": "7200"})
		case r.URL.Path == "/v2/groups/group-1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent-1"})
		case r.URL.Path == "/v2/users/user-1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent-2"})
		case r.URL.Path == "/v2/groups/group-1/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"file_info": "file-info-1"})
		case r.URL.Path == "/channels/999/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent-3"})
		case r.URL.Path == "/channels/401/messages":
			mu.Lock()
			first := !unauthorizedOnce
			unauthorizedOnce = true
			mu.Unlock()
			if first {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent-4"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldToken, oldBase := qqTokenURL, qqAPIBaseURL
	qqTokenURL, qqAPIBaseURL = srv.URL+"/token", srv.URL
	defer func() { qqTokenURL, qqAPIBaseURL = oldToken, oldBase }()

	cfg := InstanceConfig{Name: "main", AppID: "app", AppSecret: "secret"}
	c := newQQClient(cfg)
	c.setScene("group-1", "group")
	ctx := context.Background()

	sent, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "group-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "text", Data: map[string]string{"text": "hello "}},
		{Type: "at", Data: map[string]string{"qq": "u9"}},
		{Type: "reply", Data: map[string]string{"id": "m-prev"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "sent-1" {
		t.Fatalf("message id=%q", sent.MessageID)
	}
	// Private send.
	sent, err = c.sendMessage(ctx, SendTarget{Type: "private", UserID: "user-1"}, &OutgoingMessage{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "dm"}}}})
	if err != nil || sent.MessageID != "sent-2" {
		t.Fatalf("private send: %+v %v", sent, err)
	}
	// Image URL -> upload then msg_type 7.
	sent, err = c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "group-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "text", Data: map[string]string{"text": "pic"}},
		{Type: "image", Data: map[string]string{"url": "https://example.com/x.png"}},
	}})
	if err != nil || sent.MessageID != "sent-1" {
		t.Fatalf("image send: %+v %v", sent, err)
	}
	// Numeric group id heuristic -> guild channel endpoint.
	sent, err = c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "999"}, &OutgoingMessage{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "chan"}}}})
	if err != nil || sent.MessageID != "sent-3" {
		t.Fatalf("channel send: %+v %v", sent, err)
	}
	// 401 triggers a token refresh and one retry.
	c.setScene("401", "channel")
	sent, err = c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "401"}, &OutgoingMessage{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "retry"}}}})
	if err != nil || sent.MessageID != "sent-4" {
		t.Fatalf("401 retry send: %+v %v", sent, err)
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, `"msg_seq"`) || !strings.Contains(joined, `"msg_type":0`) || !strings.Contains(joined, `"msg_id":"m-prev"`) {
		t.Fatalf("group body missing fields:\n%s", joined)
	}
	if !strings.Contains(joined, `"msg_type":7`) || !strings.Contains(joined, `"file_info":"file-info-1"`) {
		t.Fatalf("image flow missing fields:\n%s", joined)
	}
	if !strings.Contains(joined, `"openid"`) && !strings.Contains(joined, "/v2/users/user-1/messages") {
		t.Fatalf("private endpoint missing:\n%s", joined)
	}
	for i, h := range authHeaders {
		if strings.HasPrefix(calls[i], "POST "+"/token") || strings.Contains(calls[i], "/token?") {
			continue
		}
		if !strings.HasPrefix(h, "QQBot ") {
			t.Fatalf("request %d missing QQBot auth: %q", i, h)
		}
	}
	if tokenCount < 2 {
		t.Fatalf("expected token refresh after 401, token calls=%d", tokenCount)
	}
	// Token must never be logged; ensure no secret in error text paths.
}

func TestQueuePollAndHandleCall(t *testing.T) {
	defaultAdapter = newPluginAdapter()
	q := newEmitQueue()
	if got := q.drain(); len(got) != 0 {
		t.Fatalf("empty drain=%v", got)
	}
	q.push("adapter.emit", map[string]any{"action": "log", "msg": "a"})
	q.push("adapter.emit", map[string]any{"action": "log", "msg": "b"})
	got := q.drain()
	if len(got) != 2 || got[0].Method != "adapter.emit" || got[0].ID == "" {
		t.Fatalf("drain=%+v", got)
	}
	if len(q.drain()) != 0 {
		t.Fatal("queue must be empty after drain")
	}
	if res := handleCall("adapter.poll", ""); res != `{"host":[]}` {
		t.Fatalf("empty poll response=%s", res)
	}
	reg := handleCall("plugin.register", "")
	var info map[string]any
	if err := json.Unmarshal([]byte(reg), &info); err != nil {
		t.Fatal(err)
	}
	if info["name"] != "qqofficial" || info["kind"] != "adapter" || info["version"] != "1.0.0" {
		t.Fatalf("register=%s", reg)
	}
	if _, ok := info["schema"].(map[string]any); !ok {
		t.Fatalf("schema missing: %s", reg)
	}
	if res := handleCall("adapter.validate", `{}`); !strings.Contains(res, "error") {
		t.Fatalf("validate should error: %s", res)
	}
	if res := handleCall("adapter.validate", `{"instances":[{"name":"a","app_id":"id","app_secret":"s"}]}`); res != `{"ok":true}` {
		t.Fatalf("validate ok response=%s", res)
	}
	if res := handleCall("unknown.method", ""); !strings.Contains(res, "unknown method") {
		t.Fatalf("unknown method response=%s", res)
	}
	// instances returns bare array.
	if res := handleCall("adapter.instances", ""); !strings.HasPrefix(res, "[") {
		t.Fatalf("instances should be array: %s", res)
	}
}

func TestGatewayStartEventAndStop(t *testing.T) {
	defaultAdapter = newPluginAdapter()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var wsErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "gw-token", "expires_in": 7200})
		case "/gateway":
			wsURL := "ws" + strings.TrimPrefix(srvURL(r), "http") + "/ws"
			_ = json.NewEncoder(w).Encode(map[string]any{"url": wsURL})
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 60000}})
			var identify map[string]any
			if err := conn.ReadJSON(&identify); err != nil {
				return
			}
			if identify["op"].(float64) != 2 {
				wsErr = io.EOF
				return
			}
			_ = conn.WriteJSON(map[string]any{"op": 0, "s": 1, "t": "READY", "d": map[string]any{
				"user": map[string]any{"id": "bot-id-1", "username": "BotNick", "bot": true},
			}})
			_ = conn.WriteJSON(map[string]any{"op": 0, "s": 2, "t": "GROUP_AT_MESSAGE_CREATE", "d": map[string]any{
				"id":           "m-1",
				"content":      " ping",
				"group_openid": "g-1",
				"author":       map[string]any{"member_openid": "u-1", "member_nickname": "Alice"},
				"timestamp":    "1700000000",
			}})
			// Hold connection open until the test stops the adapter.
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldToken, oldBase := qqTokenURL, qqAPIBaseURL
	qqTokenURL, qqAPIBaseURL = srv.URL+"/token", srv.URL
	defer func() { qqTokenURL, qqAPIBaseURL = oldToken, oldBase }()

	if err := defaultAdapter.Start([]byte(`{"instances":[{"name":"main","app_id":"app-1","app_secret":"sec","reconnect":false}]}`)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var gotConnected, gotEvent bool
	for time.Now().Before(deadline) && (!gotConnected || !gotEvent) {
		for _, call := range defaultAdapter.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			switch p["action"] {
			case "bot_connected":
				if p["bot_id"] == "app-1" && p["nickname"] == "BotNick" {
					gotConnected = true
				}
			case "event":
				ev, _ := json.Marshal(p["event"])
				if strings.Contains(string(ev), "m-1") && strings.Contains(string(ev), `"group_id":"g-1"`) {
					gotEvent = true
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !gotConnected || !gotEvent {
		t.Fatalf("gateway flow incomplete: connected=%v event=%v wsErr=%v", gotConnected, gotEvent, wsErr)
	}
	insts := defaultAdapter.Instances()
	if len(insts) != 1 || !insts[0].Online || insts[0].BotID != "app-1" {
		t.Fatalf("instances=%+v", insts)
	}
	calls := defaultAdapter.Stop("test-stop")
	time.Sleep(20 * time.Millisecond)
	calls = append(calls, defaultAdapter.Poll()...)
	foundDisconnect := false
	for _, c := range calls {
		var p map[string]any
		_ = json.Unmarshal(c.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "app-1" {
			foundDisconnect = true
		}
	}
	if !foundDisconnect {
		t.Fatalf("stop did not emit bot_disconnected: %+v", calls)
	}
}

func srvURL(r *http.Request) string {
	return "http://" + r.Host
}
