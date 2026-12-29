package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const testKeyPlain = "0123456789abcdef0123456789abcdef"

func testKeyStr(t *testing.T) string {
	t.Helper()
	return strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(testKeyPlain)), "=")
}

func validOfficialConfig(t *testing.T, port int) InstanceConfig {
	t.Helper()
	return InstanceConfig{
		Name:           "wxoa-main",
		AppID:          "wx1234567890abcdef",
		AppSecret:      "app-secret-value",
		Token:          "callback-token",
		EncodingAESKey: Str(testKeyStr(t)),
		Port:           IntVal(port),
		CallbackHost:   "127.0.0.1",
		WebhookPath:    "/callback/command",
		APIBaseURL:     defaultAPIBaseURL,
		ActiveSendMode: true,
	}
}

func TestParseConfigAliasesAndValidation(t *testing.T) {
	key := testKeyStr(t)
	payload := fmt.Sprintf(`{"instances":[{
		"name":"main",
		"appid":"wx1",
		"secret":"sec",
		"token":"tok",
		"encoding_aes_key":%q,
		"port":"18650",
		"callback_server_host":"127.0.0.1",
		"active_send_mode":true
	}]}`, key)
	cfgs, err := parseConfigPayload(payload)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfgs) != 1 {
		t.Fatalf("len = %d", len(cfgs))
	}
	c := cfgs[0]
	if c.AppID != "wx1" || c.AppSecret != "sec" || c.Token != "tok" || c.port() != 18650 ||
		c.callbackHost() != "127.0.0.1" || c.webhookPath() != "/callback/command" ||
		c.APIBaseURL != "https://api.weixin.qq.com/cgi-bin/" || !c.ActiveSendMode {
		t.Fatalf("bad config: %+v", c)
	}

	base := func() map[string]any {
		return map[string]any{
			"name": "wxoa", "app_id": "wx1", "app_secret": "sec", "token": "tok",
			"encoding_aes_key": key, "port": 18650,
		}
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing name", func(m map[string]any) { delete(m, "name") }},
		{"missing app id", func(m map[string]any) { delete(m, "app_id") }},
		{"missing secret", func(m map[string]any) { delete(m, "app_secret") }},
		{"missing token", func(m map[string]any) { delete(m, "token") }},
		{"bad key", func(m map[string]any) { m["encoding_aes_key"] = "bad" }},
		{"bad port", func(m map[string]any) { m["port"] = 99999 }},
		{"bad api url", func(m map[string]any) { m["api_base_url"] = "ftp://x" }},
	}
	for _, tc := range cases {
		m := base()
		tc.mutate(m)
		raw, _ := json.Marshal(map[string]any{"instances": []any{m}})
		if _, err := parseConfigPayload(string(raw)); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
	raw, _ := json.Marshal(map[string]any{"instances": []any{base(), base()}})
	if _, err := parseConfigPayload(string(raw)); err == nil {
		t.Errorf("duplicate names should fail")
	}
	raw, _ = json.Marshal([]any{base()})
	if _, err := parseConfigPayload(string(raw)); err != nil {
		t.Errorf("bare array rejected: %v", err)
	}
}

func TestOfficialCryptoAndSignature(t *testing.T) {
	key, err := decodeAESKey(testKeyStr(t))
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`<xml><Content><![CDATA[hello 世界]]></Content></xml>`)
	enc, sig, err := encryptOfficialEnvelope(plain, "tok", "1700000000", "n1", "wxappid", key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decryptOfficialEnvelope(enc, "tok", "1700000000", "n1", sig, "wxappid", key)
	if err != nil || string(got) != string(plain) {
		t.Fatalf("roundtrip: %v %q", err, got)
	}
	if _, err := decryptOfficialEnvelope(enc, "tok", "1700000000", "n1", "badsig", "wxappid", key); err == nil {
		t.Error("bad msg_signature accepted")
	}
	if _, err := decryptOfficialEnvelope(enc, "tok", "1700000000", "n1", sig, "other-app", key); err == nil {
		t.Error("receiveid mismatch accepted")
	}
	// GET verification signature uses sorted(token,timestamp,nonce).
	s := officialSignature("tok", "1700000000", "n1")
	if !verifyOfficialSignature("tok", "1700000000", "n1", s) {
		t.Error("valid signature rejected")
	}
	if verifyOfficialSignature("tok", "1700000000", "n2", s) {
		t.Error("bad signature accepted")
	}
}

func TestConvertOfficialMessage(t *testing.T) {
	cfg := InstanceConfig{Name: "wxoa-main", AppID: "wxappid"}
	now := time.Unix(1700000000, 0)
	ev := convertOfficialMessage(cfg, officialMessageXML{
		FromUserName: "openid-1", MsgType: "text", Content: "hello", MsgID: "m1", CreateTime: "1700000005",
	}, now)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "weixin_official_account" || ev.BotID != "wxoa-main" || ev.MessageType != "private" ||
		ev.UserID != "openid-1" || ev.Text != "hello" || ev.MessageID != "m1" || ev.Time != 1700000005 {
		t.Fatalf("bad event: %+v", ev)
	}
	if ev.Sender.UserID != "openid-1" || len(ev.Message.Segments) != 1 || ev.Message.Segments[0].Type != "text" {
		t.Fatalf("bad message: %+v", ev.Message)
	}
	img := convertOfficialMessage(cfg, officialMessageXML{
		FromUserName: "openid-1", MsgType: "image", PicURL: "https://mmbiz.qpic.cn/a.jpg", MediaID: "media1", MsgID: "m2",
	}, now)
	if img == nil || img.Message.Segments[0].Type != "image" || img.Message.Segments[0].Data["url"] != "https://mmbiz.qpic.cn/a.jpg" || img.Text != "[图片]" {
		t.Fatalf("bad image event: %+v", img)
	}
	voice := convertOfficialMessage(cfg, officialMessageXML{
		FromUserName: "openid-1", MsgType: "voice", Recognition: "语音转文字", MediaID: "v1", MsgID: "m3",
	}, now)
	if voice == nil || voice.Text != "语音转文字" {
		t.Fatalf("bad voice event: %+v", voice)
	}
	// events converted to notice events
	ev = convertOfficialMessage(cfg, officialMessageXML{FromUserName: "openid-1", MsgType: "event", Event: "subscribe", EventKey: "qrscene_1", CreateTime: "1700000006"}, now)
	if ev == nil || ev.Kind != "notice" || ev.Type != "notice.subscribe" || ev.NoticeType != "subscribe" || ev.UserID != "openid-1" {
		t.Fatalf("bad subscribe event: %+v", ev)
	}
	click := convertOfficialMessage(cfg, officialMessageXML{FromUserName: "openid-1", MsgType: "event", Event: "CLICK", EventKey: "MENU_1"}, now)
	if click == nil || click.Kind != "notice" || click.Type != "notice.click" || click.SubType != "MENU_1" || click.NoticeType != "click" {
		t.Fatalf("bad click event: %+v", click)
	}
	scan := convertOfficialMessage(cfg, officialMessageXML{FromUserName: "openid-1", MsgType: "event", Event: "SCAN", EventKey: "123", Ticket: "tk"}, now)
	if scan == nil || scan.Type != "notice.scan" || scan.Flag != "tk" {
		t.Fatalf("bad scan event: %+v", scan)
	}
	locEv := convertOfficialMessage(cfg, officialMessageXML{FromUserName: "openid-1", MsgType: "event", Event: "LOCATION", Latitude: "1.2", Longitude: "3.4", Label: "here"}, now)
	if locEv == nil || locEv.NoticeType != "location" || !strings.Contains(locEv.Text, "here") {
		t.Fatalf("bad location event: %+v", locEv)
	}
	// self filtered
	if ev := convertOfficialMessage(cfg, officialMessageXML{FromUserName: "wxappid", MsgType: "text", Content: "x"}, now); ev != nil {
		t.Fatalf("self message should be dropped: %+v", ev)
	}
}

func TestWebhookVerifyCallback(t *testing.T) {
	cfg := validOfficialConfig(t, 18650)
	adapter := newPluginAdapter()
	rt, err := newOfficialRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rt)
	defer srv.Close()

	ts, nonce := "1700000000", "n1"
	// GET URL verification
	q := url.Values{
		"signature": {officialSignature(cfg.Token.String(), ts, nonce)},
		"timestamp": {ts},
		"nonce":     {nonce},
		"echostr":   {"echo-123"},
	}
	resp, err := http.Get(srv.URL + "/?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "echo-123" {
		t.Fatalf("verify failed: %d %q", resp.StatusCode, body)
	}
	resp, _ = http.Get(srv.URL + "/?signature=bad&timestamp=" + ts + "&nonce=" + nonce + "&echostr=x")
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("bad verify status = %d", resp.StatusCode)
	}

	key, _ := decodeAESKey(cfg.EncodingAESKey.String())
	inner := `<xml><ToUserName><![CDATA[wx1234567890abcdef]]></ToUserName><FromUserName><![CDATA[openid-1]]></FromUserName><CreateTime>1700000001</CreateTime><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[你好]]></Content><MsgId>9001</MsgId></xml>`
	enc, sig, err := encryptOfficialEnvelope([]byte(inner), cfg.Token.String(), ts, nonce, cfg.AppID.String(), key)
	if err != nil {
		t.Fatal(err)
	}
	outer := fmt.Sprintf(`<xml><ToUserName><![CDATA[wx1234567890abcdef]]></ToUserName><Encrypt><![CDATA[%s]]></Encrypt></xml>`, enc)
	q = url.Values{"msg_signature": {sig}, "timestamp": {ts}, "nonce": {nonce}}
	resp, err = http.Post(srv.URL+"/?"+q.Encode(), "application/xml", strings.NewReader(outer))
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "success" {
		t.Fatalf("callback failed: %d %q", resp.StatusCode, body)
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
	if payload.Action != "event" || payload.Event.UserID != "openid-1" || payload.Event.Text != "你好" || payload.Event.BotID != "wxoa-main" {
		t.Fatalf("bad event: %+v", payload)
	}
	// duplicate MsgId ignored
	resp, _ = http.Post(srv.URL+"/?"+q.Encode(), "application/xml", strings.NewReader(outer))
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if calls := adapter.Poll(); len(calls) != 0 {
		t.Fatalf("duplicate emitted %d", len(calls))
	}
	// bad signature
	resp, _ = http.Post(srv.URL+"/?msg_signature=bad&timestamp="+ts+"&nonce="+nonce, "application/xml", strings.NewReader(outer))
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("bad callback signature status = %d", resp.StatusCode)
	}
	// oversized body must be rejected
	big := strings.Repeat("A", maxWebhookBody+1024)
	resp, _ = http.Post(srv.URL+"/?"+q.Encode(), "application/xml", strings.NewReader(big))
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("oversized body status = %d", resp.StatusCode)
	}
}

func TestSendTextRequestConstruction(t *testing.T) {
	var tokenQueries []url.Values
	var sentBodies []map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/token":
			tokenQueries = append(tokenQueries, r.URL.Query())
			_, _ = w.Write([]byte(`{"access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/message/custom/send":
			if r.URL.Query().Get("access_token") != "ACCESS" {
				t.Errorf("missing access_token")
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sentBodies = append(sentBodies, body)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	cfg := validOfficialConfig(t, 18650)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	rt, err := newOfficialRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	msg := &Message{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "hello"}}}}
	sent, err := rt.send(MessageTarget{Type: "private", UserID: "openid-1"}, msg)
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID == "" {
		t.Fatal("empty message id")
	}
	if len(tokenQueries) != 1 || tokenQueries[0].Get("grant_type") != "client_credential" ||
		tokenQueries[0].Get("appid") != cfg.AppID.String() || tokenQueries[0].Get("secret") != cfg.AppSecret.String() {
		t.Fatalf("token query wrong: %+v", tokenQueries)
	}
	if len(sentBodies) != 1 {
		t.Fatalf("sent bodies = %d", len(sentBodies))
	}
	body := sentBodies[0]
	if body["touser"] != "openid-1" || body["msgtype"] != "text" {
		t.Fatalf("bad body: %+v", body)
	}
	if body["text"].(map[string]any)["content"] != "hello" {
		t.Fatalf("bad content: %+v", body["text"])
	}
	if _, err := rt.send(MessageTarget{Type: "group", GroupID: "g"}, msg); err == nil {
		t.Fatal("group target should fail")
	}
}

func TestSendImageUpload(t *testing.T) {
	uploaded := false
	sent := map[string]any{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/token":
			_, _ = w.Write([]byte(`{"access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/media/upload":
			uploaded = true
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
			}
			if r.URL.Query().Get("type") != "image" {
				t.Errorf("type = %q", r.URL.Query().Get("type"))
			}
			_, _ = w.Write([]byte(`{"errcode":0,"type":"image","media_id":"MEDIA1"}`))
		case "/cgi-bin/message/custom/send":
			_ = json.NewDecoder(r.Body).Decode(&sent)
			_, _ = w.Write([]byte(`{"errcode":0}`))
		}
	}))
	defer api.Close()
	cfg := validOfficialConfig(t, 18650)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	rt, err := newOfficialRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	if _, err := rt.send(MessageTarget{Type: "private", UserID: "u1"}, &Message{
		Segments: []Segment{{Type: "image", Attach: &Attachment{Data: []byte("fakepng"), Name: "a.png"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if !uploaded || sent["msgtype"] != "image" {
		t.Fatalf("image send not performed: uploaded=%v sent=%+v", uploaded, sent)
	}
	if sent["image"].(map[string]any)["media_id"] != "MEDIA1" {
		t.Fatalf("bad media id: %+v", sent)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestAdapterStartPollInstancesStop(t *testing.T) {
	port := freePort(t)
	cfg := validOfficialConfig(t, port)
	payload, _ := json.Marshal(map[string]any{"instances": []InstanceConfig{cfg}})
	adapter := newPluginAdapter()
	if err := adapter.Start(payload); err != nil {
		t.Fatalf("start: %v", err)
	}
	calls := adapter.Poll()
	foundConnected := false
	for _, c := range calls {
		var p struct {
			Action string `json:"action"`
			BotID  string `json:"bot_id"`
		}
		_ = json.Unmarshal(c.Payload, &p)
		if p.Action == "bot_connected" && p.BotID == "wxoa-main" {
			foundConnected = true
		}
	}
	if !foundConnected {
		t.Fatalf("no bot_connected in %d calls", len(calls))
	}
	inst := adapter.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].BotID != "wxoa-main" || inst[0].Protocol != "weixin_official_account" {
		t.Fatalf("bad instances: %+v", inst)
	}
	res, err := adapter.API([]byte(`{"bot_id":"wxoa-main","action":"get_status"}`))
	if err != nil {
		t.Fatal(err)
	}
	status := res.(map[string]any)
	if status["online"] != true || status["protocol"] != "weixin_official_account" {
		t.Fatalf("bad status: %+v", status)
	}
	if _, err := adapter.API([]byte(`{"bot_id":"wxoa-main","action":"get_login_info"}`)); err != nil {
		t.Fatal(err)
	}
	stopCalls := adapter.Stop("test")
	foundDisconnect := false
	for _, c := range stopCalls {
		var p struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(c.Payload, &p)
		if p.Action == "bot_disconnected" {
			foundDisconnect = true
		}
	}
	if !foundDisconnect {
		t.Fatalf("no bot_disconnected")
	}
	if inst := adapter.Instances(); len(inst) != 1 || inst[0].Online {
		t.Fatalf("instances should be offline after stop: %+v", inst)
	}
}

func TestQueuePollDrain(t *testing.T) {
	q := newEmitQueue()
	if got := q.drain(); got == nil || len(got) != 0 {
		t.Fatalf("empty drain = %#v", got)
	}
	q.push("adapter.emit", map[string]any{"action": "log", "msg": "a"})
	q.push("adapter.emit", map[string]any{"action": "log", "msg": "b"})
	if q.size() != 2 {
		t.Fatalf("size = %d", q.size())
	}
	got := q.drain()
	if len(got) != 2 || got[0].Method != "adapter.emit" || got[1].ID == "" {
		t.Fatalf("drain = %+v", got)
	}
	if len(q.drain()) != 0 {
		t.Fatal("queue not emptied")
	}
}
