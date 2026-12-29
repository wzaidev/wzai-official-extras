package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

type slackReq struct {
	Method string
	Path   string
	Auth   string
	Body   string
}

type slackFake struct {
	mu       sync.Mutex
	requests []slackReq
	wsAck    string
}

func newSlackFakeServer(t *testing.T) (*httptest.Server, *slackFake) {
	t.Helper()
	fake := &slackFake{}
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/socket" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.WriteJSON(map[string]any{"type": "hello", "num_connections": 1})
			_ = conn.WriteJSON(map[string]any{
				"type":        "events_api",
				"envelope_id": "env-1",
				"payload": map[string]any{
					"event": map[string]any{
						"type": "message", "user": "U1", "channel": "C1", "channel_type": "channel",
						"text": "hello <@U999>", "ts": "1700000000.000100", "client_msg_id": "cm-1",
					},
				},
			})
			var ack map[string]any
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if err := conn.ReadJSON(&ack); err == nil {
				fake.mu.Lock()
				fake.wsAck = toStr(ack["envelope_id"])
				fake.mu.Unlock()
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}
		body, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.requests = append(fake.requests, slackReq{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: string(body)})
		fake.mu.Unlock()
		if r.URL.Path == "/upload/abc" {
			_, _ = w.Write([]byte("OK"))
			return
		}
		var req map[string]any
		_ = json.Unmarshal(body, &req)
		switch r.URL.Path {
		case "/api/auth.test":
			_, _ = w.Write([]byte(`{"ok":true,"user_id":"U999","user":"mybot","team":"T1"}`))
		case "/api/apps.connections.open":
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/socket"
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": wsURL})
		case "/api/users.info":
			uid := toStr(req["user"])
			name := map[string]string{"U1": "Alice", "U2": "Bob", "U999": "MyBot"}[uid]
			if name == "" {
				name = uid
			}
			userMap := map[string]any{"id": uid, "real_name": name, "name": name}
			if uid == "U3" {
				userMap["is_admin"] = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": userMap})
		case "/api/conversations.info":
			ch := toStr(req["channel"])
			if ch == "D1" {
				_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"D1","is_im":true}}`))
			} else {
				_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"C1","name":"general","is_im":false}}`))
			}
		case "/api/chat.postMessage":
			_, _ = w.Write([]byte(`{"ok":true,"ts":"1700000000.000200","channel":"C1"}`))
		case "/api/files.getUploadURLExternal":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "upload_url": srv.URL + "/upload/abc", "file_id": "F1"})
		case "/api/files.completeUploadExternal":
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fake
}

func TestSlackRegisterAndValidate(t *testing.T) {
	resp := handleCall("plugin.register", "")
	var reg map[string]any
	if err := json.Unmarshal([]byte(resp), &reg); err != nil {
		t.Fatal(err)
	}
	if reg["name"] != "slack" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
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
	if out := handleCall("adapter.validate", `{"instances":[{"bot_token":"xoxb-a","app_token":"xapp-b"}]}`); !strings.Contains(out, `"ok":true`) {
		t.Fatalf("valid socket config rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"bot_token":"xoxb-a"}]}`); !strings.Contains(out, "app_token is required") {
		t.Fatalf("missing app_token not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"bot_token":"xoxb-a","slack_connection_mode":"webhook"}]}`); !strings.Contains(out, "signing_secret is required") {
		t.Fatalf("missing signing_secret not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"bot_token":"xoxb-a","slack_connection_mode":"carrier-pigeon"}]}`); !strings.Contains(out, "must be socket or webhook") {
		t.Fatalf("bad mode not rejected: %s", out)
	}
	cfgs, err := parseConfigPayload(`{"instances":[{"bot_token":"xoxb-a","slack_connection_mode":"webhook","signing_secret":"sec","slack_webhook_port":3999}]}`)
	if err != nil || cfgs[0].ConnectionMode != "webhook" || cfgs[0].WebhookPort != 3999 || cfgs[0].WebhookPath != defaultWebhookPath {
		t.Fatalf("bad webhook config: %+v %v", cfgs, err)
	}
	// socket_mode bool alias: true -> socket (needs app_token); false -> webhook (needs signing_secret)
	if cfgs, err = parseConfigPayload(`{"instances":[{"bot_token":"xoxb-a","socket_mode":true}]}`); err == nil || !strings.Contains(err.Error(), "app_token is required") {
		t.Fatalf("socket alias without app_token should fail: %+v %v", cfgs, err)
	}
	cfgs, err = parseConfigPayload(`{"instances":[{"bot_token":"xoxb-a","socket_mode":true,"app_token":"xapp-b"}]}`)
	if err != nil || cfgs[0].ConnectionMode != "socket" {
		t.Fatalf("socket alias with app token failed: %+v %v", cfgs, err)
	}
	cfgs, err = parseConfigPayload(`{"instances":[{"bot_token":"xoxb-a","socket_mode":false,"signing_secret":"sec"}]}`)
	if err != nil || cfgs[0].ConnectionMode != "webhook" {
		t.Fatalf("socket_mode=false should select webhook: %+v %v", cfgs, err)
	}
}

func TestSlackConvertMessage(t *testing.T) {
	srv, _ := newSlackFakeServer(t)
	cfg := InstanceConfig{Name: "sl", BotToken: "xoxb-a", AppToken: "xapp-b", ConnectionMode: "socket", APIBase: srv.URL + "/api"}
	s := newPlatformConn(cfg, newPluginAdapter()).(*slackConn)
	s.botID = "U999"

	event := map[string]any{
		"type": "message", "user": "U1", "channel": "C1", "channel_type": "channel",
		"text": "hi <@U999> &amp; <@U2>", "ts": "1700000000.123", "client_msg_id": "cm-9",
		"thread_ts": "1699999999.500",
		"files": []any{map[string]any{
			"id": "F9", "name": "a.png", "mimetype": "image/png", "url_private": "https://files.slack.com/a.png",
		}},
	}
	ev := s.convertMessage(context.Background(), event)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "slack" || ev.BotID != "U999" || ev.Type != "message.group" || ev.MessageType != "group" {
		t.Fatalf("bad base fields: %+v", ev)
	}
	if ev.GroupID != "C1" || ev.GroupName != "general" || ev.UserID != "U1" || ev.MessageID != "cm-9" {
		t.Fatalf("bad ids: %+v", ev)
	}
	if ev.Time != 1700000000 || ev.QuoteID != "1699999999.500" {
		t.Fatalf("bad time/quote: %+v", ev)
	}
	if ev.Sender.Nickname != "Alice" || ev.Sender.Card != "Alice" || ev.Sender.Role != "member" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	if !ev.IsToMe || len(ev.At) != 2 || ev.At[0] != "U999" || ev.At[1] != "U2" {
		t.Fatalf("bad mentions: at=%v toMe=%v", ev.At, ev.IsToMe)
	}
	if !strings.Contains(ev.Text, "hi") || !strings.Contains(ev.Text, "&") {
		t.Fatalf("bad text: %q", ev.Text)
	}
	var types []string
	for _, seg := range ev.Message.Segments {
		types = append(types, seg.Type)
	}
	if strings.Join(types, ",") != "reply,text,at,text,at,text,image" {
		// tail text may be absent depending on mention position; ensure prefix and image
		if !strings.HasPrefix(strings.Join(types, ","), "reply,text,at,text,at") || types[len(types)-1] != "image" {
			t.Fatalf("unexpected segments: %v", types)
		}
	}
	last := ev.Message.Segments[len(ev.Message.Segments)-1]
	if last.Type != "image" || last.Attach == nil || last.Attach.URL != "https://files.slack.com/a.png" {
		t.Fatalf("bad image segment: %+v", last)
	}

	// DM classification via conversations.info + channel_type fallback
	dm := map[string]any{"type": "message", "user": "U1", "channel": "D1", "channel_type": "im", "text": "hello", "ts": "1700000001.000"}
	pev := s.convertMessage(context.Background(), dm)
	if pev == nil || pev.MessageType != "private" || pev.GroupID != "" || pev.Type != "message.private" {
		t.Fatalf("bad DM event: %+v", pev)
	}
	// self message ignored
	self := map[string]any{"type": "message", "user": "U999", "channel": "C1", "text": "self"}
	if got := s.convertMessage(context.Background(), self); got != nil {
		t.Fatalf("self message not filtered: %+v", got)
	}
	// handleSlackEvent filtering
	s.a = newPluginAdapter()
	s.handleSlackEvent(context.Background(), map[string]any{"type": "message", "subtype": "bot_message", "user": "U1", "channel": "C1"})
	s.handleSlackEvent(context.Background(), map[string]any{"type": "message", "bot_id": "B1", "user": "U1", "channel": "C1"})
	if len(s.a.Poll()) != 0 {
		t.Fatal("filtered slack events should not be emitted")
	}
	s.handleSlackEvent(context.Background(), map[string]any{"type": "app_mention", "user": "U1", "channel": "C1", "channel_type": "channel", "text": "<@U999> ping", "ts": "1700000002.000"})
	calls := s.a.Poll()
	if len(calls) != 1 {
		t.Fatalf("expected 1 event, got %d", len(calls))
	}
	var p map[string]any
	_ = json.Unmarshal(calls[0].Payload, &p)
	if p["action"] != "event" {
		t.Fatalf("bad emit: %v", p)
	}
}

func TestSlackSend(t *testing.T) {
	srv, fake := newSlackFakeServer(t)
	cfg := InstanceConfig{Name: "sl", BotToken: "xoxb-a", AppToken: "xapp-b", ConnectionMode: "socket", APIBase: srv.URL + "/api"}
	s := newPlatformConn(cfg, newPluginAdapter()).(*slackConn)
	s.botID = "U999"

	msg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"reply","data":{"id":"1699999999.500"}},
		{"type":"text","data":{"text":"hello "}},
		{"type":"at","data":{"qq":"U2"}}
	]}`))
	sent, err := s.send(context.Background(), MessageTarget{Type: "group", GroupID: "C1"}, msg)
	if err != nil || sent.MessageID != "1700000000.000200" {
		t.Fatalf("send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var post *slackReq
	for i := range fake.requests {
		if fake.requests[i].Path == "/api/chat.postMessage" {
			post = &fake.requests[i]
		}
	}
	fake.mu.Unlock()
	if post == nil || post.Auth != "Bearer xoxb-a" {
		t.Fatalf("chat.postMessage missing: %+v", post)
	}
	var body map[string]any
	_ = json.Unmarshal([]byte(post.Body), &body)
	if body["channel"] != "C1" || body["text"] != "hello <@U2>" || body["thread_ts"] != "1699999999.500" {
		t.Fatalf("bad postMessage body: %v", body)
	}

	// image bytes -> external upload flow + image block
	imgMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"pic"}},{"type":"image","data":{},"attachment":{"data":"UE5HREFUQQ==","name":"a.png"}}]}`))
	if sent, err := s.send(context.Background(), MessageTarget{Type: "group", GroupID: "C1"}, imgMsg); err != nil || sent.MessageID == "" {
		t.Fatalf("image send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var uploadURL, complete, lastPost bool
	for _, r := range fake.requests {
		if strings.Contains(r.Body, `"filename":"a.png"`) && r.Path == "/api/files.getUploadURLExternal" {
			uploadURL = true
		}
		if r.Path == "/upload/abc" {
			if r.Body != "PNGDATA" {
				t.Errorf("upload body = %q", r.Body)
			}
			complete = true
		}
		if r.Path == "/api/files.completeUploadExternal" && strings.Contains(r.Body, `"id":"F1"`) {
			lastPost = true
		}
	}
	fake.mu.Unlock()
	if !uploadURL || !complete || !lastPost {
		t.Fatalf("upload flow incomplete: upload=%v bytes=%v complete=%v", uploadURL, complete, lastPost)
	}

	// empty message rejected
	empty, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[]}`))
	if _, err := s.send(context.Background(), MessageTarget{Type: "group", GroupID: "C1"}, empty); err == nil {
		t.Fatal("empty message should fail")
	}
}

func TestSlackBlocksFilesAndRoles(t *testing.T) {
	srv, fake := newSlackFakeServer(t)
	cfg := InstanceConfig{Name: "sl", BotToken: "xoxb-a", AppToken: "xapp-b", ConnectionMode: "socket", APIBase: srv.URL + "/api"}
	s := newPlatformConn(cfg, newPluginAdapter()).(*slackConn)
	s.botID = "U999"

	// rich_text blocks used when text is missing
	blockEvent := map[string]any{
		"type": "message", "user": "U3", "channel": "C1", "channel_type": "channel",
		"ts": "1700000004.000",
		"blocks": []any{map[string]any{
			"type": "rich_text",
			"elements": []any{map[string]any{
				"type": "rich_text_section",
				"elements": []any{
					map[string]any{"type": "text", "text": "block "},
					map[string]any{"type": "user", "user_id": "U2"},
					map[string]any{"type": "text", "text": " hi"},
				},
			}},
		}},
	}
	ev := s.convertMessage(context.Background(), blockEvent)
	if ev == nil {
		t.Fatal("nil block event")
	}
	if ev.Sender.Role != "admin" {
		t.Fatalf("expected admin role from users.info, got %q", ev.Sender.Role)
	}
	if len(ev.At) != 1 || ev.At[0] != "U2" || !strings.Contains(ev.Text, "block") || !strings.Contains(ev.Text, "hi") {
		t.Fatalf("bad block event: text=%q at=%v", ev.Text, ev.At)
	}

	// non-image inbound file becomes file segment
	fileEvent := map[string]any{
		"type": "message", "user": "U1", "channel": "C1", "channel_type": "channel",
		"text": "see file", "ts": "1700000005.000",
		"files": []any{map[string]any{
			"id": "F8", "name": "report.pdf", "mimetype": "application/pdf",
			"url_private": "https://files.slack.com/report.pdf",
		}},
	}
	fev := s.convertMessage(context.Background(), fileEvent)
	if fev == nil {
		t.Fatal("nil file event")
	}
	last := fev.Message.Segments[len(fev.Message.Segments)-1]
	if last.Type != "file" || last.Attach == nil || last.Attach.Name != "report.pdf" || last.Attach.Mime != "application/pdf" {
		t.Fatalf("bad inbound file segment: %+v", last)
	}

	// non-image outbound upload -> external upload with channel_id + message fallback
	outMsg, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"file","data":{},"attachment":{"data":"UERGREFUQQ==","name":"report.pdf"}}
	]}`))
	sent, err := s.send(context.Background(), MessageTarget{Type: "group", GroupID: "C1"}, outMsg)
	if err != nil || sent.MessageID == "" {
		t.Fatalf("non-image send failed: %v %+v", err, sent)
	}
	fake.mu.Lock()
	var complete, post *slackReq
	for i := range fake.requests {
		switch fake.requests[i].Path {
		case "/api/files.completeUploadExternal":
			complete = &fake.requests[i]
		case "/api/chat.postMessage":
			post = &fake.requests[i]
		}
	}
	fake.mu.Unlock()
	if complete == nil || !strings.Contains(complete.Body, `"channel_id":"C1"`) || !strings.Contains(complete.Body, `"id":"F1"`) {
		t.Fatalf("bad completeUploadExternal body: %+v", complete)
	}
	if post == nil || !strings.Contains(post.Body, "report.pdf") {
		t.Fatalf("bad postMessage fallback: %+v", post)
	}
	var postBody map[string]any
	_ = json.Unmarshal([]byte(post.Body), &postBody)
	if _, hasBlocks := postBody["blocks"]; hasBlocks {
		t.Fatalf("non-image upload should not use image block: %v", postBody)
	}
}

func TestSlackInteractiveAndSlash(t *testing.T) {
	srv, fake := newSlackFakeServer(t)
	cfg := InstanceConfig{Name: "sl", BotToken: "xoxb-a", AppToken: "xapp-b", ConnectionMode: "socket", APIBase: srv.URL + "/api"}
	s := newPlatformConn(cfg, newPluginAdapter()).(*slackConn)
	s.botID = "U999"

	s.handleInteractive(context.Background(), map[string]any{
		"type":    "block_actions",
		"user":    map[string]any{"id": "U3"},
		"channel": map[string]any{"id": "C1"},
		"message": map[string]any{"ts": "1700000010.000"},
		"actions": []any{map[string]any{
			"action_id": "approve", "block_id": "blk1", "value": "yes",
		}},
	})
	s.handleInteractive(context.Background(), map[string]any{
		"type": "view_submission",
		"user": map[string]any{"id": "U3"},
		"view": map[string]any{"id": "V1", "callback_id": "feedback_form"},
	})
	s.handleSlashCommand(context.Background(), map[string]any{
		"command": "/deploy", "text": "prod", "user_id": "U1", "channel_id": "C1",
	})
	calls := s.a.Poll()
	if len(calls) != 3 {
		t.Fatalf("expected 3 notice events, got %d", len(calls))
	}
	var notices []map[string]any
	for _, c := range calls {
		var p map[string]any
		_ = json.Unmarshal(c.Payload, &p)
		ev := asMap(p["event"])
		if ev["kind"] != "notice" {
			t.Fatalf("expected notice kind: %v", ev)
		}
		notices = append(notices, ev)
	}
	if toStr(notices[0]["notice_type"]) != "block_actions" || toStr(notices[0]["text"]) != "yes" || toStr(notices[0]["comment"]) != "approve" || toStr(notices[0]["message_id"]) != "1700000010.000" || toStr(notices[0]["group_id"]) != "C1" {
		t.Fatalf("bad block_actions notice: %v", notices[0])
	}
	if toStr(notices[1]["notice_type"]) != "view_submission" || toStr(notices[1]["text"]) != "feedback_form" || toStr(notices[1]["message_id"]) != "V1" {
		t.Fatalf("bad view_submission notice: %v", notices[1])
	}
	if toStr(notices[2]["notice_type"]) != "slash_command" || toStr(notices[2]["text"]) != "/deploy prod" || toStr(notices[2]["comment"]) != "deploy" || toStr(notices[2]["group_id"]) != "C1" {
		t.Fatalf("bad slash notice: %v", notices[2])
	}

	// webhook interactive routing with signature
	cfg2 := cfg
	cfg2.ConnectionMode = "webhook"
	cfg2.SigningSecret = "secret"
	s2 := newPlatformConn(cfg2, newPluginAdapter()).(*slackConn)
	s2.botID = "U999"
	sign := func(body []byte, ts string) string {
		mac := hmac.New(sha256.New, []byte("secret"))
		mac.Write([]byte("v0:" + ts + ":"))
		mac.Write(body)
		return "v0=" + hex.EncodeToString(mac.Sum(nil))
	}
	ts := "1700000000"
	body := []byte(`{"type":"block_actions","user":{"id":"U1"},"channel":{"id":"C1"},"actions":[{"action_id":"go","value":"v"}]}`)
	req := httptest.NewRequest(http.MethodPost, defaultWebhookPath, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", sign(body, ts))
	rec := httptest.NewRecorder()
	s2.handleWebhookHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("webhook interactive should 200, got %d", rec.Code)
	}
	deadline := time.Now().Add(2 * time.Second)
	got := false
	for time.Now().Before(deadline) && !got {
		for _, c := range s2.a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(c.Payload, &p)
			ev := asMap(p["event"])
			if toStr(ev["notice_type"]) == "block_actions" && toStr(ev["text"]) == "v" {
				got = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !got {
		t.Fatal("webhook interactive notice not emitted")
	}
	fake.mu.Lock()
	_ = fake
	fake.mu.Unlock()
}

func TestSlackWebhookHandler(t *testing.T) {
	srv, _ := newSlackFakeServer(t)
	cfg := InstanceConfig{Name: "sl", BotToken: "xoxb-a", SigningSecret: "secret", ConnectionMode: "webhook", APIBase: srv.URL + "/api", WebhookPath: defaultWebhookPath}
	s := newPlatformConn(cfg, newPluginAdapter()).(*slackConn)
	s.botID = "U999"
	s.a = newPluginAdapter()

	sign := func(body []byte, ts string) string {
		mac := hmac.New(sha256.New, []byte("secret"))
		mac.Write([]byte("v0:" + ts + ":"))
		mac.Write(body)
		return "v0=" + hex.EncodeToString(mac.Sum(nil))
	}
	ts := "1700000000"

	// url_verification
	body := []byte(`{"type":"url_verification","challenge":"chal-1"}`)
	req := httptest.NewRequest(http.MethodPost, cfg.WebhookPath, bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", sign(body, ts))
	rec := httptest.NewRecorder()
	s.handleWebhookHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "chal-1") {
		t.Fatalf("url_verification failed: %d %s", rec.Code, rec.Body.String())
	}

	// invalid signature
	req = httptest.NewRequest(http.MethodPost, cfg.WebhookPath, bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", "v0=deadbeef")
	rec = httptest.NewRecorder()
	s.handleWebhookHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad signature should be 400, got %d", rec.Code)
	}

	// event_callback enqueues event
	evBody := []byte(`{"type":"event_callback","event":{"type":"message","user":"U1","channel":"C1","channel_type":"channel","text":"webhook hi","ts":"1700000003.000"}}`)
	req = httptest.NewRequest(http.MethodPost, cfg.WebhookPath, bytesReader(evBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slack-Request-Timestamp", ts)
	req.Header.Set("X-Slack-Signature", sign(evBody, ts))
	rec = httptest.NewRecorder()
	s.handleWebhookHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("event_callback failed: %d", rec.Code)
	}
	deadline := time.Now().Add(2 * time.Second)
	got := false
	var seen []string
	for time.Now().Before(deadline) {
		for _, call := range s.a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			seen = append(seen, string(call.Payload))
			if p["action"] == "event" {
				ev := asMap(p["event"])
				if toStr(ev["text"]) == "webhook hi" {
					got = true
				}
			}
		}
		if got {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !got {
		t.Fatalf("webhook event not emitted; seen=%v", seen)
	}
}

func bytesReader(b []byte) *strings.Reader { return strings.NewReader(string(b)) }

func TestSlackQueueAPIAndLifecycle(t *testing.T) {
	a := newPluginAdapter()
	if out := handleCall("adapter.poll", ""); !strings.Contains(out, `"host":[]`) {
		t.Fatalf("empty poll: %s", out)
	}
	a.emitLog("hello")
	if calls := a.Poll(); len(calls) != 1 || calls[0].Method != "adapter.emit" {
		t.Fatalf("bad queue: %+v", calls)
	}

	srv, fake := newSlackFakeServer(t)
	a = newPluginAdapter()
	payload, _ := json.Marshal(map[string]any{
		"instances": []map[string]any{{
			"name":                  "sl-main",
			"bot_token":             "xoxb-a",
			"app_token":             "xapp-b",
			"slack_connection_mode": "socket",
			"slack_api_base":        srv.URL + "/api",
			"reconnect":             false,
		}},
	})
	if err := a.Start(payload); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	gotConnected := false
	var ev map[string]any
	for time.Now().Before(deadline) && (!gotConnected || ev == nil) {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "bot_connected" && p["bot_id"] == "U999" {
				gotConnected = true
			}
			if p["action"] == "event" {
				e := asMap(p["event"])
				if toStr(e["message_id"]) == "cm-1" {
					ev = e
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !gotConnected || ev == nil {
		t.Fatalf("missing lifecycle events: connected=%v event=%v", gotConnected, ev)
	}
	if toStr(ev["adapter"]) != "slack" || toStr(ev["message_type"]) != "group" || toStr(ev["group_id"]) != "C1" || !strings.Contains(toStr(ev["text"]), "hello") {
		t.Fatalf("bad event: %v", ev)
	}
	fake.mu.Lock()
	ack := fake.wsAck
	fake.mu.Unlock()
	// ack may race with the assertion loop; give it a brief moment.
	if ack == "" {
		for i := 0; i < 50 && ack == ""; i++ {
			time.Sleep(10 * time.Millisecond)
			fake.mu.Lock()
			ack = fake.wsAck
			fake.mu.Unlock()
		}
	}
	if ack != "env-1" {
		t.Fatalf("envelope ack = %q, want env-1", ack)
	}
	inst := a.Instances()
	if len(inst) != 1 || inst[0].Name != "sl-main" || !inst[0].Online || inst[0].BotID != "U999" {
		t.Fatalf("bad instances: %+v", inst)
	}
	res, err := a.API([]byte(`{"bot_id":"U999","action":"get_status"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["online"] != true || m["nickname"] != "mybot" {
		t.Fatalf("bad api: %v", m)
	}
	if _, err := a.API([]byte(`{"action":"post_ephemeral"}`)); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unknown action: %v", err)
	}
	calls := a.Stop("test")
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "U999" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bot_disconnected missing on stop: %+v", calls)
	}
}
