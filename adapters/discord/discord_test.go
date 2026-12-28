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

type discordFake struct {
	mu       sync.Mutex
	requests []discordReq
}

type discordReq struct {
	Path        string
	Body        string
	ContentType string
	Auth        string
}

func newDiscordFakeServer(t *testing.T) (*httptest.Server, *discordFake) {
	t.Helper()
	fake := &discordFake{}
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gateway" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.WriteJSON(map[string]any{"op": 10, "d": map[string]any{"heartbeat_interval": 60000}})
			_, identify, err := conn.ReadMessage()
			if err != nil || !strings.Contains(string(identify), `"op":2`) {
				return
			}
			_ = conn.WriteJSON(map[string]any{
				"op": 0, "s": 1, "t": "READY",
				"d": map[string]any{
					"user":       map[string]any{"id": "999", "username": "mybot", "global_name": "My Bot"},
					"session_id": "sess-1",
				},
			})
			_ = conn.WriteJSON(map[string]any{
				"op": 0, "s": 2, "t": "MESSAGE_CREATE",
				"d": map[string]any{
					"id": "m-1", "channel_id": "123", "guild_id": "g1",
					"content":   "<@999> hello <@7>",
					"timestamp": "2024-01-01T00:00:00Z",
					"author":    map[string]any{"id": "7", "username": "alice", "global_name": "Alice"},
					"member":    map[string]any{"nick": "AliceNick", "roles": []string{}},
					"mentions":  []map[string]any{{"id": "7", "username": "alice", "global_name": "Alice"}},
				},
			})
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.requests = append(fake.requests, discordReq{Path: r.URL.Path, Body: string(body), ContentType: r.Header.Get("Content-Type"), Auth: r.Header.Get("Authorization")})
		fake.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/guilds/g1":
			_, _ = w.Write([]byte(`{"id":"g1","owner_id":"owner1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/guilds/g1/roles":
			_, _ = w.Write([]byte(`[{"id":"role-admin","permissions":"8"},{"id":"role-user","permissions":"0"}]`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/channels/") && strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = w.Write([]byte(`{"id":"555","channel_id":"123"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/users/@me/channels":
			_, _ = w.Write([]byte(`{"id":"dm-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fake
}

func TestDiscordRegisterAndValidate(t *testing.T) {
	resp := handleCall("plugin.register", "")
	var reg map[string]any
	if err := json.Unmarshal([]byte(resp), &reg); err != nil {
		t.Fatal(err)
	}
	if reg["name"] != "discord" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
		t.Fatalf("bad register: %v", reg)
	}
	perms, _ := reg["permissions"].([]any)
	hasNetwork := false
	for _, p := range perms {
		if p == "network" {
			hasNetwork = true
		}
	}
	if !hasNetwork {
		t.Fatalf("network permission missing: %v", perms)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"discord_token":"abc"}]}`); !strings.Contains(out, `"ok":true`) {
		t.Fatalf("valid config rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"discord_token":""}]}`); !strings.Contains(out, "discord_token is required") {
		t.Fatalf("missing token not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"discord_token":"abc","discord_proxy":"not a url"}]}`); !strings.Contains(out, "discord_proxy") {
		t.Fatalf("bad proxy not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"discord_token":"abc","discord_api_base":"ftp://x"}]}`); !strings.Contains(out, "valid http") {
		t.Fatalf("bad api base not rejected: %s", out)
	}
	cfgs, err := parseConfigPayload(`{"adapters":{"discord":{"instances":[{"bot_token":"t","proxy":"http://127.0.0.1:8080"}]}}}`)
	if err != nil || len(cfgs) != 1 || cfgs[0].DiscordToken != "t" || cfgs[0].DiscordProxy != "http://127.0.0.1:8080" {
		t.Fatalf("alias/wrapped parse failed: %+v %v", cfgs, err)
	}
}

func TestDiscordConvertMessage(t *testing.T) {
	srv, _ := newDiscordFakeServer(t)
	cfg := InstanceConfig{Name: "dc", DiscordToken: "abc", APIBase: srv.URL}
	d := newPlatformConn(cfg, newPluginAdapter()).(*discordConn)
	d.botID = "999"

	raw := json.RawMessage(`{
		"id":"m-9","channel_id":"123","guild_id":"g1",
		"content":"<@999> hi <@7> <@&role-admin>",
		"timestamp":"2024-01-01T00:00:00Z",
		"author":{"id":"7","username":"alice","global_name":"Alice","bot":false},
		"member":{"nick":"AliceNick","roles":["role-admin"]},
		"reference":{"message_id":"41","channel_id":"123"},
		"mentions":[{"id":"7","username":"alice","global_name":"Alice"}],
		"attachments":[{"id":"att1","filename":"a.png","content_type":"image/png","url":"https://cdn.example/a.png","size":1234}]
	}`)
	ev := d.convertMessage(context.Background(), raw)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "discord" || ev.BotID != "999" || ev.MessageType != "group" || ev.GroupID != "123" || ev.Type != "message.group" {
		t.Fatalf("bad base fields: %+v", ev)
	}
	if ev.UserID != "7" || ev.MessageID != "m-9" || ev.Time != 1704067200 {
		t.Fatalf("bad ids/time: %+v", ev)
	}
	if ev.Sender.Nickname != "AliceNick" || ev.Sender.Card != "AliceNick" || ev.Sender.Role != "admin" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	if !ev.IsToMe || len(ev.At) != 1 || ev.At[0] != "7" {
		t.Fatalf("bad mentions: at=%v toMe=%v", ev.At, ev.IsToMe)
	}
	if ev.Text != "hi" || ev.QuoteID != "41" {
		t.Fatalf("bad text/quote: text=%q quote=%q", ev.Text, ev.QuoteID)
	}
	var types []string
	for _, s := range ev.Message.Segments {
		types = append(types, s.Type)
	}
	if strings.Join(types, ",") != "reply,text,at,text,at,image" {
		t.Fatalf("unexpected segments: %v", types)
	}
	img := ev.Message.Segments[len(ev.Message.Segments)-1]
	if img.Attach == nil || img.Attach.URL != "https://cdn.example/a.png" || img.Attach.Mime != "image/png" {
		t.Fatalf("bad image segment: %+v", img)
	}

	// self message and bot message filtering
	self := json.RawMessage(`{"id":"m-10","channel_id":"123","content":"x","author":{"id":"999","username":"mybot"}}`)
	if ev := d.convertMessage(context.Background(), self); ev != nil {
		t.Fatalf("self message not filtered: %+v", ev)
	}
	otherBot := json.RawMessage(`{"id":"m-11","channel_id":"123","content":"x","author":{"id":"8","username":"other","bot":true}}`)
	if ev := d.convertMessage(context.Background(), otherBot); ev != nil {
		t.Fatalf("bot message not filtered: %+v", ev)
	}
	d.cfg.AllowBotMsgs = true
	if ev := d.convertMessage(context.Background(), otherBot); ev == nil {
		t.Fatal("allowed bot message should be converted")
	}

	// DM -> private
	dm := json.RawMessage(`{"id":"m-12","channel_id":"dm","content":"hello","author":{"id":"7","username":"alice"},"mentions":[]}`)
	pev := d.convertMessage(context.Background(), dm)
	if pev == nil || pev.MessageType != "private" || pev.GroupID != "" || pev.Type != "message.private" {
		t.Fatalf("bad DM event: %+v", pev)
	}
}

func TestDiscordSend(t *testing.T) {
	srv, fake := newDiscordFakeServer(t)
	cfg := InstanceConfig{Name: "dc", DiscordToken: "abc", APIBase: srv.URL}
	d := newPlatformConn(cfg, newPluginAdapter()).(*discordConn)
	d.botID = "999"

	msg, err := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"reply","data":{"id":"41"}},
		{"type":"text","data":{"text":"hello "}},
		{"type":"at","data":{"qq":"7"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	sent, err := d.send(context.Background(), MessageTarget{Type: "group", GroupID: "123"}, msg)
	if err != nil || sent.MessageID != "555" {
		t.Fatalf("group send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	req := fake.requests[len(fake.requests)-1]
	fake.mu.Unlock()
	if req.Path != "/channels/123/messages" || req.Auth != "Bot abc" {
		t.Fatalf("bad request meta: %+v", req)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(req.Body), &body)
	if body["content"] != "hello <@7>" {
		t.Fatalf("bad content: %v", body)
	}
	ref, _ := body["message_reference"].(map[string]any)
	if ref == nil || ref["message_id"] != "41" {
		t.Fatalf("missing message_reference: %v", body)
	}

	// private target opens a DM channel first
	dmMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"hi"}}]}`))
	if _, err := d.send(context.Background(), MessageTarget{Type: "private", UserID: "7"}, dmMsg); err != nil {
		t.Fatalf("dm send failed: %v", err)
	}
	fake.mu.Lock()
	var dmOpen, dmPost *discordReq
	for i := range fake.requests {
		r := &fake.requests[i]
		if r.Path == "/users/@me/channels" {
			dmOpen = r
		}
		if r.Path == "/channels/dm-1/messages" {
			dmPost = r
		}
	}
	fake.mu.Unlock()
	if dmOpen == nil || !strings.Contains(dmOpen.Body, `"recipient_id":"7"`) {
		t.Fatalf("DM channel request missing: %+v", dmOpen)
	}
	if dmPost == nil || !strings.Contains(dmPost.Body, `"content":"hi"`) {
		t.Fatalf("DM message request missing: %+v", dmPost)
	}

	// multipart image bytes
	imgMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"pic"}},{"type":"image","data":{},"attachment":{"data":"UE5HREFUQQ==","name":"a.png","mime":"image/png"}}]}`))
	if sent, err := d.send(context.Background(), MessageTarget{Type: "group", GroupID: "123"}, imgMsg); err != nil || sent.MessageID != "555" {
		t.Fatalf("multipart send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	mp := fake.requests[len(fake.requests)-1]
	fake.mu.Unlock()
	if !strings.HasPrefix(mp.ContentType, "multipart/form-data") || !strings.Contains(mp.Body, "payload_json") || !strings.Contains(mp.Body, "PNGDATA") {
		t.Fatalf("bad multipart request: %+v", mp)
	}

	// empty message rejected
	empty, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[]}`))
	if _, err := d.send(context.Background(), MessageTarget{Type: "group", GroupID: "123"}, empty); err == nil {
		t.Fatal("empty message should fail")
	}
}

func TestDiscordQueuePollAPIAndLifecycle(t *testing.T) {
	a := newPluginAdapter()
	if out := handleCall("adapter.poll", ""); !strings.Contains(out, `"host":[]`) {
		t.Fatalf("empty poll: %s", out)
	}
	a.emitLog("hello")
	calls := a.Poll()
	if len(calls) != 1 || calls[0].Method != "adapter.emit" {
		t.Fatalf("bad queue: %+v", calls)
	}

	srv, _ := newDiscordFakeServer(t)
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
	a = newPluginAdapter()
	payload, _ := json.Marshal(map[string]any{
		"instances": []map[string]any{{
			"name":                "dc-main",
			"discord_token":       "abc",
			"discord_api_base":    srv.URL,
			"discord_gateway_url": wsURL,
			"reconnect":           false,
		}},
	})
	if err := a.Start(payload); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	gotConnected := false
	gotEvent := false
	for time.Now().Before(deadline) && (!gotConnected || !gotEvent) {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "bot_connected" && p["bot_id"] == "999" {
				gotConnected = true
			}
			if p["action"] == "event" {
				ev, _ := p["event"].(map[string]any)
				if ev["message_id"] == "m-1" && ev["text"] == "hello" && ev["adapter"] == "discord" {
					gotEvent = true
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gotConnected || !gotEvent {
		t.Fatalf("missing lifecycle events: connected=%v event=%v", gotConnected, gotEvent)
	}
	inst := a.Instances()
	if len(inst) != 1 || inst[0].Name != "dc-main" || !inst[0].Online || inst[0].BotID != "999" {
		t.Fatalf("bad instances: %+v", inst)
	}
	res, err := a.API([]byte(`{"bot_id":"999","action":"get_login_info"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["online"] != true || m["nickname"] != "My Bot" || m["user_id"] != "999" {
		t.Fatalf("bad api response: %v", m)
	}
	if _, err := a.API([]byte(`{"action":"slash_commands"}`)); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unknown action should be not supported: %v", err)
	}
	calls = a.Stop("test")
	foundDisc := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "999" {
			foundDisc = true
		}
	}
	if !foundDisc {
		t.Fatalf("bot_disconnected missing on stop: %+v", calls)
	}
}
