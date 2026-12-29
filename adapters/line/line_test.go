package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func decodeMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad json %q: %v", s, err)
	}
	return m
}

func signLine(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func TestRegisterSchemaAndValidate(t *testing.T) {
	reg := decodeMap(t, handleCall("plugin.register", ""))
	if reg["name"] != "line" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
		t.Fatalf("unexpected register: %v", reg)
	}
	schema, _ := reg["schema"].(map[string]any)
	if schema == nil || schema["instance_fields"] == nil {
		t.Fatal("schema missing")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{}`)); res["error"] == nil {
		t.Fatal("expected instances required")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"channel_token":"t"}]}`)); res["error"] == nil {
		t.Fatal("expected channel_secret required")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"channel_access_token":"t","channel_secret":"s","port":70000}]}`)); res["error"] == nil {
		t.Fatal("expected port range error")
	}
	ok := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"l1","channel_access_token":"t","channel_secret":"s","host":"127.0.0.1","port":18081,"path":"/hook"}]}`))
	if ok["ok"] != true {
		t.Fatalf("valid config rejected: %v", ok)
	}
}

func TestVerifyLineSignature(t *testing.T) {
	body := []byte(`{"events":[]}`)
	sig := signLine("secret", body)
	if !verifyLineSignature("secret", body, sig) {
		t.Fatal("valid signature rejected")
	}
	if verifyLineSignature("secret", body, "bad") {
		t.Fatal("bad signature accepted")
	}
	if verifyLineSignature("other", body, sig) {
		t.Fatal("wrong secret accepted")
	}
}

func TestConvertLineMessageEvents(t *testing.T) {
	// Group text with mention (UTF-16 indexes).
	ev := lineEvent{
		Type:           "message",
		Timestamp:      1700000000123,
		ReplyToken:     "rt-1",
		WebhookEventID: "we-1",
		Source:         lineSource{Type: "group", UserID: "u-1", GroupID: "g-1", GroupName: "Group 1"},
		Message: &lineMessage{
			ID:   "m-1",
			Type: "text",
			Text: "Hi @bob there",
			Mention: &lineMention{Mentionees: []lineMentionee{
				{Index: 3, Length: 4, Type: "user", UserID: "u-2"},
			}},
		},
	}
	p := convertLineEvent(ev, "linebot", 1800000000)
	if p == nil {
		t.Fatal("nil payload")
	}
	if p.Adapter != "line" || p.BotID != "linebot" || p.MessageType != "group" || p.Type != "message.group" {
		t.Fatalf("bad routing: %+v", p)
	}
	if p.GroupID != "g-1" || p.GroupName != "Group 1" || p.UserID != "u-1" || p.MessageID != "m-1" {
		t.Fatalf("bad ids: %+v", p)
	}
	if p.Time != 1700000000 || p.Sender.Role != "member" || p.Sender.UserID != "u-1" {
		t.Fatalf("bad sender/time: %+v", p)
	}
	var types []string
	for _, s := range p.Message.Segments {
		types = append(types, s.Type)
	}
	if strings.Join(types, ",") != "text,at,text" {
		t.Fatalf("bad segments: %+v", p.Message)
	}
	if p.Text != "Hi @bob there" {
		t.Fatalf("bad text: %q", p.Text)
	}
	if p.RawMessage != "Hi @bob there" {
		t.Fatalf("bad raw message: %q", p.RawMessage)
	}

	// Private external image.
	ev2 := lineEvent{
		Type: "message", Timestamp: 1700000000, WebhookEventID: "we-2",
		Source:  lineSource{Type: "user", UserID: "u-9"},
		Message: &lineMessage{ID: "m-2", Type: "image", ContentProvider: &lineContentProvider{Type: "external", OriginalContentURL: "https://e/x.png"}},
	}
	p2 := convertLineEvent(ev2, "linebot", 1800000000)
	if p2 == nil || p2.MessageType != "private" || p2.GroupID != "" || p2.UserID != "u-9" {
		t.Fatalf("bad private event: %+v", p2)
	}
	if len(p2.Message.Segments) != 1 || p2.Message.Segments[0].Type != "image" || p2.Message.Segments[0].Data["url"] != "https://e/x.png" || p2.Text != "[image]" {
		t.Fatalf("bad image segments: %+v text=%q", p2.Message, p2.Text)
	}

	// Standby and non-message ignored.
	ev.Mode = "standby"
	if convertLineEvent(ev, "linebot", 1) != nil {
		t.Fatal("standby event not ignored")
	}
	ev.Mode = ""
	ev.Type = "follow"
	if convertLineEvent(ev, "linebot", 1) != nil {
		t.Fatal("follow event not ignored")
	}
}

func TestLineWebhookHandler(t *testing.T) {
	cfg := InstanceConfig{Name: "l1", ChannelToken: "tok", ChannelSecret: "sec", Host: "127.0.0.1", Port: 1, Path: "/line/webhook"}
	c := newLineClient(cfg)
	var got []EventPayload
	c.onEvent = func(ev EventPayload) { got = append(got, ev) }
	c.dedup = map[string]int64{}
	c.replyTokens = map[string]lineReplyToken{}

	body := []byte(`{"destination":"Udest","events":[{"type":"message","mode":"active","timestamp":1700000000000,"replyToken":"rt-9","webhookEventId":"ev-1","source":{"type":"user","userId":"u-1"},"message":{"id":"m-1","type":"text","text":"hello"}}]}`)
	req := httptest.NewRequest(http.MethodPost, "/line/webhook", strings.NewReader(string(body)))
	req.Header.Set("X-Line-Signature", signLine("sec", body))
	rr := httptest.NewRecorder()
	c.handleWebhook(rr, req)
	if rr.Code != 200 || len(got) != 1 {
		t.Fatalf("code=%d got=%d", rr.Code, len(got))
	}
	if got[0].Text != "hello" || got[0].MessageID != "m-1" || got[0].UserID != "u-1" {
		t.Fatalf("bad event: %+v", got[0])
	}
	// Duplicate delivery skipped.
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/line/webhook", strings.NewReader(string(body)))
	req.Header.Set("X-Line-Signature", signLine("sec", body))
	c.handleWebhook(rr, req)
	if len(got) != 1 {
		t.Fatalf("duplicate event delivered: %d", len(got))
	}
	if c.consumeReplyToken("l1", "u-1", time.Now().Unix()) != "rt-9" {
		t.Fatal("reply token not cached")
	}
	// Invalid signature.
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/line/webhook", strings.NewReader(`{}`))
	req.Header.Set("X-Line-Signature", "invalid")
	c.handleWebhook(rr, req)
	if rr.Code != 400 {
		t.Fatalf("expected 400, got %d", rr.Code)
	}
}

func TestLineSendPushReplyAndAPI(t *testing.T) {
	var calls []string
	var bodies []map[string]any
	failReply := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.Path)
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("bad auth: %s", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		bodies = append(bodies, body)
		switch r.URL.Path {
		case "/v2/bot/message/reply":
			if failReply {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"message":"invalid reply token"}`))
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/v2/bot/message/push":
			_, _ = w.Write([]byte(`{}`))
		case "/v2/bot/info":
			_, _ = w.Write([]byte(`{"userId":"Ubot","displayName":"MyBot","pictureUrl":"https://p"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := InstanceConfig{Name: "l1", ChannelToken: "tok", ChannelSecret: "sec", APIBaseURL: srv.URL}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	c := newLineClient(cfg)
	c.online = true
	a.clients = []*lineClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true

	// Reply using explicit reply token.
	sent, err := a.Send([]byte(`{"target":{"type":"group","group_id":"g-1"},"reply_token":"rt-1","message":{"segments":[{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"name":"bob"}}]}}`))
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID == "" {
		t.Fatal("missing message id")
	}
	if len(calls) != 1 || calls[0] != "/v2/bot/message/reply" {
		t.Fatalf("bad calls: %v", calls)
	}
	if bodies[0]["replyToken"] != "rt-1" {
		t.Fatalf("bad reply body: %v", bodies[0])
	}
	msgs, _ := bodies[0]["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["text"] != "hi @bob" {
		t.Fatalf("bad messages: %v", bodies[0]["messages"])
	}

	// Push when no reply token.
	calls = nil
	bodies = nil
	if _, err := a.Send([]byte(`{"target":{"type":"private","user_id":"u-1"},"message":"yo"}`)); err != nil {
		t.Fatalf("push send failed: %v", err)
	}
	if len(calls) != 1 || calls[0] != "/v2/bot/message/push" || bodies[0]["to"] != "u-1" {
		t.Fatalf("bad push: calls=%v body=%v", calls, bodies)
	}

	// Reply failure falls back to push.
	calls = nil
	bodies = nil
	failReply = true
	if _, err := a.Send([]byte(`{"target":{"type":"private","user_id":"u-1"},"reply_token":"bad","message":"yo"}`)); err != nil {
		t.Fatalf("fallback failed: %v", err)
	}
	if len(calls) != 2 || calls[0] != "/v2/bot/message/reply" || calls[1] != "/v2/bot/message/push" {
		t.Fatalf("expected reply then push, got %v", calls)
	}

	// Image with https URL becomes an image message.
	calls = nil
	bodies = nil
	failReply = false
	if _, err := a.Send([]byte(`{"target":{"type":"private","user_id":"u-1"},"message":{"segments":[{"type":"image","data":{"url":"https://e/a.png"}}]}}`)); err != nil {
		t.Fatalf("image send failed: %v", err)
	}
	msgs, _ = bodies[0]["messages"].([]any)
	img, _ := msgs[0].(map[string]any)
	if img["type"] != "image" || img["originalContentUrl"] != "https://e/a.png" {
		t.Fatalf("bad image message: %v", img)
	}

	// API actions.
	login, err := a.API([]byte(`{"action":"get_login_info"}`))
	if err != nil {
		t.Fatalf("get_login_info failed: %v", err)
	}
	li := login.(map[string]any)
	if li["user_id"] != "Ubot" || li["nickname"] != "MyBot" {
		t.Fatalf("bad login info: %v", li)
	}
	status, _ := a.API([]byte(`{"action":"get_status"}`))
	if status.(map[string]any)["online"] != true {
		t.Fatalf("bad status: %v", status)
	}
	if _, err := a.API([]byte(`{"action":"delete_msg","params":{"message_id":"m"}}`)); err == nil {
		t.Fatal("expected delete_msg unsupported error")
	}
	inst := a.Instances()
	if len(inst) != 1 || inst[0].Protocol != "line" || !inst[0].Online {
		t.Fatalf("bad instances: %+v", inst)
	}
	a.emitEvent(EventPayload{Adapter: "line", Text: "x"})
	if len(a.Poll()) != 1 {
		t.Fatal("poll did not drain")
	}
	if res := decodeMap(t, handleCall("adapter.poll", "")); res["host"] == nil {
		t.Fatalf("adapter.poll missing host: %v", res)
	}
}

func TestLineStartWebhookEndToEnd(t *testing.T) {
	// Pick a free local port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	a := newPluginAdapter()
	raw, _ := json.Marshal(map[string]any{"instances": []map[string]any{{
		"name": "l1", "channel_token": "tok", "channel_secret": "sec",
		"host": "127.0.0.1", "port": port, "path": "/line/webhook",
	}}})
	if err := a.Start(raw); err != nil {
		t.Fatalf("start: %v", err)
	}
	host := a.Poll()
	if len(host) != 1 || !strings.Contains(string(host[0].Payload), `"action":"bot_connected"`) {
		t.Fatalf("expected synchronous bot_connected, got %+v", host)
	}
	body := []byte(fmt.Sprintf(`{"destination":"Udest","events":[{"type":"message","mode":"active","timestamp":1700000000000,"replyToken":"rt-1","webhookEventId":"ev-1","source":{"type":"user","userId":"u-1"},"message":{"id":"m-1","type":"text","text":"hello"}}]}`))
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/line/webhook", port), strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Line-Signature", signLine("sec", body))
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("webhook request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("webhook status %d", resp.StatusCode)
	}
	deadline := time.Now().Add(2 * time.Second)
	var eventSeen bool
	for time.Now().Before(deadline) && !eventSeen {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "event" {
				ev, _ := p["event"].(map[string]any)
				if ev["text"] == "hello" && ev["message_id"] == "m-1" && ev["bot_id"] == "l1" {
					eventSeen = true
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !eventSeen {
		t.Fatal("webhook event not queued")
	}
	inst := a.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].URL == "" {
		t.Fatalf("bad instances: %+v", inst)
	}
	calls := a.Stop("test stop")
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "l1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing bot_disconnected: %+v", calls)
	}
}

func TestEmitQueueBounded(t *testing.T) {
	q := newEmitQueue()
	for i := 0; i < maxQueuedHostCalls+5; i++ {
		q.push("adapter.emit", map[string]any{"action": "log", "msg": "x"})
	}
	if q.size() != maxQueuedHostCalls {
		t.Fatalf("queue not bounded: %d", q.size())
	}
	if len(q.drain()) != maxQueuedHostCalls {
		t.Fatal("drain mismatch")
	}
}

func TestLinePostbackTemplateQuickReply(t *testing.T) {
	ev := lineEvent{
		Type:           "postback",
		Timestamp:      1700000000000,
		ReplyToken:     "rt-p",
		WebhookEventID: "we-p",
		Source:         lineSource{Type: "group", UserID: "u-1", GroupID: "g-1", GroupName: "G"},
		Postback:       &linePostback{Data: "menu=1&act=open", Params: map[string]any{"date": "2026-01-01"}},
	}
	p := convertLineEvent(ev, "linebot", 1800000000)
	if p == nil {
		t.Fatal("nil postback event")
	}
	if p.Kind != "notice" || p.NoticeType != "postback" || p.Type != "notice.postback" {
		t.Fatalf("bad postback kind: %+v", p)
	}
	if p.Text != "menu=1&act=open" || p.GroupID != "g-1" || p.UserID != "u-1" || p.MessageID != "we-p" {
		t.Fatalf("bad postback fields: %+v", p)
	}
	if !strings.Contains(p.RawMessage, `"date":"2026-01-01"`) {
		t.Fatalf("postback params not in raw: %q", p.RawMessage)
	}

	ev.Type = "message"
	ev.Message = &lineMessage{ID: "m-tpl", Type: "template", Title: "Pick one", AltText: "alt"}
	if p := convertLineEvent(ev, "linebot", 1); p == nil || p.Text != "Pick one" || p.MessageType != "group" {
		t.Fatalf("template event not parsed: %+v", p)
	}
	ev.Message = &lineMessage{
		ID: "m-qr", Type: "text", Text: "tap",
		QuickReply: &lineQuickReply{Items: []lineQuickReplyItem{
			{Type: "action", Action: &struct {
				Type        string `json:"type"`
				Label       string `json:"label"`
				Data        string `json:"data"`
				Text        string `json:"text"`
				DisplayText string `json:"displayText"`
				URI         string `json:"uri"`
			}{Type: "postback", Label: "Yes", Data: "answer=yes"}},
		}},
	}
	qr := convertLineEvent(ev, "linebot", 1)
	if qr == nil {
		t.Fatal("nil quick reply event")
	}
	foundQR := false
	for _, s := range qr.Message.Segments {
		if s.Type == "quick_reply" {
			foundQR = true
			if s.Data["count"] != "1" || !strings.Contains(s.Data["items"], "answer=yes") {
				t.Fatalf("bad quick_reply segment: %+v", s)
			}
		}
	}
	if !foundQR || qr.Text != "tap" {
		t.Fatalf("quick reply missing: %+v", qr.Message)
	}
}

func TestLineProfileMediaDownloadAndLongText(t *testing.T) {
	var profileCalls, contentCalls int
	var replyBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v2/bot/profile/"):
			profileCalls++
			_, _ = w.Write([]byte(`{"userId":"u-9","displayName":"Alice","pictureUrl":"https://p/a","statusMessage":"hi"}`))
		case r.URL.Path == "/v2/bot/message/m-img/content":
			contentCalls++
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGDATA"))
		case r.URL.Path == "/v2/bot/message/reply":
			raw, _ := io.ReadAll(r.Body)
			replyBody = nil
			_ = json.Unmarshal(raw, &replyBody)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mediaDir := t.TempDir()
	cfg := InstanceConfig{
		Name: "l1", ChannelToken: "tok", ChannelSecret: "sec",
		APIBaseURL: srv.URL, DataAPIBaseURL: srv.URL,
		DownloadMedia: true, MediaDir: mediaDir, MaxMediaBytes: 1 << 20, ProfileCacheTTL: 60,
	}
	normalizeInstance(&cfg, 0)
	c := newLineClient(cfg)
	var got []EventPayload
	c.onEvent = func(ev EventPayload) { got = append(got, ev) }

	body := []byte(`{"destination":"Udest","events":[{"type":"message","mode":"active","timestamp":1700000000000,"replyToken":"rt-1","webhookEventId":"ev-img","source":{"type":"user","userId":"u-9"},"message":{"id":"m-img","type":"image"}}]}`)
	req := httptest.NewRequest(http.MethodPost, "/line/webhook", strings.NewReader(string(body)))
	req.Header.Set("X-Line-Signature", signLine("sec", body))
	rr := httptest.NewRecorder()
	c.handleWebhook(rr, req)
	if rr.Code != 200 || len(got) != 1 {
		t.Fatalf("code=%d events=%d", rr.Code, len(got))
	}
	ev := got[0]
	if ev.Sender.Nickname != "Alice" || profileCalls != 1 {
		t.Fatalf("profile not filled: nick=%q calls=%d", ev.Sender.Nickname, profileCalls)
	}
	if contentCalls != 1 || ev.Message == nil || len(ev.Message.Segments) != 1 || ev.Message.Segments[0].Type != "image" {
		t.Fatalf("media not attached: contentCalls=%d segs=%+v", contentCalls, ev.Message)
	}
	att := ev.Message.Segments[0].Attach
	if att == nil || string(att.Data) != "PNGDATA" || att.Mime != "image/png" || att.Size != 7 {
		t.Fatalf("bad attachment: %+v", att)
	}
	if att.File == "" {
		t.Fatal("media not persisted")
	}
	saved, err := os.ReadFile(att.File)
	if err != nil || string(saved) != "PNGDATA" || !strings.HasPrefix(att.File, mediaDir) {
		t.Fatalf("bad persisted media path=%s err=%v data=%q", att.File, err, saved)
	}
	// Second event reuses cached profile.
	body2 := []byte(`{"destination":"Udest","events":[{"type":"message","mode":"active","timestamp":1700000000001,"webhookEventId":"ev-txt","source":{"type":"user","userId":"u-9"},"message":{"id":"m-txt","type":"text","text":"hello"}}]}`)
	req = httptest.NewRequest(http.MethodPost, "/line/webhook", strings.NewReader(string(body2)))
	req.Header.Set("X-Line-Signature", signLine("sec", body2))
	rr = httptest.NewRecorder()
	c.handleWebhook(rr, req)
	if len(got) != 2 || got[1].Sender.Nickname != "Alice" || profileCalls != 1 {
		t.Fatalf("profile cache miss: calls=%d nick=%q", profileCalls, got[1].Sender.Nickname)
	}

	// API actions: profile and content metadata/base64.
	a := newPluginAdapter()
	a.clients = []*lineClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true
	prof, err := a.API([]byte(`{"action":"get_profile","params":{"user_id":"u-9"}}`))
	if err != nil || prof.(map[string]any)["nickname"] != "Alice" {
		t.Fatalf("get_profile: %v err=%v", prof, err)
	}
	content, err := a.API([]byte(`{"action":"get_message_content","params":{"message_id":"m-img"}}`))
	if err != nil {
		t.Fatalf("get_message_content: %v", err)
	}
	cm := content.(map[string]any)
	if cm["mime"] != "image/png" || cm["size"] != 7 || cm["data"] != "UE5HREFUQQ==" || cm["saved_path"] == "" {
		t.Fatalf("bad content API: %v", cm)
	}

	// Long outbound text is split into multiple 5000-rune messages.
	long := strings.Repeat("a", 5001)
	if _, err := a.Send([]byte(`{"target":{"type":"private","user_id":"u-9"},"reply_token":"rt-x","message":"` + long + `"}`)); err != nil {
		t.Fatalf("long send: %v", err)
	}
	msgs, _ := replyBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 text chunks, got %d", len(msgs))
	}
	if len(msgs[0].(map[string]any)["text"].(string)) != 5000 || len(msgs[1].(map[string]any)["text"].(string)) != 1 {
		t.Fatalf("bad chunk sizes: %d/%d", len(msgs[0].(map[string]any)["text"].(string)), len(msgs[1].(map[string]any)["text"].(string)))
	}
}

func TestLineMediaLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("too-large-data"))
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "l1", ChannelToken: "tok", ChannelSecret: "sec", APIBaseURL: srv.URL, DataAPIBaseURL: srv.URL, MaxMediaBytes: 4}
	normalizeInstance(&cfg, 0)
	c := newLineClient(cfg)
	if _, _, err := c.getMessageContent("m-1"); err == nil {
		t.Fatal("expected max media error")
	}
}
