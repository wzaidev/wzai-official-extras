package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const testKeyPlain = "0123456789abcdef0123456789abcdef"

func testKeyStr(t *testing.T) string {
	t.Helper()
	return strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(testKeyPlain)), "=")
}

func webhookConfig(t *testing.T) InstanceConfig {
	t.Helper()
	return InstanceConfig{
		Name:           "ai-main",
		ConnectionMode: "webhook",
		Token:          "callback-token",
		EncodingAESKey: Str(testKeyStr(t)),
		Port:           18649,
		CallbackHost:   "127.0.0.1",
		WebhookPath:    "/webhook/wecom-ai-bot",
	}
}

func TestParseConfigAndValidation(t *testing.T) {
	key := testKeyStr(t)
	payload := fmt.Sprintf(`{"instances":[{
		"name":"ai-main",
		"connection_mode":"long_connection",
		"wecomaibot_ws_bot_id":"bot-1",
		"long_connection_secret":"sec-1",
		"wecomaibot_ws_url":"wss://openws.work.weixin.qq.com",
		"wecomaibot_heartbeat_interval":"15",
		"port":"18649",
		"msg_push_webhook_url":"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=abc"
	}]}`)
	cfgs, err := parseConfigPayload(payload)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfgs) != 1 || cfgs[0].WSBotID != "bot-1" || cfgs[0].WSSecret != "sec-1" || cfgs[0].heartbeatInterval() != 15 {
		t.Fatalf("bad config: %+v", cfgs)
	}

	// webhook mode aliases and defaults
	payload = fmt.Sprintf(`{"instances":[{"name":"web","wecomaibot_token":"t","wecomaibot_encoding_aes_key":%q,"callback_server_host":"127.0.0.1","port":18650}]}`, key)
	cfgs, err = parseConfigPayload(payload)
	if err != nil {
		t.Fatalf("webhook parse: %v", err)
	}
	if cfgs[0].ConnectionMode != "webhook" || cfgs[0].Token != "t" || cfgs[0].webhookPath() != "/webhook/wecom-ai-bot" || cfgs[0].WSURL != "" {
		t.Fatalf("webhook config wrong: %+v", cfgs[0])
	}

	base := func() map[string]any {
		return map[string]any{
			"name": "ai", "connection_mode": "long_connection",
			"ws_bot_id": "bot", "ws_secret": "sec", "port": 18649,
		}
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing name", func(m map[string]any) { delete(m, "name") }},
		{"missing ws bot", func(m map[string]any) { delete(m, "ws_bot_id") }},
		{"missing ws secret", func(m map[string]any) { delete(m, "ws_secret") }},
		{"bad mode", func(m map[string]any) { m["connection_mode"] = "http" }},
		{"bad ws url", func(m map[string]any) { m["ws_url"] = "http://example.com" }},
		{"bad heartbeat", func(m map[string]any) { m["heartbeat_interval"] = 2 }},
		{"bad webhook url", func(m map[string]any) { m["msg_push_webhook_url"] = "https://qyapi.weixin.qq.com/webhook/send" }},
		{"only use without url", func(m map[string]any) { m["only_use_webhook_url_to_send"] = true }},
		{"bad port", func(m map[string]any) { m["port"] = 0xfffff }},
	}
	for _, tc := range cases {
		m := base()
		tc.mutate(m)
		raw, _ := json.Marshal(map[string]any{"instances": []any{m}})
		if _, err := parseConfigPayload(string(raw)); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
	// webhook mode requires token and key
	raw, _ := json.Marshal(map[string]any{"instances": []any{map[string]any{"name": "w", "connection_mode": "webhook", "port": 18649}}})
	if _, err := parseConfigPayload(string(raw)); err == nil {
		t.Errorf("missing webhook token/key should fail")
	}
	raw, _ = json.Marshal(map[string]any{"instances": []any{map[string]any{"name": "w", "connection_mode": "webhook", "port": 18649, "token": "t", "encoding_aes_key": "bad"}}})
	if _, err := parseConfigPayload(string(raw)); err == nil {
		t.Errorf("bad encoding key should fail")
	}
	// duplicates
	raw, _ = json.Marshal(map[string]any{"instances": []any{base(), base()}})
	if _, err := parseConfigPayload(string(raw)); err == nil {
		t.Errorf("duplicate names should fail")
	}
}

func TestAICryptoRoundTrip(t *testing.T) {
	key, err := decodeAESKey(testKeyStr(t))
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"msgtype":"text","text":{"content":"hi 世界"}}`)
	enc, sig, err := encryptAIEnvelope(plain, "tok", "1700000000", "n1", key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decryptAIEnvelope(enc, "tok", "1700000000", "n1", sig, key)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Fatalf("plain mismatch: %q", got)
	}
	if _, err := decryptAIEnvelope(enc, "tok", "1700000000", "n1", "badsig", key); err == nil {
		t.Error("bad signature accepted")
	}
}

func TestConvertAIEvent(t *testing.T) {
	now := time.Unix(1700000000, 0)
	body := map[string]any{
		"msgid":       "m1",
		"create_time": float64(1700000123),
		"msgtype":     "text",
		"text":        map[string]any{"content": "@bot hello"},
		"from":        map[string]any{"userid": "u1"},
		"chattype":    "single",
	}
	ev := convertAIEvent(body, "ai-main", "bot", now)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "wecom_ai_bot" || ev.BotID != "ai-main" || ev.MessageType != "private" ||
		ev.UserID != "u1" || ev.Text != "hello" || ev.MessageID != "m1" || ev.Time != 1700000123 {
		t.Fatalf("bad event: %+v", ev)
	}
	if len(ev.Message.Segments) != 2 || ev.Message.Segments[0].Type != "at" || ev.Message.Segments[1].Type != "text" {
		t.Fatalf("bad segments: %+v", ev.Message.Segments)
	}
	// group message
	body["chattype"] = "group"
	body["chatid"] = "g1"
	ev = convertAIEvent(body, "ai-main", "", now)
	if ev == nil || ev.MessageType != "group" || ev.GroupID != "g1" || ev.Type != "message.group" {
		t.Fatalf("bad group event: %+v", ev)
	}
	// image
	ev = convertAIEvent(map[string]any{
		"msgid": "m2", "msgtype": "image", "image": map[string]any{"url": "https://example.com/a.jpg", "aeskey": "k"},
		"from": map[string]any{"userid": "u2"}, "chattype": "single",
	}, "ai-main", "", now)
	if ev == nil || ev.Message.Segments[0].Type != "image" || ev.Message.Segments[0].Data["url"] != "https://example.com/a.jpg" || ev.Text != "[图片]" {
		t.Fatalf("bad image event: %+v", ev)
	}
	// mixed
	ev = convertAIEvent(map[string]any{
		"msgid": "m3", "msgtype": "mixed",
		"mixed": map[string]any{"msg_item": []any{
			map[string]any{"msgtype": "text", "text": map[string]any{"content": "part1"}},
			map[string]any{"msgtype": "image", "image": map[string]any{"url": "https://example.com/b.jpg"}},
		}},
		"from": map[string]any{"userid": "u2"}, "chattype": "single",
	}, "ai-main", "", now)
	if ev == nil || ev.Text != "part1" || len(ev.Message.Segments) != 2 || ev.Message.Segments[1].Type != "image" {
		t.Fatalf("bad mixed event: %+v", ev)
	}
	// self filtered
	if ev := convertAIEvent(body, "u1", "", now); ev != nil {
		t.Fatalf("self message should be dropped: %+v", ev)
	}
	// event callback
	ev = convertAIEvent(map[string]any{
		"msgid": "m4", "msgtype": "event",
		"event": map[string]any{"eventtype": "enter_chat"},
		"from":  map[string]any{"userid": "u3"}, "chattype": "single",
	}, "ai-main", "", now)
	if ev == nil || ev.Text != "[enter_chat事件]" {
		t.Fatalf("bad event payload: %+v", ev)
	}
}

func TestWebhookVerifyCallback(t *testing.T) {
	cfg := webhookConfig(t)
	adapter := newPluginAdapter()
	rt, err := newAIRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rt)
	defer srv.Close()

	key, _ := decodeAESKey(cfg.EncodingAESKey.String())
	ts, nonce := "1700000000", "n1"
	echoEnc, echoSig, err := encryptAIEnvelope([]byte("echo-ok"), cfg.Token.String(), ts, nonce, key)
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"msg_signature": {echoSig}, "timestamp": {ts}, "nonce": {nonce}, "echostr": {echoEnc}}
	resp, err := http.Get(srv.URL + "/?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	bodyRead, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(bodyRead) != "echo-ok" {
		t.Fatalf("verify failed: %d %q", resp.StatusCode, bodyRead)
	}

	plain := `{"msgid":"m100","create_time":1700000001,"msgtype":"text","text":{"content":"hello"},"from":{"userid":"u1"},"chattype":"single"}`
	enc, sig, err := encryptAIEnvelope([]byte(plain), cfg.Token.String(), ts, nonce, key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, _ := json.Marshal(map[string]any{"encrypt": enc})
	q = url.Values{"msg_signature": {sig}, "timestamp": {ts}, "nonce": {nonce}}
	resp, err = http.Post(srv.URL+"/?"+q.Encode(), "application/json", strings.NewReader(string(envelope)))
	if err != nil {
		t.Fatal(err)
	}
	bodyRead, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(bodyRead) != "success" {
		t.Fatalf("callback failed: %d %q", resp.StatusCode, bodyRead)
	}
	calls := adapter.Poll()
	if len(calls) != 1 {
		t.Fatalf("want 1 event, got %d", len(calls))
	}
	var payload struct {
		Action string       `json:"action"`
		Event  EventPayload `json:"event"`
	}
	_ = json.Unmarshal(calls[0].Payload, &payload)
	if payload.Action != "event" || payload.Event.Text != "hello" || payload.Event.UserID != "u1" {
		t.Fatalf("bad event: %+v", payload)
	}
	// duplicate ignored
	resp, _ = http.Post(srv.URL+"/?"+q.Encode(), "application/json", strings.NewReader(string(envelope)))
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if calls := adapter.Poll(); len(calls) != 0 {
		t.Fatalf("duplicate emitted %d", len(calls))
	}
	// bad signature
	resp, _ = http.Post(srv.URL+"/?msg_signature=bad&timestamp="+ts+"&nonce="+nonce, "application/json", strings.NewReader(string(envelope)))
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("bad signature status %d", resp.StatusCode)
	}
}

func TestLongConnectionSubscribeEventAndReply(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	subscribeCh := make(chan map[string]any, 1)
	respondCh := make(chan map[string]any, 1)
	var writeMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		frame, _ := decodeFrame(data)
		subscribeCh <- frame
		writeMu.Lock()
		_ = conn.WriteJSON(map[string]any{"errcode": 0, "errmsg": "ok"})
		_ = conn.WriteJSON(map[string]any{
			"cmd":     "aibot_msg_callback",
			"headers": map[string]any{"req_id": "cb-req-1"},
			"body": map[string]any{
				"msgid":       "m1",
				"create_time": 1700000000,
				"msgtype":     "text",
				"text":        map[string]any{"content": "hi"},
				"from":        map[string]any{"userid": "u1"},
				"chattype":    "single",
			},
		})
		writeMu.Unlock()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			frame, _ := decodeFrame(data)
			cmd := getStr(frame, "cmd")
			headers := asMap(frame["headers"])
			reqID := getStr(headers, "req_id")
			if cmd == "aibot_respond_msg" {
				respondCh <- frame
			}
			writeMu.Lock()
			_ = conn.WriteJSON(map[string]any{"errcode": 0, "errmsg": "ok", "headers": map[string]any{"req_id": reqID}})
			writeMu.Unlock()
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	cfg := InstanceConfig{
		Name:                    "ai-long",
		ConnectionMode:          "long_connection",
		WSBotID:                 "bot-1",
		WSSecret:                "secret-1",
		WSURL:                   Str(wsURL),
		Port:                    18649,
		HeartbeatInterval:       30,
		ReconnectIntervalSecond: 1,
	}
	reconnectFalse := false
	cfg.Reconnect = &reconnectFalse
	payload, _ := json.Marshal(map[string]any{"instances": []InstanceConfig{cfg}})
	adapter := newPluginAdapter()
	if err := adapter.Start(payload); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer adapter.Stop("test done")

	select {
	case sub := <-subscribeCh:
		if getStr(sub, "cmd") != "aibot_subscribe" {
			t.Fatalf("bad subscribe frame: %+v", sub)
		}
		body := asMap(sub["body"])
		if getStr(body, "bot_id") != "bot-1" || getStr(body, "secret") != "secret-1" {
			t.Fatalf("bad subscribe body: %+v", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subscribe frame timeout")
	}

	// collect queued bot_connected + event
	var gotConnected, gotEvent bool
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (!gotConnected || !gotEvent) {
		for _, c := range adapter.Poll() {
			var p struct {
				Action string       `json:"action"`
				BotID  string       `json:"bot_id"`
				Event  EventPayload `json:"event"`
			}
			_ = json.Unmarshal(c.Payload, &p)
			if p.Action == "bot_connected" && p.BotID == "ai-long" {
				gotConnected = true
			}
			if p.Action == "event" && p.Event.Text == "hi" && p.Event.UserID == "u1" && p.Event.BotID == "ai-long" {
				gotEvent = true
			}
		}
		if !gotConnected || !gotEvent {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !gotConnected || !gotEvent {
		t.Fatalf("connected=%v event=%v", gotConnected, gotEvent)
	}

	// Send should use the pending callback request id.
	sendPayload, _ := json.Marshal(map[string]any{
		"bot_id":  "ai-long",
		"target":  map[string]any{"type": "private", "user_id": "u1"},
		"message": map[string]any{"segments": []any{map[string]any{"type": "text", "data": map[string]any{"text": "reply-text"}}}},
	})
	sent, err := adapter.Send(sendPayload)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if sent == nil || sent.MessageID == "" {
		t.Fatalf("bad sent: %+v", sent)
	}
	select {
	case frame := <-respondCh:
		if getStr(frame, "cmd") != "aibot_respond_msg" {
			t.Fatalf("bad cmd: %+v", frame)
		}
		headers := asMap(frame["headers"])
		if getStr(headers, "req_id") != "cb-req-1" {
			t.Fatalf("reply req_id = %q", getStr(headers, "req_id"))
		}
		body := asMap(frame["body"])
		stream := asMap(body["stream"])
		if getStr(body, "msgtype") != "stream" || getStr(stream, "content") != "reply-text" || stream["finish"] != true {
			t.Fatalf("bad reply body: %+v", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("respond frame timeout")
	}
}

func TestSendViaWebhookURL(t *testing.T) {
	var gotBody map[string]any
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer srv.Close()

	cfg := InstanceConfig{
		Name:              "ai-webhook-send",
		ConnectionMode:    "long_connection",
		WSBotID:           "bot-1",
		WSSecret:          "secret-1",
		WSURL:             Str("wss://openws.work.weixin.qq.com"),
		Port:              18649,
		HeartbeatInterval: 30,
		MsgPushWebhookURL: Str(srv.URL + "/cgi-bin/webhook/send?key=testkey"),
		BotName:           "",
	}
	rt, err := newAIRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	sent, err := rt.send(MessageTarget{Type: "private", UserID: "u1"}, &Message{
		Segments: []Segment{{Type: "text", Data: map[string]string{"text": "hello webhook"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID == "" {
		t.Fatal("empty message id")
	}
	if gotQuery.Get("key") != "testkey" {
		t.Fatalf("query = %+v", gotQuery)
	}
	if gotBody["msgtype"] != "markdown_v2" {
		t.Fatalf("body = %+v", gotBody)
	}
	md := gotBody["markdown_v2"].(map[string]any)
	if md["content"] != "hello webhook" {
		t.Fatalf("content = %+v", md)
	}

	// image via webhook uses base64 + md5
	srvImg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["msgtype"] != "image" {
			t.Errorf("image payload type = %+v", body)
		}
		img := body["image"].(map[string]any)
		if img["base64"] == "" || img["md5"] == "" {
			t.Errorf("missing image fields: %+v", img)
		}
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer srvImg.Close()
	cfg.MsgPushWebhookURL = Str(srvImg.URL + "/send?key=k")
	rt2, _ := newAIRuntime(cfg, newPluginAdapter())
	rt2.mu.Lock()
	rt2.online = true
	rt2.mu.Unlock()
	if _, err := rt2.send(MessageTarget{Type: "private", UserID: "u1"}, &Message{
		Segments: []Segment{{Type: "image", Attach: &Attachment{Data: []byte("imgbytes"), Name: "a.png"}}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestQueuePollDrain(t *testing.T) {
	q := newEmitQueue()
	if got := q.drain(); len(got) != 0 || got == nil {
		t.Fatalf("empty drain = %#v", got)
	}
	q.push("adapter.emit", map[string]any{"action": "log", "msg": "one"})
	q.push("adapter.emit", map[string]any{"action": "log", "msg": "two"})
	if q.size() != 2 {
		t.Fatalf("size = %d", q.size())
	}
	got := q.drain()
	if len(got) != 2 || got[0].Method != "adapter.emit" || got[0].ID == got[1].ID {
		t.Fatalf("drain = %+v", got)
	}
	if len(q.drain()) != 0 {
		t.Fatal("queue not emptied")
	}
}
