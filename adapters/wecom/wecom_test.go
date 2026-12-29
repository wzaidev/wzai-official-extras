package main

import (
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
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

func testAESKeyString(t *testing.T) string {
	t.Helper()
	return strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(testKeyPlain)), "=")
}

func validConfig(t *testing.T, port int) InstanceConfig {
	t.Helper()
	return InstanceConfig{
		Name:           "wecom-main",
		CorpID:         "ww1234567890abcdef",
		AgentID:        "1000002",
		Secret:         "secret-value",
		Token:          "callback-token",
		EncodingAESKey: Str(testAESKeyString(t)),
		Port:           IntVal(port),
		CallbackHost:   "127.0.0.1",
		WebhookPath:    "/callback/command",
		APIBaseURL:     defaultAPIBaseURL,
	}
}

func TestParseConfigPayload(t *testing.T) {
	key := testAESKeyString(t)
	payload := fmt.Sprintf(`{
		"instances": [{
			"name": "main",
			"corpid": "ww1",
			"agentid": 1000002,
			"secret": "sec",
			"token": "tok",
			"aes_key": %q,
			"port": "18648",
			"callback_server_host": "127.0.0.1"
		}]
	}`, key)
	cfgs, err := parseConfigPayload(payload)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if len(cfgs) != 1 {
		t.Fatalf("want 1 instance, got %d", len(cfgs))
	}
	c := cfgs[0]
	if c.CorpID != "ww1" || c.AgentID != "1000002" || c.Secret != "sec" || c.Token != "tok" {
		t.Fatalf("aliases not normalized: %+v", c)
	}
	if c.encodingKey() != key {
		t.Fatalf("aes key alias not normalized")
	}
	if c.port() != 18648 || c.callbackHost() != "127.0.0.1" || c.webhookPath() != "/callback/command" {
		t.Fatalf("defaults/port wrong: %+v", c)
	}
	if c.APIBaseURL.String() != "https://qyapi.weixin.qq.com/cgi-bin/" {
		t.Fatalf("api base = %q", c.APIBaseURL)
	}
}

func TestParseConfigValidationErrors(t *testing.T) {
	key := testAESKeyString(t)
	base := func() map[string]any {
		return map[string]any{
			"name": "main", "corp_id": "ww1", "agent_id": "1000002",
			"secret": "sec", "token": "tok", "encoding_aes_key": key,
			"port": 18648,
		}
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing name", func(m map[string]any) { delete(m, "name") }},
		{"missing corp", func(m map[string]any) { delete(m, "corp_id") }},
		{"missing secret", func(m map[string]any) { delete(m, "secret") }},
		{"bad key", func(m map[string]any) { m["encoding_aes_key"] = "bad" }},
		{"bad port", func(m map[string]any) { m["port"] = 70000 }},
		{"bad agent", func(m map[string]any) { m["agent_id"] = "abc" }},
		{"bad kf whitespace", func(m map[string]any) { m["kf_name"] = "kf bad" }},
	}
	for _, tc := range cases {
		m := base()
		tc.mutate(m)
		raw, _ := json.Marshal(map[string]any{"instances": []any{m}})
		if _, err := parseConfigPayload(string(raw)); err == nil {
			t.Errorf("%s: expected error", tc.name)
		}
	}
	// duplicate names
	raw, _ := json.Marshal(map[string]any{"instances": []any{base(), base()}})
	if _, err := parseConfigPayload(string(raw)); err == nil {
		t.Errorf("duplicate instances: expected error")
	}
	// bare array accepted
	raw, _ = json.Marshal([]any{base()})
	if _, err := parseConfigPayload(string(raw)); err != nil {
		t.Errorf("bare array rejected: %v", err)
	}
}

func TestCryptoRoundTrip(t *testing.T) {
	key, err := decodeAESKey(testAESKeyString(t))
	if err != nil {
		t.Fatalf("decode key: %v", err)
	}
	plain := []byte("<xml><Content><![CDATA[hello 世界]]></Content></xml>")
	enc, sig, err := encryptWecomEnvelope(plain, "tok", "1700000000", "nonce1", "ww123", key)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	got, err := decryptWecomEnvelope(enc, "tok", "1700000000", "nonce1", sig, "ww123", key)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if string(got) != string(plain) {
		t.Fatalf("plain mismatch: %q", got)
	}
	if _, err := decryptWecomEnvelope(enc, "tok", "1700000000", "nonce1", "deadbeef", "ww123", key); err == nil {
		t.Errorf("bad signature accepted")
	}
	if _, err := decryptWecomEnvelope(enc, "tok", "1700000000", "nonce1", sig, "other-corp", key); err == nil {
		t.Errorf("receiveid mismatch accepted")
	}
}

func TestConvertWecomMessage(t *testing.T) {
	cfg := InstanceConfig{Name: "main"}
	now := time.Unix(1700000000, 0)
	ev := convertWecomMessage(cfg, wecomMessageXML{
		FromUserName: "zhangsan", MsgType: "text", Content: "hello",
		MsgID: "123", CreateTime: "1700000001", AgentID: "1000002",
	}, now)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "wecom" || ev.BotID != "main" || ev.MessageType != "private" ||
		ev.UserID != "zhangsan" || ev.Text != "hello" || ev.RawMessage != "hello" ||
		ev.MessageID != "123" || ev.Time != 1700000001 {
		t.Fatalf("bad event: %+v", ev)
	}
	if ev.Sender.UserID != "zhangsan" || len(ev.Message.Segments) != 1 || ev.Message.Segments[0].Type != "text" {
		t.Fatalf("bad message: %+v", ev.Message)
	}
	img := convertWecomMessage(cfg, wecomMessageXML{
		FromUserName: "lisi", MsgType: "image", PicURL: "https://example.com/a.jpg",
		MediaID: "m1", MsgID: "124",
	}, now)
	if img == nil || img.Message.Segments[0].Type != "image" || img.Message.Segments[0].Data["url"] != "https://example.com/a.jpg" {
		t.Fatalf("bad image event: %+v", img)
	}
	evt := convertWecomMessage(cfg, wecomMessageXML{FromUserName: "lisi", MsgType: "event", Event: "subscribe"}, now)
	if evt != nil {
		t.Fatalf("event should be ignored, got %+v", evt)
	}
}

func TestWebhookVerifyAndCallback(t *testing.T) {
	cfg := validConfig(t, 18648)
	adapter := newPluginAdapter()
	rt, err := newWecomRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rt)
	defer srv.Close()

	key, _ := decodeAESKey(cfg.EncodingAESKey.String())
	ts, nonce := "1700000000", "abc"
	// URL verify.
	echoEnc, echoSig, err := encryptWecomEnvelope([]byte("echo-plain"), cfg.Token.String(), ts, nonce, cfg.CorpID.String(), key)
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"msg_signature": {echoSig}, "timestamp": {ts}, "nonce": {nonce}, "echostr": {echoEnc}}
	resp, err := http.Get(srv.URL + "/?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	body := readAllClose(resp.Body)
	if resp.StatusCode != 200 || body != "echo-plain" {
		t.Fatalf("verify failed: status=%d body=%q", resp.StatusCode, body)
	}

	// POST callback with encrypted XML message.
	inner := `<xml><ToUserName><![CDATA[ww1234567890abcdef]]></ToUserName><FromUserName><![CDATA[zhangsan]]></FromUserName><CreateTime>1700000001</CreateTime><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[你好]]></Content><MsgId>9001</MsgId><AgentID>1000002</AgentID></xml>`
	encMsg, msgSig, err := encryptWecomEnvelope([]byte(inner), cfg.Token.String(), ts, nonce, cfg.CorpID.String(), key)
	if err != nil {
		t.Fatal(err)
	}
	outer := fmt.Sprintf(`<xml><ToUserName><![CDATA[ww1234567890abcdef]]></ToUserName><Encrypt><![CDATA[%s]]></Encrypt><AgentID><![CDATA[1000002]]></AgentID></xml>`, encMsg)
	q = url.Values{"msg_signature": {msgSig}, "timestamp": {ts}, "nonce": {nonce}}
	resp, err = http.Post(srv.URL+"/?"+q.Encode(), "application/xml", strings.NewReader(outer))
	if err != nil {
		t.Fatal(err)
	}
	body = readAllClose(resp.Body)
	if resp.StatusCode != 200 || body != "success" {
		t.Fatalf("callback failed: status=%d body=%q", resp.StatusCode, body)
	}
	calls := adapter.Poll()
	if len(calls) != 1 {
		t.Fatalf("want 1 queued host call, got %d", len(calls))
	}
	var payload struct {
		Action string       `json:"action"`
		Event  EventPayload `json:"event"`
	}
	if err := json.Unmarshal(calls[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Action != "event" || payload.Event.UserID != "zhangsan" || payload.Event.Text != "你好" || payload.Event.BotID != "wecom-main" {
		t.Fatalf("bad emitted event: %+v", payload)
	}
	// duplicate MsgId should be ignored
	resp, _ = http.Post(srv.URL+"/?"+q.Encode(), "application/xml", strings.NewReader(outer))
	_ = readAllClose(resp.Body)
	if calls := adapter.Poll(); len(calls) != 0 {
		t.Fatalf("duplicate callback emitted: %d", len(calls))
	}
	if rt.currentAgentID() != "1000002" {
		t.Fatalf("agent id not learned: %q", rt.currentAgentID())
	}

	// bad signature rejected
	resp, _ = http.Post(srv.URL+"/?msg_signature=bad&timestamp="+ts+"&nonce="+nonce, "application/xml", strings.NewReader(outer))
	_ = readAllClose(resp.Body)
	if resp.StatusCode != 403 {
		t.Fatalf("bad signature status = %d", resp.StatusCode)
	}
}

func readAllClose(body io.ReadCloser) string {
	defer body.Close()
	b, _ := io.ReadAll(body)
	return string(b)
}

func TestSendTextRequestConstruction(t *testing.T) {
	var tokenQueries []url.Values
	var sentBodies []map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			tokenQueries = append(tokenQueries, r.URL.Query())
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok","access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/message/send":
			if r.URL.Query().Get("access_token") != "ACCESS" {
				t.Errorf("missing token query")
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sentBodies = append(sentBodies, body)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok","msgid":"mid-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	cfg := validConfig(t, 18648)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	adapter := newPluginAdapter()
	rt, err := newWecomRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	msg := &Message{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "hello"}}}}
	sent, err := rt.send(MessageTarget{Type: "private", UserID: "zhangsan"}, msg)
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "mid-1" {
		t.Fatalf("message id = %q", sent.MessageID)
	}
	if len(tokenQueries) != 1 || tokenQueries[0].Get("corpid") != cfg.CorpID.String() || tokenQueries[0].Get("corpsecret") != cfg.Secret.String() {
		t.Fatalf("gettoken query wrong: %+v", tokenQueries)
	}
	if len(sentBodies) != 1 {
		t.Fatalf("send bodies = %d", len(sentBodies))
	}
	body := sentBodies[0]
	if body["touser"] != "zhangsan" || body["msgtype"] != "text" {
		t.Fatalf("bad send body: %+v", body)
	}
	if body["agentid"].(float64) != 1000002 {
		t.Fatalf("bad agentid: %+v", body["agentid"])
	}
	text := body["text"].(map[string]any)
	if text["content"] != "hello" {
		t.Fatalf("bad content: %+v", text)
	}

	// group target rejected
	if _, err := rt.send(MessageTarget{Type: "group", GroupID: "g1"}, msg); err == nil {
		t.Fatalf("group target should fail")
	}
}

func TestSendImageUpload(t *testing.T) {
	uploaded := false
	sent := map[string]any{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			_, _ = w.Write([]byte(`{"errcode":0,"access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/media/upload":
			uploaded = true
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
			}
			if r.URL.Query().Get("type") != "image" {
				t.Errorf("media type = %q", r.URL.Query().Get("type"))
			}
			_, _ = w.Write([]byte(`{"errcode":0,"type":"image","media_id":"MEDIA1"}`))
		case "/cgi-bin/message/send":
			_ = json.NewDecoder(r.Body).Decode(&sent)
			_, _ = w.Write([]byte(`{"errcode":0}`))
		}
	}))
	defer api.Close()
	cfg := validConfig(t, 18648)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	rt, err := newWecomRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	msg := &Message{Segments: []Segment{{Type: "image", Attach: &Attachment{Data: []byte("fakepng"), Name: "a.png"}}}}
	if _, err := rt.send(MessageTarget{Type: "private", UserID: "u1"}, msg); err != nil {
		t.Fatal(err)
	}
	if !uploaded || sent["msgtype"] != "image" {
		t.Fatalf("image send not performed: uploaded=%v sent=%+v", uploaded, sent)
	}
	img := sent["image"].(map[string]any)
	if img["media_id"] != "MEDIA1" {
		t.Fatalf("bad media id: %+v", img)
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
	cfg := validConfig(t, port)
	payload, _ := json.Marshal(map[string]any{"instances": []InstanceConfig{cfg}})
	adapter := newPluginAdapter()
	if err := adapter.Start(payload); err != nil {
		t.Fatalf("start: %v", err)
	}
	calls := adapter.Poll()
	foundConnected := false
	for _, c := range calls {
		var emitted struct {
			Action string `json:"action"`
			BotID  string `json:"bot_id"`
		}
		_ = json.Unmarshal(c.Payload, &emitted)
		if emitted.Action == "bot_connected" && emitted.BotID == "wecom-main" {
			foundConnected = true
		}
	}
	if !foundConnected {
		t.Fatalf("no bot_connected in %d calls", len(calls))
	}
	inst := adapter.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].BotID != "wecom-main" {
		t.Fatalf("bad instances: %+v", inst)
	}
	if res, err := adapter.API([]byte(`{"bot_id":"wecom-main","action":"get_status"}`)); err != nil || res == nil {
		t.Fatalf("api: %v %v", res, err)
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
		t.Fatalf("no bot_disconnected in stop calls")
	}
	if adapter.Poll() == nil {
		t.Fatalf("poll should return empty slice")
	}
}

// ensure xml helper types compile independently of tests
var _ = xml.Name{}
