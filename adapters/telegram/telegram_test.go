package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTelegramFakeServer(t *testing.T) (*httptest.Server, *struct {
	mu       sync.Mutex
	requests []map[string]any
	paths    []string
}) {
	t.Helper()
	rec := &struct {
		mu       sync.Mutex
		requests []map[string]any
		paths    []string
	}{}
	const token = "123:test-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.paths = append(rec.paths, r.URL.Path)
		rec.mu.Unlock()
		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/bot"+token+"/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":999,"is_bot":true,"username":"mybot","first_name":"My Bot"}}`))
		case strings.HasSuffix(path, "/bot"+token+"/getUpdates"):
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			time.Sleep(20 * time.Millisecond)
		case strings.HasSuffix(path, "/bot"+token+"/getChatMember"):
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			_, _ = w.Write([]byte(`{"ok":true,"result":{"status":"administrator"}}`))
		case strings.HasSuffix(path, "/bot"+token+"/getFile"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"file-1","file_path":"photos/file_1.jpg"}}`))
		case strings.HasSuffix(path, "/bot"+token+"/sendMessage"):
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			rec.mu.Lock()
			rec.requests = append(rec.requests, req)
			rec.mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":101}}`))
		case strings.HasSuffix(path, "/bot"+token+"/sendPhoto"),
			strings.HasSuffix(path, "/bot"+token+"/sendDocument"),
			strings.HasSuffix(path, "/bot"+token+"/sendVoice"),
			strings.HasSuffix(path, "/bot"+token+"/sendVideo"),
			strings.HasSuffix(path, "/bot"+token+"/sendAnimation"):
			method := path[strings.LastIndex(path, "/")+1:]
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
				rec.mu.Lock()
				rec.requests = append(rec.requests, map[string]any{"multipart": true, "method": method})
				rec.mu.Unlock()
			} else {
				var req map[string]any
				_ = json.Unmarshal(body, &req)
				req["method"] = method
				rec.mu.Lock()
				rec.requests = append(rec.requests, req)
				rec.mu.Unlock()
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":102}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func telegramConfigForServer(srv *httptest.Server) map[string]any {
	return map[string]any{
		"instances": []map[string]any{{
			"name":                   "tg-main",
			"telegram_token":         "123:test-token",
			"telegram_api_base_url":  srv.URL + "/bot",
			"telegram_file_base_url": srv.URL + "/file/bot",
			"reconnect":              false,
		}},
	}
}

func TestRegisterAndValidate(t *testing.T) {
	resp := handleCall("plugin.register", "")
	var reg map[string]any
	if err := json.Unmarshal([]byte(resp), &reg); err != nil {
		t.Fatalf("register JSON: %v", err)
	}
	if reg["name"] != "telegram" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
		t.Fatalf("unexpected register: %v", reg)
	}
	perms, _ := reg["permissions"].([]any)
	found := false
	for _, p := range perms {
		if p == "network" {
			found = true
		}
	}
	if !found {
		t.Fatalf("network permission missing: %v", perms)
	}
	if _, ok := reg["schema"].(map[string]any); !ok {
		t.Fatalf("schema missing: %v", reg)
	}

	if out := handleCall("adapter.validate", `{"instances":[{"telegram_token":"123:abc"}]}`); !strings.Contains(out, `"ok":true`) {
		t.Fatalf("valid config rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{}]}`); !strings.Contains(out, "telegram_token is required") {
		t.Fatalf("missing token not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"telegram_token":"x","telegram_api_base_url":"ftp://bad"}]}`); !strings.Contains(out, "valid http") {
		t.Fatalf("bad api base not rejected: %s", out)
	}
	if out := handleCall("adapter.validate", `{"instances":[{"name":"a","telegram_token":"x"},{"name":"a","telegram_token":"y"}]}`); !strings.Contains(out, "duplicates") {
		t.Fatalf("duplicate name not rejected: %s", out)
	}
	// alias keys and wrapped config
	cfgs, err := parseConfigPayload(`{"config":{"instances":[{"bot_token":"t","api_base":"http://127.0.0.1:1/bot"}]}}`)
	if err != nil || len(cfgs) != 1 {
		t.Fatalf("alias parse failed: %v %v", cfgs, err)
	}
	if cfgs[0].TelegramToken != "t" || cfgs[0].Name != "telegram" || cfgs[0].APIBase != "http://127.0.0.1:1/bot" {
		t.Fatalf("unexpected normalized config: %+v", cfgs[0])
	}
}

func TestConvertMessage(t *testing.T) {
	srv, _ := newTelegramFakeServer(t)
	ss := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getChatMember"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"status":"administrator"}}`))
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"file-1","file_path":"photos/file_1.jpg"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ss.Close()
	_ = srv
	cfg := InstanceConfig{
		Name:          "tg",
		TelegramToken: "123:test-token",
		APIBase:       ss.URL + "/bot",
		FileBase:      ss.URL + "/file/bot",
	}
	a := newPluginAdapter()
	conn := &telegramConn{cfg: cfg, a: a, client: http.DefaultClient, roleCache: map[string]roleCacheEntry{}, botID: "999", username: "mybot"}
	msg := &tgMessage{
		MessageID: 42,
		Date:      1700000000,
		Chat:      tgChat{ID: -100123, Type: "supergroup", Title: "Test Group"},
		From:      &tgUser{ID: 7, FirstName: "Alice", LastName: "W", Username: "alice"},
		Text:      "hi @mybot and @bob",
		Entities: []tgEntity{
			{Type: "mention", Offset: 3, Length: 6},
			{Type: "mention", Offset: 14, Length: 4},
		},
		Photo:          []tgPhotoSize{{FileID: "file-1", Width: 100, Height: 100}},
		ReplyToMessage: &tgMessage{MessageID: 41, From: &tgUser{ID: 8, Username: "carol"}},
	}
	ev := conn.convertMessage(context.Background(), msg)
	if ev == nil {
		t.Fatal("event is nil")
	}
	if ev.Adapter != "telegram" || ev.BotID != "999" || ev.Kind != "message" || ev.Type != "message.group" {
		t.Fatalf("bad base fields: %+v", ev)
	}
	if ev.MessageType != "group" || ev.GroupID != "-100123" || ev.GroupName != "Test Group" {
		t.Fatalf("bad group fields: %+v", ev)
	}
	if ev.UserID != "7" || ev.MessageID != "42" || ev.Time != 1700000000 {
		t.Fatalf("bad ids/time: %+v", ev)
	}
	if ev.Sender.UserID != "7" || ev.Sender.Nickname != "alice" || ev.Sender.Card != "Alice W" || ev.Sender.Role != "admin" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	if !ev.IsToMe || len(ev.At) != 2 || ev.At[0] != "999" || ev.At[1] != "bob" {
		t.Fatalf("bad at: %+v toMe=%v", ev.At, ev.IsToMe)
	}
	if ev.QuoteID != "41" || ev.Text == "" {
		t.Fatalf("bad quote/text: %+v", ev)
	}
	var types []string
	for _, s := range ev.Message.Segments {
		types = append(types, s.Type)
	}
	joined := strings.Join(types, ",")
	if joined != "reply,text,at,text,at,image" {
		t.Fatalf("unexpected segment order: %s", joined)
	}
	img := ev.Message.Segments[len(ev.Message.Segments)-1]
	if img.Attach == nil || img.Attach.URL != ss.URL+"/file/bot123:test-token/photos/file_1.jpg" {
		t.Fatalf("image not resolved: %+v", img)
	}

	// self message filtered
	selfMsg := *msg
	selfMsg.From = &tgUser{ID: 999, IsBot: true, Username: "mybot"}
	if got := conn.convertMessage(context.Background(), &selfMsg); got != nil {
		t.Fatalf("self message was not filtered: %+v", got)
	}

	// private chat
	priv := &tgMessage{MessageID: 5, Date: 1700000001, Chat: tgChat{ID: 7, Type: "private"}, From: &tgUser{ID: 7, Username: "alice"}, Text: "hello"}
	pev := conn.convertMessage(context.Background(), priv)
	if pev == nil || pev.MessageType != "private" || pev.GroupID != "" || pev.Type != "message.private" || pev.Sender.Role != "" {
		t.Fatalf("bad private event: %+v", pev)
	}
}

func TestSendConstructsRequests(t *testing.T) {
	srv, rec := newTelegramFakeServer(t)
	cfg := InstanceConfig{
		Name:          "tg",
		TelegramToken: "123:test-token",
		APIBase:       srv.URL + "/bot",
		FileBase:      srv.URL + "/file/bot",
	}
	a := newPluginAdapter()
	conn := &telegramConn{cfg: cfg, a: a, client: srv.Client(), roleCache: map[string]roleCacheEntry{}, botID: "999"}
	msg, err := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"reply","data":{"id":"41"}},
		{"type":"text","data":{"text":"hello "}},
		{"type":"at","data":{"qq":"123","name":"alice"}},
		{"type":"image","data":{"url":"https://example.com/a.jpg"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	sent, err := conn.send(context.Background(), MessageTarget{Type: "group", GroupID: "-100123"}, msg)
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID != "102" {
		t.Fatalf("unexpected message id: %+v", sent)
	}
	rec.mu.Lock()
	if len(rec.requests) != 2 {
		rec.mu.Unlock()
		t.Fatalf("expected 2 requests, got %d %v", len(rec.requests), rec.requests)
	}
	first := rec.requests[0]
	if first["chat_id"] != "-100123" || first["text"] != "hello @alice" {
		rec.mu.Unlock()
		t.Fatalf("bad sendMessage body: %v", first)
	}
	rp, _ := first["reply_parameters"].(map[string]any)
	if rp == nil || rp["message_id"] != float64(41) {
		rec.mu.Unlock()
		t.Fatalf("reply_parameters missing: %v", first)
	}
	second := rec.requests[1]
	if second["photo"] != "https://example.com/a.jpg" || second["chat_id"] != "-100123" {
		rec.mu.Unlock()
		t.Fatalf("bad sendPhoto body: %v", second)
	}
	rec.mu.Unlock()

	// multipart bytes upload
	msg2, _ := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"image","data":{},"attachment":{"data":"aGVsbG8=","name":"a.txt","mime":"image/png"}}]}`))
	sent, err = conn.send(context.Background(), MessageTarget{Type: "private", UserID: "7"}, msg2)
	if err != nil || sent.MessageID != "102" {
		t.Fatalf("multipart send failed: %v %+v", err, sent)
	}
}

func TestQueuePollAndAPI(t *testing.T) {
	a := newPluginAdapter()
	if out := handleCall("adapter.poll", ""); !strings.Contains(out, `"host":[]`) {
		t.Fatalf("poll should return empty host array: %s", out)
	}
	a.emitLog("hello")
	calls := a.Poll()
	if len(calls) != 1 || calls[0].Method != "adapter.emit" {
		t.Fatalf("unexpected poll calls: %+v", calls)
	}
	var payload map[string]any
	_ = json.Unmarshal(calls[0].Payload, &payload)
	if payload["action"] != "log" || payload["msg"] != "hello" {
		t.Fatalf("unexpected log payload: %v", payload)
	}
	if len(a.Poll()) != 0 {
		t.Fatal("queue should be drained")
	}
	a.emitEvent(&EventPayload{MessageType: "private", UserID: "7", Text: "hi"})
	calls = a.Poll()
	var evPayload map[string]any
	_ = json.Unmarshal(calls[0].Payload, &evPayload)
	ev, _ := evPayload["event"].(map[string]any)
	if evPayload["action"] != "event" || ev["adapter"] != "telegram" || ev["type"] != "message.private" {
		t.Fatalf("unexpected event payload: %v", evPayload)
	}

	conn := &telegramConn{cfg: InstanceConfig{Name: "tg", APIBase: defaultTelegramBase}, a: a, online: true, botID: "999", nickname: "mybot"}
	a.mu.Lock()
	a.conns = []*managedConn{{cfg: conn.cfg, conn: conn}}
	a.mu.Unlock()
	res, err := a.API([]byte(`{"bot_id":"999","action":"get_login_info"}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["online"] != true || m["bot_id"] != "999" || m["nickname"] != "mybot" {
		t.Fatalf("bad api result: %v", m)
	}
	if _, err := a.API([]byte(`{"action":"send_sticker"}`)); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unknown action should be not supported: %v", err)
	}
	if _, err := conn.api(context.Background(), "x", nil); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("conn unknown action should be not supported: %v", err)
	}
}

func TestStartStopLifecycle(t *testing.T) {
	srv, _ := newTelegramFakeServer(t)
	a := newPluginAdapter()
	payload, _ := json.Marshal(telegramConfigForServer(srv))
	if err := a.Start(payload); err != nil {
		t.Fatalf("start failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var connected BotEmitted
	for time.Now().Before(deadline) {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "bot_connected" {
				connected = BotEmitted{BotID: toStr(p["bot_id"]), Nickname: toStr(p["nickname"])}
			}
		}
		if connected.BotID != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if connected.BotID != "999" || connected.Nickname != "mybot" {
		t.Fatalf("bot_connected not emitted: %+v", connected)
	}
	inst := a.Instances()
	if len(inst) != 1 || inst[0].Name != "tg-main" || !inst[0].Online || inst[0].Uin != 999 {
		t.Fatalf("bad instances: %+v", inst)
	}
	if err := a.Start(payload); err == nil {
		t.Fatal("starting twice should fail")
	}
	calls := a.Stop("test stop")
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "999" {
			found = true
		}
	}
	if !found {
		t.Fatalf("bot_disconnected not returned from stop: %+v", calls)
	}
	if len(a.Instances()) != 0 {
		t.Fatal("instances should be empty after stop")
	}
}

type BotEmitted struct {
	BotID    string
	Nickname string
}

func TestTelegramWebhookHandler(t *testing.T) {
	cfg := InstanceConfig{
		Name:               "tg",
		TelegramToken:      "123:test-token",
		APIBase:            "http://127.0.0.1:1/bot",
		FileBase:           "http://127.0.0.1:1/file/bot",
		WebhookEnable:      boolPtr(true),
		WebhookPath:        "/telegram/webhook",
		WebhookSecretToken: "s3cr3t",
	}
	a := newPluginAdapter()
	conn := &telegramConn{cfg: cfg, a: a, client: http.DefaultClient, roleCache: map[string]roleCacheEntry{}, botID: "999", username: "mybot"}

	update := `{"update_id":7,"message":{"message_id":5,"date":1700000000,"chat":{"id":7,"type":"private"},"from":{"id":7,"username":"alice"},"text":"webhook hello"}}`
	req := httptest.NewRequest(http.MethodPost, cfg.WebhookPath, strings.NewReader(update))
	rec := httptest.NewRecorder()
	conn.handleWebhookHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing secret should be 401, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, cfg.WebhookPath, strings.NewReader(update))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "s3cr3t")
	rec = httptest.NewRecorder()
	conn.handleWebhookHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid webhook failed: %d %s", rec.Code, rec.Body.String())
	}
	calls := a.Poll()
	if len(calls) != 1 {
		t.Fatalf("expected 1 event, got %d", len(calls))
	}
	var p map[string]any
	_ = json.Unmarshal(calls[0].Payload, &p)
	ev := asMap(p["event"])
	if toStr(ev["text"]) != "webhook hello" || toStr(ev["message_id"]) != "5" {
		t.Fatalf("bad webhook event: %v", ev)
	}

	// oversized body rejected
	big := bytes.Repeat([]byte("x"), tgWebhookMaxBody+10)
	req = httptest.NewRequest(http.MethodPost, cfg.WebhookPath, bytes.NewReader(big))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "s3cr3t")
	rec = httptest.NewRecorder()
	conn.handleWebhookHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body should be 413, got %d", rec.Code)
	}

	// GET rejected
	req = httptest.NewRequest(http.MethodGet, cfg.WebhookPath, nil)
	rec = httptest.NewRecorder()
	conn.handleWebhookHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET should be 405, got %d", rec.Code)
	}

	// callback_query routed through webhook update
	a.Poll()
	cb := `{"update_id":9,"callback_query":{"id":"cb1","from":{"id":7,"username":"alice"},"message":{"message_id":55,"date":1700000001,"chat":{"id":-100,"type":"supergroup","title":"G"}},"data":"btn:ok"}}`
	req = httptest.NewRequest(http.MethodPost, cfg.WebhookPath, strings.NewReader(cb))
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", "s3cr3t")
	rec = httptest.NewRecorder()
	conn.handleWebhookHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback webhook failed: %d", rec.Code)
	}
	calls = a.Poll()
	if len(calls) != 1 {
		t.Fatalf("expected callback event, got %d", len(calls))
	}
	p = nil
	_ = json.Unmarshal(calls[0].Payload, &p)
	ev = asMap(p["event"])
	if toStr(ev["kind"]) != "notice" || toStr(ev["notice_type"]) != "callback_query" || toStr(ev["comment"]) != "btn:ok" || toStr(ev["message_id"]) != "55" {
		t.Fatalf("bad callback event: %v", ev)
	}

	// validation
	if err := validateInstance(InstanceConfig{Name: "x", TelegramToken: "t", APIBase: defaultTelegramBase, FileBase: defaultTelegramFile, WebhookEnable: boolPtr(true), WebhookPort: 70000, WebhookHost: "127.0.0.1", WebhookPath: "/x", TextFormat: "plain"}, 0, map[string]int{}); err == nil || !strings.Contains(err.Error(), "webhook_port") {
		t.Fatalf("bad webhook port should fail: %v", err)
	}
}

func TestTelegramMediaAndMarkdownV2(t *testing.T) {
	cfg := InstanceConfig{Name: "tg", TelegramToken: "123:test-token", APIBase: "http://127.0.0.1:1/bot", FileBase: "http://127.0.0.1:1/file/bot", TextFormat: "markdownv2"}
	srv, rec := newTelegramFakeServer(t)
	cfg.APIBase = srv.URL + "/bot"
	cfg.FileBase = srv.URL + "/file/bot"
	a := newPluginAdapter()
	conn := &telegramConn{cfg: cfg, a: a, client: srv.Client(), roleCache: map[string]roleCacheEntry{}, botID: "999", username: "mybot"}

	msg := &tgMessage{
		MessageID: 88, Date: 1700000010,
		Chat:      tgChat{ID: 7, Type: "private"},
		From:      &tgUser{ID: 7, Username: "alice"},
		Document:  &tgFile{FileID: "doc1", FileName: "report.pdf", MimeType: "application/pdf", FileSize: 123},
		Voice:     &tgFile{FileID: "v1", MimeType: "audio/ogg", Duration: 4},
		Video:     &tgFile{FileID: "vid1", FileName: "clip.mp4", MimeType: "video/mp4", Width: 640, Height: 480},
		Animation: &tgFile{FileID: "gif1", FileName: "a.gif", MimeType: "image/gif"},
	}
	ev := conn.convertMessage(context.Background(), msg)
	if ev == nil {
		t.Fatal("nil event")
	}
	var segTypes []string
	for _, s := range ev.Message.Segments {
		segTypes = append(segTypes, s.Type)
	}
	if strings.Join(segTypes, ",") != "file,record,video,animation" {
		t.Fatalf("unexpected media segments: %v", segTypes)
	}
	doc := ev.Message.Segments[0]
	if doc.Data["name"] != "report.pdf" || doc.Data["mime"] != "application/pdf" || doc.Data["url"] == "" || doc.Attach == nil || doc.Attach.Size != 123 {
		t.Fatalf("bad document segment: %+v", doc)
	}
	if ev.RawMessage != "[attachment]" {
		t.Fatalf("raw message fallback = %q", ev.RawMessage)
	}

	// outbound markdownv2 escaping and file/voice/video media sends
	out, err := parseOutgoingMessage(json.RawMessage(`{"segments":[
		{"type":"text","data":{"text":"hello.world! (x)"}},
		{"type":"file","data":{"url":"https://example.com/a.pdf","name":"a.pdf"}},
		{"type":"record","data":{},"attachment":{"data":"T0dH","name":"v.ogg","mime":"audio/ogg"}},
		{"type":"video","data":{"file":"file-video"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	sent, err := conn.send(context.Background(), MessageTarget{Type: "private", UserID: "7"}, out)
	if err != nil || sent.MessageID == "" {
		t.Fatalf("send failed: %v %+v", err, sent)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.requests) < 4 {
		t.Fatalf("expected 4 requests, got %d %v", len(rec.requests), rec.requests)
	}
	first := rec.requests[0]
	if first["parse_mode"] != "MarkdownV2" || first["text"] != `hello\.world\! \(x\)` {
		t.Fatalf("bad markdownv2 message: %v", first)
	}
	if rec.requests[1]["method"] != "sendDocument" || rec.requests[1]["document"] != "https://example.com/a.pdf" {
		t.Fatalf("bad document send: %v", rec.requests[1])
	}
	if rec.requests[2]["method"] != "sendVoice" || rec.requests[2]["multipart"] != true {
		t.Fatalf("bad voice send: %v", rec.requests[2])
	}
	if rec.requests[3]["method"] != "sendVideo" || rec.requests[3]["video"] != "file-video" {
		t.Fatalf("bad video send: %v", rec.requests[3])
	}
}

func boolPtr(v bool) *bool { return &v }
