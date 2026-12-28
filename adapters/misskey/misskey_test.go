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

type mkReq struct {
	Method string
	Path   string
	Body   string
}

type mkFake struct {
	mu       sync.Mutex
	requests []mkReq
	wsToken  string
	wsChans  []string
}

func newMisskeyFakeServer(t *testing.T) (*httptest.Server, *mkFake) {
	t.Helper()
	fake := &mkFake{}
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/streaming" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			fake.mu.Lock()
			fake.wsToken = r.URL.Query().Get("i")
			fake.mu.Unlock()
			_ = conn.WriteJSON(map[string]any{"type": "hello", "body": map[string]any{}})
			for i := 0; i < 3; i++ {
				_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
				var sub struct {
					Type string `json:"type"`
					Body struct {
						Channel string `json:"channel"`
						ID      string `json:"id"`
					} `json:"body"`
				}
				if err := conn.ReadJSON(&sub); err != nil {
					return
				}
				if sub.Type != "connect" {
					continue
				}
				fake.mu.Lock()
				fake.wsChans = append(fake.wsChans, sub.Body.Channel)
				fake.mu.Unlock()
				if sub.Body.Channel == "main" {
					notif := map[string]any{
						"type": "mention", "userId": "u1",
						"note": map[string]any{
							"id": "n100", "createdAt": "2024-01-01T00:00:00Z", "text": "hi @mybot",
							"user":  map[string]any{"id": "u1", "username": "alice", "name": "Alice"},
							"reply": map[string]any{"id": "n99", "user": map[string]any{"id": "bot1", "username": "mybot"}},
							"files": []any{map[string]any{"id": "f1", "name": "a.png", "type": "image/png", "url": "https://files.example/a.png"}},
						},
					}
					_ = conn.WriteJSON(map[string]any{
						"type": "channel",
						"body": map[string]any{"id": sub.Body.ID, "type": "notification", "body": notif},
					})
				}
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.requests = append(fake.requests, mkReq{Method: r.Method, Path: r.URL.Path, Body: string(body)})
		fake.mu.Unlock()
		if r.URL.Path == "/img.png" {
			_, _ = w.Write([]byte("PNGDATA"))
			return
		}
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		switch r.URL.Path {
		case "/api/i":
			_, _ = w.Write([]byte(`{"id":"bot1","username":"mybot","name":"My Bot"}`))
		case "/api/notes/create":
			_, _ = w.Write([]byte(`{"createdNote":{"id":"new-note","text":"ok"}}`))
		case "/api/chat/messages/create-to-user":
			_, _ = w.Write([]byte(`{"id":"new-chat","text":"ok"}`))
		case "/api/chat/messages/create-to-room":
			_, _ = w.Write([]byte(`{"id":"new-room","text":"ok"}`))
		case "/api/drive/files/create":
			_, _ = w.Write([]byte(`{"id":"file1","name":"a.png"}`))
		case "/api/users/show":
			uid := toStr(req["userId"])
			name := map[string]string{"u2": "bob", "u3": "carol"}[uid]
			if name == "" {
				name = uid
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": uid, "username": name})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fake
}

func TestMisskeyRegisterAndValidate(t *testing.T) {
	resp := handleCall("plugin.register", "")
	var reg map[string]any
	if err := json.Unmarshal([]byte(resp), &reg); err != nil {
		t.Fatal(err)
	}
	if reg["name"] != "misskey" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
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
	if out := handleCall("adapter.validate", `{"instances":[{"misskey_instance_url":"https://mk.example.com","misskey_token":"tok"}]}`); !strings.Contains(out, `"ok":true`) {
		t.Fatalf("valid config rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"misskey_token":"tok"}]}`); !strings.Contains(out, "misskey_instance_url is required") {
		t.Fatalf("missing url not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"misskey_instance_url":"https://mk.example.com"}]}`); !strings.Contains(out, "misskey_token is required") {
		t.Fatalf("missing token not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"misskey_instance_url":"nope","misskey_token":"tok"}]}`); !strings.Contains(out, "valid http") {
		t.Fatalf("bad url not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"misskey_instance_url":"https://mk.example.com","misskey_token":"tok","misskey_default_visibility":"secret"}]}`); !strings.Contains(out, "must be public") {
		t.Fatalf("bad visibility not rejected: %s", out)
	}
	cfgs, err := parseConfigPayload(`{"instances":[{"url":"https://mk.example.com/","token":"tok","websocket":false,"max_message_length":500}]}`)
	if err != nil || cfgs[0].MisskeyURL != "https://mk.example.com" || cfgs[0].MisskeyToken != "tok" || boolOrDefault(cfgs[0].Websocket, true) || cfgs[0].MaxMessageLength != 500 {
		t.Fatalf("alias parse failed: %+v %v", cfgs, err)
	}
	cfgs, err = parseConfigPayload(`{"instances":[{"misskey_instance_url":"https://mk.example.com","misskey_token":"tok"}]}`)
	if err != nil || cfgs[0].DefaultVisibility != "public" || !boolOrDefault(cfgs[0].Websocket, false) || !boolOrDefault(cfgs[0].EnableChat, false) {
		t.Fatalf("defaults wrong: %+v %v", cfgs[0], err)
	}
}

func TestMisskeyNoteAndChatConversion(t *testing.T) {
	srv, _ := newMisskeyFakeServer(t)
	cfg := InstanceConfig{Name: "mk", MisskeyURL: srv.URL, MisskeyToken: "tok", DefaultVisibility: "public", MaxMessageLength: 3000}
	m := newPlatformConn(cfg, newPluginAdapter()).(*misskeyConn)
	m.botID = "bot1"
	m.botUsername = "mybot"

	note := map[string]any{
		"id": "n1", "createdAt": "2024-01-01T00:00:00Z",
		"text":  "hi @mybot and @other",
		"user":  map[string]any{"id": "u1", "username": "alice", "name": "Alice"},
		"reply": map[string]any{"id": "n0", "user": map[string]any{"id": "u2", "username": "bob"}},
		"files": []any{
			map[string]any{"id": "f1", "name": "a.png", "type": "image/png", "url": "https://files.example/a.png"},
			map[string]any{"id": "f2", "name": "doc.txt", "type": "text/plain", "url": "https://files.example/doc.txt"},
		},
	}
	if !m.isBotMentioned(map[string]any{"text": "hi @mybot"}) {
		t.Fatal("bot mention not detected")
	}
	if m.isBotMentioned(map[string]any{"text": "hi @someone"}) {
		t.Fatal("unexpected bot mention detection")
	}
	ev := m.convertNote(context.Background(), note)
	if ev == nil {
		t.Fatal("nil note event")
	}
	if ev.Adapter != "misskey" || ev.BotID != "bot1" || ev.MessageType != "group" || ev.Type != "message.group" {
		t.Fatalf("bad base: %+v", ev)
	}
	if ev.GroupID != "n1" || ev.MessageID != "n1" || ev.UserID != "u1" || ev.Time != 1704067200 {
		t.Fatalf("bad ids/time: %+v", ev)
	}
	if ev.Sender.Nickname != "Alice" || ev.Sender.Card != "Alice" || ev.Sender.Role != "member" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	if !ev.IsToMe || len(ev.At) != 1 || ev.At[0] != "bot1" || ev.QuoteID != "n0" {
		t.Fatalf("bad mentions/quote: at=%v toMe=%v quote=%q", ev.At, ev.IsToMe, ev.QuoteID)
	}
	if ev.Text != "hi  and @other" {
		t.Fatalf("unexpected text %q", ev.Text)
	}
	var types []string
	for _, seg := range ev.Message.Segments {
		types = append(types, seg.Type)
	}
	if strings.Join(types, ",") != "reply,text,at,text,image" {
		t.Fatalf("unexpected segments: %v", types)
	}
	img := ev.Message.Segments[len(ev.Message.Segments)-1]
	if img.Attach == nil || img.Attach.URL != "https://files.example/a.png" {
		t.Fatalf("bad image segment: %+v", img)
	}

	// handleNotification only emits for mention/reply/quote with bot mention
	m.a = newPluginAdapter()
	m.handleNotification(context.Background(), map[string]any{"type": "mention", "note": map[string]any{"id": "nx", "user": map[string]any{"id": "u1"}, "text": "no mention"}})
	m.handleNotification(context.Background(), map[string]any{"type": "follow", "note": note})
	m.handleNotification(context.Background(), map[string]any{"type": "mention", "note": map[string]any{"id": "nself", "user": map[string]any{"id": "bot1"}, "text": "@mybot"}})
	if len(m.a.Poll()) != 0 {
		t.Fatal("filtered notifications should not emit")
	}
	m.handleNotification(context.Background(), map[string]any{"type": "mention", "note": note})
	if len(m.a.Poll()) != 1 {
		t.Fatal("mention notification should emit one event")
	}

	// chat private
	chat := map[string]any{
		"id": "c1", "createdAt": "2024-01-01T00:00:01Z",
		"fromUserId": "u2", "fromUser": map[string]any{"id": "u2", "username": "bob", "name": "Bob"},
		"text": "hello chat",
	}
	cev := m.convertChatMessage(context.Background(), chat)
	if cev == nil || cev.MessageType != "private" || cev.GroupID != "" || cev.Type != "message.private" || cev.Text != "hello chat" || cev.Sender.Nickname != "Bob" {
		t.Fatalf("bad chat event: %+v", cev)
	}
	// chat room
	room := map[string]any{
		"id": "c2", "createdAt": "2024-01-01T00:00:02Z",
		"fromUserId": "u2", "fromUser": map[string]any{"id": "u2", "username": "bob", "name": "Bob"},
		"toRoomId": "r1", "toRoom": map[string]any{"id": "r1", "name": "Lounge", "ownerId": "u2"},
		"text": "hi room",
	}
	rev := m.convertChatMessage(context.Background(), room)
	if rev == nil || rev.MessageType != "group" || rev.GroupID != "r1" || rev.GroupName != "Lounge" || rev.Sender.Role != "owner" {
		t.Fatalf("bad room event: %+v", rev)
	}
	// self chat filtered
	self := map[string]any{"fromUserId": "bot1", "fromUser": map[string]any{"id": "bot1"}, "text": "self"}
	if got := m.convertChatMessage(context.Background(), self); got != nil {
		t.Fatalf("self chat not filtered: %+v", got)
	}
}

func TestMisskeySend(t *testing.T) {
	srv, fake := newMisskeyFakeServer(t)
	cfg := InstanceConfig{Name: "mk", MisskeyURL: srv.URL, MisskeyToken: "tok", DefaultVisibility: "public", MaxMessageLength: 3000}
	m := newPlatformConn(cfg, newPluginAdapter()).(*misskeyConn)
	m.botID = "bot1"
	m.botUsername = "mybot"

	// private chat message
	chatMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"qq":"u2","name":"bob"}}]}`))
	sent, err := m.send(context.Background(), MessageTarget{Type: "private", UserID: "u1"}, chatMsg)
	if err != nil || sent.MessageID != "new-chat" {
		t.Fatalf("chat send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var chatReq *mkReq
	for i := range fake.requests {
		if fake.requests[i].Path == "/api/chat/messages/create-to-user" {
			chatReq = &fake.requests[i]
		}
	}
	fake.mu.Unlock()
	if chatReq == nil {
		t.Fatal("chat request missing")
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(chatReq.Body), &body)
	if body["i"] != "tok" || body["toUserId"] != "u1" || body["text"] != "hi @bob" {
		t.Fatalf("bad chat body: %v", body)
	}

	// note reply with image URL -> upload + notes/create
	noteMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"text","data":{"text":"reply"}},
		{"type":"image","data":{"url":"` + srv.URL + `/img.png","name":"a.png"}}
	]}`))
	sent, err = m.send(context.Background(), MessageTarget{Type: "group", GroupID: "n100"}, noteMsg)
	if err != nil || sent.MessageID != "new-note" {
		t.Fatalf("note send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var upload bool
	var noteReq *mkReq
	for i := range fake.requests {
		if fake.requests[i].Path == "/api/drive/files/create" && strings.Contains(fake.requests[i].Body, "PNGDATA") && strings.Contains(fake.requests[i].Body, `name="i"`) {
			upload = true
		}
		if fake.requests[i].Path == "/api/notes/create" {
			noteReq = &fake.requests[i]
		}
	}
	fake.mu.Unlock()
	if !upload || noteReq == nil {
		t.Fatalf("note flow incomplete: upload=%v note=%v", upload, noteReq)
	}
	body = nil
	_ = json.Unmarshal([]byte(noteReq.Body), &body)
	if body["i"] != "tok" || body["text"] != "reply" || body["visibility"] != "public" || body["localOnly"] != false || body["replyId"] != "n100" {
		t.Fatalf("bad note body: %v", body)
	}
	fids, _ := body["fileIds"].([]any)
	if len(fids) != 1 || fids[0] != "file1" {
		t.Fatalf("bad fileIds: %v", body)
	}

	// room message: known room cache
	m.mu.Lock()
	m.roomCache["r1"] = true
	m.mu.Unlock()
	roomMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"room msg"}}]}`))
	sent, err = m.send(context.Background(), MessageTarget{Type: "group", GroupID: "r1"}, roomMsg)
	if err != nil || sent.MessageID != "new-room" {
		t.Fatalf("room send failed: %v %+v", err, sent)
	}
	// prefix room:
	sent, err = m.send(context.Background(), MessageTarget{Type: "group", GroupID: "room:r2"}, roomMsg)
	if err != nil || sent.MessageID != "new-room" {
		t.Fatalf("room prefix send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var roomBodies []string
	for _, r := range fake.requests {
		if r.Path == "/api/chat/messages/create-to-room" {
			roomBodies = append(roomBodies, r.Body)
		}
	}
	fake.mu.Unlock()
	if len(roomBodies) != 2 || !strings.Contains(roomBodies[0], `"toRoomId":"r1"`) || !strings.Contains(roomBodies[1], `"toRoomId":"r2"`) {
		t.Fatalf("bad room requests: %v", roomBodies)
	}

	// upload disabled -> not supported
	m.cfg.EnableFileUpload = nil
	off := false
	m.cfg.EnableFileUpload = &off
	if _, err := m.send(context.Background(), MessageTarget{Type: "group", GroupID: "n1"}, noteMsg); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("upload disabled should return not supported: %v", err)
	}
	// empty message rejected
	empty, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[]}`))
	if _, err := m.send(context.Background(), MessageTarget{Type: "private", UserID: "u1"}, empty); err == nil {
		t.Fatal("empty message should fail")
	}
}

func TestMisskeyQueueAPIAndLifecycle(t *testing.T) {
	a := newPluginAdapter()
	if out := handleCall("adapter.poll", ""); !strings.Contains(out, `"host":[]`) {
		t.Fatalf("empty poll: %s", out)
	}
	a.emitLog("hello")
	if calls := a.Poll(); len(calls) != 1 || calls[0].Method != "adapter.emit" {
		t.Fatalf("bad queue: %+v", calls)
	}

	srv, fake := newMisskeyFakeServer(t)
	a = newPluginAdapter()
	payload, _ := json.Marshal(map[string]any{
		"instances": []map[string]any{{
			"name":                 "mk-main",
			"misskey_instance_url": srv.URL,
			"misskey_token":        "tok",
			"reconnect":            false,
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
			if p["action"] == "bot_connected" && p["bot_id"] == "bot1" {
				gotConnected = true
			}
			if p["action"] == "event" {
				ev := asMap(p["event"])
				if toStr(ev["message_id"]) == "n100" && toStr(ev["adapter"]) == "misskey" {
					gotEvent = true
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gotConnected || !gotEvent {
		t.Fatalf("missing lifecycle events: connected=%v event=%v", gotConnected, gotEvent)
	}
	fake.mu.Lock()
	tok := fake.wsToken
	chans := append([]string(nil), fake.wsChans...)
	fake.mu.Unlock()
	if tok != "tok" {
		t.Fatalf("streaming token = %q", tok)
	}
	joined := strings.Join(chans, ",")
	if !strings.Contains(joined, "main") || !strings.Contains(joined, "messaging") || !strings.Contains(joined, "messagingIndex") {
		t.Fatalf("missing subscriptions: %v", chans)
	}
	inst := a.Instances()
	if len(inst) != 1 || inst[0].Name != "mk-main" || !inst[0].Online || inst[0].BotID != "bot1" {
		t.Fatalf("bad instances: %+v", inst)
	}
	res, err := a.API([]byte(`{"bot_id":"bot1","action":"get_status"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["online"] != true || m["nickname"] != "My Bot" {
		t.Fatalf("bad api: %v", m)
	}
	if _, err := a.API([]byte(`{"action":"drive_info"}`)); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unknown action: %v", err)
	}
	calls := a.Stop("test")
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "bot1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bot_disconnected missing on stop: %+v", calls)
	}
}
