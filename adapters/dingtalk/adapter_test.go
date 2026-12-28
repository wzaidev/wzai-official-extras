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

func TestDingtalkConfigValidation(t *testing.T) {
	if _, err := parseConfigPayload(""); err == nil {
		t.Fatal("empty config must fail")
	}
	if _, err := parseConfigPayload(`{"instances":[]}`); err == nil {
		t.Fatal("empty instances must fail")
	}
	bad := []string{
		`{"instances":[{"name":"a","client_id":"id"}]}`,
		`{"instances":[{"name":"a","client_secret":"s"}]}`,
		`{"instances":[{"name":"a","client_id":"1","client_secret":"s"},{"name":"a","client_id":"2","client_secret":"s"}]}`,
		`{"instances":[{"name":"a","client_id":"1","client_secret":"s","reconnect_interval_seconds":-2}]}`,
	}
	for _, c := range bad {
		if _, err := parseConfigPayload(c); err == nil {
			t.Fatalf("expected error for %s", c)
		}
	}
	insts, err := parseConfigPayload(`{"instances":[{"name":"main","app_key":"id","app_secret":"sec","robot_code":"robot-1"}]}`)
	if err != nil {
		t.Fatalf("alias config: %v", err)
	}
	if len(insts) != 1 || insts[0].ClientID != "id" || insts[0].ClientSecret != "sec" || insts[0].robotCode() != "robot-1" || insts[0].botID() != "id" {
		t.Fatalf("parsed=%+v", insts[0])
	}
	if !insts[0].reconnectEnabled() || insts[0].reconnectInterval() != 10 {
		t.Fatalf("defaults wrong: %+v", insts[0])
	}
	if _, err := parseConfigPayload(`{"adapters":{"dingtalk":{"instances":[{"name":"x","client_id":"a","client_secret":"s"}]}}}`); err != nil {
		t.Fatalf("envelope config: %v", err)
	}
}

func TestConvertDingtalkMessages(t *testing.T) {
	raw := json.RawMessage(`{
		"msgId":"msg-1",
		"createAt":1700000000123,
		"conversationType":"2",
		"conversationId":"cid-1",
		"conversationTitle":"Team",
		"senderId":"$:LWCP_v1:$user-1",
		"senderNick":"Alice",
		"senderStaffId":"staff-1",
		"chatbotUserId":"$:LWCP_v1:$bot-1",
		"robotCode":"robot-1",
		"msgtype":"text",
		"text":{"content":"hello"},
		"isAdmin":true,
		"isInAtList":true,
		"atUsers":[{"dingtalkId":"$:LWCP_v1:$other"},{"dingtalkId":"$:LWCP_v1:$bot-1"}]
	}`)
	ev, staff, ok := convertDingtalkMessage(raw, "client-1", "client-1", 99)
	if !ok || ev == nil {
		t.Fatal("message should convert")
	}
	if staff != "staff-1" || ev.UserID != "user-1" || ev.Sender.Nickname != "Alice" || ev.Sender.Role != "admin" {
		t.Fatalf("sender fields: %+v staff=%s", ev, staff)
	}
	if ev.MessageType != "group" || ev.GroupID != "cid-1" || ev.GroupName != "Team" || ev.Type != "message.group" {
		t.Fatalf("routing fields: %+v", ev)
	}
	if ev.BotID != "client-1" || ev.MessageID != "msg-1" || ev.Time != 1700000000 || ev.Text != "hello" {
		t.Fatalf("identity/time: %+v", ev)
	}
	var sawText, sawAt, sawImage bool
	for _, s := range ev.Message.Segments {
		switch s.Type {
		case "text":
			sawText = s.Data["text"] == "hello"
		case "at":
			if s.Data["qq"] == "other" {
				sawAt = true
			}
			if s.Data["qq"] == "bot-1" {
				t.Fatal("self at mention should be skipped")
			}
		case "image":
			sawImage = true
		}
	}
	if !sawText || !sawAt || sawImage {
		t.Fatalf("segments wrong: %+v", ev.Message.Segments)
	}

	// Self message filtered.
	selfRaw := json.RawMessage(`{"msgId":"m","senderId":"$:LWCP_v1:$bot-1","chatbotUserId":"$:LWCP_v1:$bot-1","msgtype":"text","text":{"content":"x"}}`)
	if _, _, ok := convertDingtalkMessage(selfRaw, "client", "client", 1); ok {
		t.Fatal("self message must be filtered")
	}

	// Private message + richText with picture.
	privRaw := json.RawMessage(`{"msgId":"m2","createAt":"1700000000000","conversationType":"1","senderId":"$:LWCP_v1:$user-2","senderNick":"Bob","senderStaffId":"staff-2","msgtype":"text","text":{"content":"dm"}}`)
	ev, staff, ok = convertDingtalkMessage(privRaw, "client", "client", 5)
	if !ok || staff != "staff-2" || ev.MessageType != "private" || ev.GroupID != "" || ev.Sender.Role != "" || ev.Time != 1700000000 {
		t.Fatalf("private message wrong: %+v", ev)
	}
	richRaw := json.RawMessage(`{"msgId":"m3","conversationType":"2","conversationId":"cid-2","senderId":"u3","senderNick":"Carol","msgtype":"richText","content":{"richText":[{"text":"caption"},{"type":"picture","downloadCode":"dc-1"}]}}`)
	ev, _, ok = convertDingtalkMessage(richRaw, "client", "client", 0)
	if !ok || !strings.Contains(ev.Text, "caption") {
		t.Fatalf("richtext wrong: %+v", ev)
	}
	sawImage = false
	for _, s := range ev.Message.Segments {
		if s.Type == "image" && s.Data["download_code"] == "dc-1" {
			sawImage = true
		}
	}
	if !sawImage {
		t.Fatalf("richtext image missing: %+v", ev.Message.Segments)
	}
	// Rich text leading @bot text stripped.
	richAt := json.RawMessage(`{"msgId":"m4","conversationType":"2","conversationId":"cid","senderId":"u","msgtype":"richText","chatbotUserId":"bot","atUsers":[{"dingtalkId":"bot"}],"content":{"richText":[{"text":"@Bot"},{"text":" hello"}]}}`)
	ev, _, ok = convertDingtalkMessage(richAt, "client", "client", 0)
	if !ok || strings.HasPrefix(ev.Text, "@Bot") || !strings.Contains(ev.Text, "hello") {
		t.Fatalf("leading bot mention not stripped: %+v", ev)
	}
}

func TestDingtalkOutgoingAndSendREST(t *testing.T) {
	msg, err := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"qq":"u1"}},{"type":"image","data":{"url":"https://example.com/a.png"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	text, images := buildDingtalkText(msg.Segments)
	if text != "hi @u1" || len(images) != 1 {
		t.Fatalf("build text=%q images=%v", text, images)
	}

	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.RequestURI()+" token="+r.Header.Get("x-acs-dingtalk-access-token")+" body="+string(buf))
		mu.Unlock()
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok", "expireIn": 7200})
		case "/v1.0/robot/groupMessages/send":
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": "pqk-1"})
		case "/v1.0/robot/oToMessages/batchSend":
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": "pqk-2"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldBase, oldOAuth := dingtalkAPIBase, dingtalkOAuthURL
	dingtalkAPIBase, dingtalkOAuthURL = srv.URL, srv.URL+"/v1.0/oauth2/accessToken"
	defer func() { dingtalkAPIBase, dingtalkOAuthURL = oldBase, oldOAuth }()

	cfg := InstanceConfig{Name: "main", ClientID: "id", ClientSecret: "secret", RobotCode: "robot-1", Markdown: false, BotID: "id"}
	c := newDingtalkClient(cfg)
	c.rememberStaff("user-1", "staff-1")
	ctx := context.Background()

	sent, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "cid-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "text", Data: map[string]string{"text": "hello"}},
		{Type: "image", Data: map[string]string{"url": "https://example.com/a.png"}},
	}})
	if err != nil || sent.MessageID != "pqk-1" {
		t.Fatalf("group send: %+v %v", sent, err)
	}
	sent, err = c.sendMessage(ctx, SendTarget{Type: "private", UserID: "user-1"}, &OutgoingMessage{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "dm"}}}})
	if err != nil || sent.MessageID != "pqk-2" {
		t.Fatalf("private send: %+v %v", sent, err)
	}
	// Markdown text mode.
	c.cfg.Markdown = true
	if _, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "cid-1"}, &OutgoingMessage{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "md"}}}}); err != nil {
		t.Fatal(err)
	}
	// Unsupported message.
	if _, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "cid-1"}, &OutgoingMessage{Segments: []Segment{{Type: "reply", Data: map[string]string{"id": "x"}}}}); err == nil {
		t.Fatal("empty message must error")
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(requests, "\n")
	if !strings.Contains(joined, `"msgKey":"sampleText"`) || !strings.Contains(joined, `"openConversationId":"cid-1"`) || !strings.Contains(joined, `"robotCode":"robot-1"`) {
		t.Fatalf("group text payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msgKey":"sampleImageMsg"`) || !strings.Contains(joined, `\"photoURL\":\"https://example.com/a.png\"`) {
		t.Fatalf("image payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"userIds":["staff-1"]`) || !strings.Contains(joined, `"msgParam":"{\"content\":\"dm\"}"`) {
		t.Fatalf("private payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msgKey":"sampleMarkdown"`) || !strings.Contains(joined, `\"text\":\"md\"`) {
		t.Fatalf("markdown payload missing:\n%s", joined)
	}
}

func TestDingtalkStreamFlowAndLifecycle(t *testing.T) {
	defaultAdapter = newPluginAdapter()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ackCh := make(chan map[string]any, 4)
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/gateway/connections/open":
			buf, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(buf), `"clientId":"id-1"`) || !strings.Contains(string(buf), `"topic":"/v1.0/im/bot/messages/get"`) || strings.Contains(string(buf), "bogus") {
				http.Error(w, "bad open body", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": "ws" + strings.TrimPrefix(srvURL, "http") + "/ws", "ticket": "tk 1"})
		case "/ws":
			if r.URL.Query().Get("ticket") != "tk 1" {
				http.Error(w, "bad ticket", http.StatusForbidden)
				return
			}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			// System ping frame.
			_ = conn.WriteJSON(map[string]any{
				"specVersion": "1.0", "type": "SYSTEM",
				"headers": map[string]string{"topic": "ping", "messageId": "sys-1"},
				"data":    "{}",
			})
			_, ackRaw, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var ack map[string]any
			_ = json.Unmarshal(ackRaw, &ack)
			ackCh <- ack
			// Bot message callback frame (data is an escaped JSON string).
			data := `{"msgId":"msg-1","createAt":1700000000000,"conversationType":"2","conversationId":"cid-1","conversationTitle":"Team","senderId":"$:LWCP_v1:$user-1","senderNick":"Alice","senderStaffId":"staff-1","chatbotUserId":"$:LWCP_v1:$bot-1","msgtype":"text","text":{"content":"ping"}}`
			_ = conn.WriteJSON(map[string]any{
				"specVersion": "1.0", "type": "CALLBACK",
				"headers": map[string]string{"topic": "/v1.0/im/bot/messages/get", "messageId": "cb-1", "contentType": "application/json"},
				"data":    data,
			})
			_, ackRaw, err = conn.ReadMessage()
			if err != nil {
				return
			}
			ack = map[string]any{}
			_ = json.Unmarshal(ackRaw, &ack)
			ackCh <- ack
			// Hold open until the test stops the adapter.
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
	srvURL = srv.URL
	oldOpen := dingtalkOpenURL
	dingtalkOpenURL = srv.URL + "/v1.0/gateway/connections/open"
	defer func() { dingtalkOpenURL = oldOpen }()

	// register/validate
	reg := handleCall("plugin.register", "")
	if !strings.Contains(reg, `"name":"dingtalk"`) || !strings.Contains(reg, `"kind":"adapter"`) {
		t.Fatalf("register=%s", reg)
	}
	if res := handleCall("adapter.validate", `{}`); !strings.Contains(res, "error") {
		t.Fatalf("validate should fail: %s", res)
	}
	cfg := `{"instances":[{"name":"main","client_id":"id-1","client_secret":"secret-1","reconnect":false}]}`
	if res := handleCall("adapter.validate", cfg); res != `{"ok":true}` {
		t.Fatalf("validate=%s", res)
	}
	if res := handleCall("adapter.start", cfg); res != `{"result":"ok"}` {
		t.Fatalf("start=%s", res)
	}

	deadline := time.Now().Add(5 * time.Second)
	gotConnected, gotEvent := false, false
	for time.Now().Before(deadline) && (!gotConnected || !gotEvent) {
		for _, call := range defaultAdapter.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			switch p["action"] {
			case "bot_connected":
				if p["bot_id"] == "id-1" {
					gotConnected = true
				}
			case "event":
				raw, _ := json.Marshal(p["event"])
				if strings.Contains(string(raw), `"message_id":"msg-1"`) && strings.Contains(string(raw), `"group_id":"cid-1"`) && strings.Contains(string(raw), `"user_id":"user-1"`) {
					gotEvent = true
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !gotConnected || !gotEvent {
		t.Fatalf("stream flow incomplete: connected=%v event=%v", gotConnected, gotEvent)
	}
	// Verify acks for ping and callback frames.
	for i := 0; i < 2; i++ {
		select {
		case ack := <-ackCh:
			if ack["code"].(float64) != 200 {
				t.Fatalf("ack code=%v", ack)
			}
			headers, _ := ack["headers"].(map[string]any)
			if headers["messageId"] == "" || headers["contentType"] != "application/json" {
				t.Fatalf("ack headers=%v", ack)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("missing ack %d", i)
		}
	}
	// API actions.
	if res := handleCall("adapter.api", `{"bot_id":"id-1","action":"get_status","params":{}}`); !strings.Contains(res, `"online":true`) || !strings.Contains(res, `"robot_code":"id-1"`) {
		t.Fatalf("get_status=%s", res)
	}
	if res := handleCall("adapter.api", `{"bot_id":"id-1","action":"get_login_info","params":{}}`); !strings.Contains(res, `"user_id":"id-1"`) || strings.Contains(res, "secret-1") {
		t.Fatalf("get_login_info=%s", res)
	}
	if res := handleCall("adapter.api", `{"bot_id":"id-1","action":"delete_msg","params":{}}`); !strings.Contains(res, "not supported") {
		t.Fatalf("delete_msg=%s", res)
	}
	if res := handleCall("adapter.api", `{"bot_id":"id-1","action":"nope","params":{}}`); !strings.Contains(res, "unsupported action") {
		t.Fatalf("unknown action=%s", res)
	}
	insts := defaultAdapter.Instances()
	if len(insts) != 1 || !insts[0].Online || insts[0].BotID != "id-1" || insts[0].Protocol != "dingtalk" {
		t.Fatalf("instances=%+v", insts)
	}
	stopResp := handleCall("adapter.stop", `{"reason":"test"}`)
	if !strings.Contains(stopResp, `"bot_disconnected"`) || !strings.Contains(stopResp, `"bot_id":"id-1"`) {
		t.Fatalf("stop response=%s", stopResp)
	}
	if res := handleCall("adapter.poll", ""); res != `{"host":[]}` {
		t.Fatalf("empty poll=%s", res)
	}
}
