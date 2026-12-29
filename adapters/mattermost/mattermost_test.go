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

type mmReq struct {
	Method string
	Path   string
	Auth   string
	Body   string
}

type mmFake struct {
	mu        sync.Mutex
	requests  []mmReq
	authToken string
}

func newMMFakeServer(t *testing.T) (*httptest.Server, *mmFake) {
	t.Helper()
	fake := &mmFake{}
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v4/websocket" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			var auth map[string]any
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if err := conn.ReadJSON(&auth); err == nil {
				data := asMap(auth["data"])
				fake.mu.Lock()
				fake.authToken = toStr(data["token"])
				fake.mu.Unlock()
			}
			postJSON, _ := json.Marshal(map[string]any{
				"id": "p-live", "user_id": "u1", "channel_id": "ch1", "message": "live message",
				"create_at": 1700000000000, "type": "",
			})
			_ = conn.WriteJSON(map[string]any{
				"event": "posted",
				"data": map[string]any{
					"post":                 string(postJSON),
					"channel_type":         "O",
					"sender_name":          "@alice",
					"channel_display_name": "Town Square",
				},
				"broadcast": map[string]any{"channel_id": "ch1"},
			})
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.requests = append(fake.requests, mmReq{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: string(body)})
		fake.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/files/a.pdf" {
			_, _ = w.Write([]byte("PDFDATA"))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/users/me":
			_, _ = w.Write([]byte(`{"id":"u-bot","username":"mybot","nickname":"My Bot"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/channels/ch1/members/u1":
			_, _ = w.Write([]byte(`{"channel_id":"ch1","user_id":"u1","roles":"channel_user channel_admin"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/files/f1/info":
			_, _ = w.Write([]byte(`{"id":"f1","name":"a.png","mime_type":"image/png","size":10}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/files/f2/info":
			_, _ = w.Write([]byte(`{"id":"f2","name":"report.pdf","mime_type":"application/pdf","size":2048}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/channels/direct":
			_, _ = w.Write([]byte(`{"id":"dm-1"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/files":
			_, _ = w.Write([]byte(`{"file_infos":[{"id":"f9"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/posts":
			_, _ = w.Write([]byte(`{"id":"post-1","channel_id":"ch1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fake
}

func TestMattermostRegisterAndValidate(t *testing.T) {
	resp := handleCall("plugin.register", "")
	var reg map[string]any
	if err := json.Unmarshal([]byte(resp), &reg); err != nil {
		t.Fatal(err)
	}
	if reg["name"] != "mattermost" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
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
	if out := handleCall("adapter.validate", `{"instances":[{"mattermost_url":"https://chat.example.com","mattermost_bot_token":"tok"}]}`); !strings.Contains(out, `"ok":true`) {
		t.Fatalf("valid config rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"mattermost_bot_token":"tok"}]}`); !strings.Contains(out, "mattermost_url is required") {
		t.Fatalf("missing url not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"mattermost_url":"https://chat.example.com"}]}`); !strings.Contains(out, "mattermost_bot_token is required") {
		t.Fatalf("missing token not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"mattermost_url":"not a url","mattermost_bot_token":"tok"}]}`); !strings.Contains(out, "valid http") {
		t.Fatalf("bad url not rejected: %s", out)
	}
	cfgs, err := parseConfigPayload(`{"instances":[{"url":"https://chat.example.com/","token":"tok","team":"ops","mattermost_reconnect_delay":2.5}]}`)
	if err != nil || cfgs[0].MattermostURL != "https://chat.example.com" || cfgs[0].MattermostBotToken != "tok" || cfgs[0].MattermostTeam != "ops" || cfgs[0].ReconnectIntervalSeconds != 3 {
		t.Fatalf("alias parse failed: %+v %v", cfgs, err)
	}
}

func TestMattermostConvertMessage(t *testing.T) {
	srv, _ := newMMFakeServer(t)
	cfg := InstanceConfig{Name: "mm", MattermostURL: srv.URL, MattermostBotToken: "tok"}
	m := newPlatformConn(cfg, newPluginAdapter()).(*mattermostConn)
	m.botID = "u-bot"
	m.botUsername = "mybot"

	post := map[string]any{
		"id": "p1", "channel_id": "ch1", "user_id": "u1",
		"message": "@mybot hello team", "create_at": float64(1700000000000),
		"root_id": "p0", "type": "",
		"file_ids": []any{"f1"},
	}
	data := map[string]any{
		"channel_type": "O", "sender_name": "@alice",
		"channel_display_name": "Town Square", "channel_name": "town-square",
	}
	ev := m.convertMessage(context.Background(), post, data)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "mattermost" || ev.BotID != "u-bot" || ev.Type != "message.group" || ev.MessageType != "group" {
		t.Fatalf("bad base fields: %+v", ev)
	}
	if ev.GroupID != "ch1" || ev.GroupName != "Town Square" || ev.UserID != "u1" || ev.MessageID != "p1" {
		t.Fatalf("bad ids: %+v", ev)
	}
	if ev.Time != 1700000000 || ev.QuoteID != "p0" {
		t.Fatalf("bad time/quote: %+v", ev)
	}
	if ev.Sender.Nickname != "alice" || ev.Sender.Card != "alice" || ev.Sender.Role != "admin" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	if !ev.IsToMe || len(ev.At) != 1 || ev.At[0] != "u-bot" {
		t.Fatalf("bad mentions: %+v toMe=%v", ev.At, ev.IsToMe)
	}
	if ev.Text != "hello team" || ev.RawMessage != "@mybot hello team" {
		t.Fatalf("bad text: %q raw=%q", ev.Text, ev.RawMessage)
	}
	var types []string
	for _, seg := range ev.Message.Segments {
		types = append(types, seg.Type)
	}
	if strings.Join(types, ",") != "reply,at,text,image" {
		t.Fatalf("unexpected segments: %v", types)
	}
	img := ev.Message.Segments[len(ev.Message.Segments)-1]
	if img.Attach == nil || img.Attach.URL != srv.URL+"/api/v4/files/f1" || img.Attach.Name != "a.png" {
		t.Fatalf("bad image segment: %+v", img)
	}

	// direct message
	dm := m.convertMessage(context.Background(), post, map[string]any{"channel_type": "D", "sender_name": "@alice"})
	if dm == nil || dm.MessageType != "private" || dm.GroupID != "" || dm.Type != "message.private" {
		t.Fatalf("bad DM event: %+v", dm)
	}

	// handlePosted: self/system/duplicate filtering
	m.a = newPluginAdapter()
	selfPost := map[string]any{"id": "p2", "channel_id": "ch1", "user_id": "u-bot", "message": "self"}
	m.handlePosted(context.Background(), map[string]any{"post": selfPost})
	sysPost := map[string]any{"id": "p3", "channel_id": "ch1", "user_id": "u1", "message": "joined", "type": "system_join_channel"}
	m.handlePosted(context.Background(), map[string]any{"post": sysPost})
	if len(m.a.Poll()) != 0 {
		t.Fatal("self/system posts should be filtered")
	}
	m.handlePosted(context.Background(), map[string]any{"post": map[string]any{"id": "p4", "channel_id": "ch1", "user_id": "u1", "message": "once"}, "channel_type": "O"})
	m.handlePosted(context.Background(), map[string]any{"post": map[string]any{"id": "p4", "channel_id": "ch1", "user_id": "u1", "message": "once"}, "channel_type": "O"})
	calls := m.a.Poll()
	if len(calls) != 1 {
		t.Fatalf("duplicate handling failed: %d events", len(calls))
	}
	var p map[string]any
	_ = json.Unmarshal(calls[0].Payload, &p)
	if p["action"] != "event" {
		t.Fatalf("bad emit: %v", p)
	}
}

func TestMattermostSend(t *testing.T) {
	srv, fake := newMMFakeServer(t)
	cfg := InstanceConfig{Name: "mm", MattermostURL: srv.URL, MattermostBotToken: "tok"}
	m := newPlatformConn(cfg, newPluginAdapter()).(*mattermostConn)
	m.botID = "u-bot"
	m.botUsername = "mybot"
	m.nickname = "My Bot"

	msg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"reply","data":{"id":"p0"}},
		{"type":"text","data":{"text":"hello "}},
		{"type":"at","data":{"qq":"u-bot"}}
	]}`))
	sent, err := m.send(context.Background(), MessageTarget{Type: "group", GroupID: "ch1"}, msg)
	if err != nil || sent.MessageID != "post-1" {
		t.Fatalf("send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var post *mmReq
	for i := range fake.requests {
		if fake.requests[i].Path == "/api/v4/posts" {
			post = &fake.requests[i]
		}
	}
	fake.mu.Unlock()
	if post == nil || post.Auth != "Bearer tok" {
		t.Fatalf("post request missing: %+v", post)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(post.Body), &body)
	if body["channel_id"] != "ch1" || body["message"] != "hello @mybot" || body["root_id"] != "p0" {
		t.Fatalf("bad post body: %v", body)
	}

	// private target creates direct channel
	dmMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"hi"}}]}`))
	if _, err := m.send(context.Background(), MessageTarget{Type: "private", UserID: "u1"}, dmMsg); err != nil {
		t.Fatalf("dm send failed: %v", err)
	}
	fake.mu.Lock()
	var direct, dmPost bool
	for _, r := range fake.requests {
		if r.Path == "/api/v4/channels/direct" && strings.Contains(r.Body, `"u-bot"`) && strings.Contains(r.Body, `"u1"`) {
			direct = true
		}
		if r.Path == "/api/v4/posts" && strings.Contains(r.Body, `"channel_id":"dm-1"`) {
			dmPost = true
		}
	}
	fake.mu.Unlock()
	if !direct || !dmPost {
		t.Fatalf("direct flow incomplete: direct=%v post=%v", direct, dmPost)
	}

	// image bytes -> upload then post with file_ids
	imgMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"pic"}},{"type":"image","data":{},"attachment":{"data":"UE5HREFUQQ==","name":"a.png","mime":"image/png"}}]}`))
	if sent, err := m.send(context.Background(), MessageTarget{Type: "group", GroupID: "ch1"}, imgMsg); err != nil || sent.MessageID != "post-1" {
		t.Fatalf("image send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var upload bool
	var filePost bool
	for _, r := range fake.requests {
		if r.Path == "/api/v4/files" && strings.Contains(r.Body, "PNGDATA") {
			upload = true
		}
		if r.Path == "/api/v4/posts" && strings.Contains(r.Body, `"file_ids":["f9"]`) {
			filePost = true
		}
	}
	fake.mu.Unlock()
	if !upload || !filePost {
		t.Fatalf("image upload flow incomplete: upload=%v post=%v", upload, filePost)
	}
}

func TestMattermostFilesNoticesAndReactions(t *testing.T) {
	srv, fake := newMMFakeServer(t)
	cfg := InstanceConfig{Name: "mm", MattermostURL: srv.URL, MattermostBotToken: "tok"}
	m := newPlatformConn(cfg, newPluginAdapter()).(*mattermostConn)
	m.botID = "u-bot"
	m.botUsername = "mybot"

	// non-image attachment metadata
	post := map[string]any{
		"id": "p-doc", "channel_id": "ch1", "user_id": "u1", "message": "doc",
		"create_at": float64(1700000000000), "file_ids": []any{"f2"},
	}
	ev := m.convertMessage(context.Background(), post, map[string]any{"channel_type": "O", "sender_name": "@alice"})
	if ev == nil {
		t.Fatal("nil event")
	}
	last := ev.Message.Segments[len(ev.Message.Segments)-1]
	if last.Type != "file" || last.Attach == nil || last.Attach.Name != "report.pdf" || last.Attach.Mime != "application/pdf" || last.Attach.Size != 2048 || last.Data["url"] != srv.URL+"/api/v4/files/f2" {
		t.Fatalf("bad file segment: %+v", last)
	}

	// post_edited -> notice message_update
	m.a = newPluginAdapter()
	edited := map[string]any{
		"post": map[string]any{
			"id": "p-doc", "channel_id": "ch1", "user_id": "u1", "message": "edited text", "create_at": float64(1700000000000),
		},
		"channel_type": "O", "sender_name": "@alice",
	}
	m.handlePostEdited(context.Background(), edited)
	// post_deleted -> notice message_delete
	m.handlePostDeleted(map[string]any{
		"post":         map[string]any{"id": "p-doc", "channel_id": "ch1"},
		"channel_type": "O",
	})
	// reaction_added / reaction_removed
	m.handleReaction("reaction_added", map[string]any{
		"reaction": map[string]any{"user_id": "u1", "post_id": "p-doc", "emoji_name": "smile"},
	})
	m.handleReaction("reaction_removed", map[string]any{
		"reaction":   `{"user_id":"u1","post_id":"p-doc","emoji_name":"smile"}`,
		"channel_id": "ch1",
	})
	calls := m.a.Poll()
	if len(calls) != 4 {
		t.Fatalf("expected 4 notices, got %d", len(calls))
	}
	var notices []map[string]any
	for _, c := range calls {
		var p map[string]any
		_ = json.Unmarshal(c.Payload, &p)
		ev := asMap(p["event"])
		notices = append(notices, ev)
	}
	if toStr(notices[0]["kind"]) != "notice" || toStr(notices[0]["notice_type"]) != "message_update" || toStr(notices[0]["text"]) != "edited text" || toStr(notices[0]["message_id"]) != "p-doc" {
		t.Fatalf("bad edit notice: %v", notices[0])
	}
	if toStr(notices[1]["notice_type"]) != "message_delete" || toStr(notices[1]["message_id"]) != "p-doc" {
		t.Fatalf("bad delete notice: %v", notices[1])
	}
	if toStr(notices[2]["notice_type"]) != "reaction_added" || toStr(notices[2]["comment"]) != "smile" || toStr(notices[2]["message_id"]) != "p-doc" {
		t.Fatalf("bad reaction notice: %v", notices[2])
	}
	if toStr(notices[3]["notice_type"]) != "reaction_removed" || toStr(notices[3]["comment"]) != "smile" || toStr(notices[3]["group_id"]) != "ch1" {
		t.Fatalf("bad reaction_removed notice: %v", notices[3])
	}

	// non-image upload by bytes and URL
	fileMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"text","data":{"text":"files"}},
		{"type":"file","data":{},"attachment":{"data":"UERGREFUQQ==","name":"report.pdf","mime":"application/pdf"}},
		{"type":"file","data":{"url":"` + srv.URL + `/files/a.pdf","name":"a.pdf"}}
	]}`))
	if sent, err := m.send(context.Background(), MessageTarget{Type: "group", GroupID: "ch1"}, fileMsg); err != nil || sent.MessageID != "post-1" {
		t.Fatalf("file send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var uploads, postReq int
	for _, r := range fake.requests {
		if r.Path == "/api/v4/files" && r.Method == http.MethodPost {
			uploads++
		}
		if r.Path == "/api/v4/posts" && strings.Contains(r.Body, `"file_ids":["f9","f9"]`) {
			postReq++
		}
	}
	fake.mu.Unlock()
	if uploads != 2 || postReq != 1 {
		t.Fatalf("file upload flow incomplete: uploads=%d posts=%d", uploads, postReq)
	}
}

func TestMattermostQueueAPIAndLifecycle(t *testing.T) {
	a := newPluginAdapter()
	if out := handleCall("adapter.poll", ""); !strings.Contains(out, `"host":[]`) {
		t.Fatalf("empty poll: %s", out)
	}
	a.emitLog("hello")
	if calls := a.Poll(); len(calls) != 1 || calls[0].Method != "adapter.emit" {
		t.Fatalf("bad queue: %+v", calls)
	}

	srv, fake := newMMFakeServer(t)
	a = newPluginAdapter()
	payload, _ := json.Marshal(map[string]any{
		"instances": []map[string]any{{
			"name":                 "mm-main",
			"mattermost_url":       srv.URL,
			"mattermost_bot_token": "tok",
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
			if p["action"] == "bot_connected" && p["bot_id"] == "u-bot" {
				gotConnected = true
			}
			if p["action"] == "event" {
				ev := asMap(p["event"])
				if toStr(ev["message_id"]) == "p-live" && toStr(ev["adapter"]) == "mattermost" {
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
	tok := fake.authToken
	fake.mu.Unlock()
	if tok != "tok" {
		t.Fatalf("websocket auth token = %q", tok)
	}
	inst := a.Instances()
	if len(inst) != 1 || inst[0].Name != "mm-main" || !inst[0].Online || inst[0].BotID != "u-bot" {
		t.Fatalf("bad instances: %+v", inst)
	}
	res, err := a.API([]byte(`{"bot_id":"u-bot","action":"get_login_info"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["online"] != true || m["nickname"] != "My Bot" || m["user_id"] != "u-bot" {
		t.Fatalf("bad api: %v", m)
	}
	if _, err := a.API([]byte(`{"action":"create_team"}`)); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unknown action: %v", err)
	}
	calls := a.Stop("test")
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "u-bot" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bot_disconnected missing on stop: %+v", calls)
	}
}
