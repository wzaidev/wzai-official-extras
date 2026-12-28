package main

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func decodeTestJSON(t *testing.T, data []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	return m
}

func TestParseConfigAliasesAndValidation(t *testing.T) {
	payload := `{"instances":[{
		"name":"wx-main",
		"weixin_oc_base_url":"https://ilinkai.weixin.qq.com/",
		"weixin_oc_token":"tok-1",
		"weixin_oc_account_id":"acc-1",
		"weixin_oc_cdn_base_url":"https://cdn.example.com/c2c/",
		"weixin_oc_sync_buf":"buf0",
		"weixin_oc_long_poll_timeout_ms":"20000",
		"weixin_oc_context_tokens":{" u1 ":" ctx1 "}
	}]}`
	cfgs, err := parseConfigPayload(payload)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfgs) != 1 {
		t.Fatalf("len = %d", len(cfgs))
	}
	c := cfgs[0]
	if c.BaseURL != "https://ilinkai.weixin.qq.com" || c.Token != "tok-1" || c.AccountID != "acc-1" ||
		c.CDNBaseURL != "https://cdn.example.com/c2c" || c.SyncBuf != "buf0" || c.longPollMS() != 20000 ||
		c.apiTimeoutMS() != defaultAPITimeoutMS || c.ContextTokens["u1"] != "ctx1" {
		t.Fatalf("bad config: %+v", c)
	}

	base := func() map[string]any {
		return map[string]any{"name": "wx", "token": "tok"}
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"missing name", func(m map[string]any) { delete(m, "name") }},
		{"missing token", func(m map[string]any) { delete(m, "token") }},
		{"bad base url", func(m map[string]any) { m["base_url"] = "ftp://x" }},
		{"bad cdn url", func(m map[string]any) { m["cdn_base_url"] = "not a url" }},
		{"bad api timeout", func(m map[string]any) { m["api_timeout_ms"] = 100 }},
		{"bad long poll", func(m map[string]any) { m["long_poll_timeout_ms"] = 500 }},
		{"negative reconnect", func(m map[string]any) { m["reconnect_interval_seconds"] = -1 }},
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
	// defaults
	raw, _ = json.Marshal([]any{base()})
	cfgs, err = parseConfigPayload(string(raw))
	if err != nil {
		t.Fatalf("bare array: %v", err)
	}
	if cfgs[0].BaseURL != defaultBaseURL || cfgs[0].CDNBaseURL != defaultCDNBaseURL || !cfgs[0].reconnectEnabled() {
		t.Fatalf("defaults wrong: %+v", cfgs[0])
	}
}

func TestMediaAESKeyAndECBRoundTrip(t *testing.T) {
	key16 := []byte("0123456789abcdef")
	hexKey := hex.EncodeToString(key16)
	// base64 of the 32-char hex text (the iLink wire format)
	b64Hex := base64.StdEncoding.EncodeToString([]byte(hexKey))
	got, err := parseMediaAESKey(b64Hex)
	if err != nil || !bytes.Equal(got, key16) {
		t.Fatalf("parse hex key: %v %x", err, got)
	}
	// raw 16-byte base64
	rawB64 := base64.StdEncoding.EncodeToString(key16)
	got, err = parseMediaAESKey(rawB64)
	if err != nil || !bytes.Equal(got, key16) {
		t.Fatalf("parse raw key: %v %x", err, got)
	}
	if _, err := parseMediaAESKey(""); err == nil {
		t.Error("empty key accepted")
	}
	if _, err := parseMediaAESKey(base64.StdEncoding.EncodeToString([]byte("short"))); err == nil {
		t.Error("short key accepted")
	}
	plain := []byte("hello media payload 1234567890")
	enc, err := aesECBEncrypt(key16, plain)
	if err != nil {
		t.Fatal(err)
	}
	if len(enc)%16 != 0 || len(enc) != len(plain)+(16-len(plain)%16) {
		t.Fatalf("padded size wrong: %d", len(enc))
	}
	dec, err := decryptMediaPayload(enc, b64Hex)
	if err != nil || !bytes.Equal(dec, plain) {
		t.Fatalf("decrypt: %v %q", err, dec)
	}
	// exact block multiple must add a full block
	enc2, _ := aesECBEncrypt(key16, []byte("0123456789abcdef"))
	if len(enc2) != 32 {
		t.Fatalf("full block padding wrong: %d", len(enc2))
	}
}

func TestConvertWeixinOCEvent(t *testing.T) {
	cfg := InstanceConfig{Name: "wx-main", AccountID: "acc-1", CDNBaseURL: defaultCDNBaseURL}
	now := time.Unix(1700000000, 0)
	msg := map[string]any{
		"message_id":     "m1",
		"from_user_id":   "u1",
		"create_time_ms": json.Number("1700000001234"),
		"context_token":  "ctx",
		"item_list": []any{
			map[string]any{"type": json.Number("1"), "text_item": map[string]any{"text": " hello "}},
		},
	}
	ev := convertWeixinOCEvent(cfg, msg, now)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "weixin_oc" || ev.BotID != "wx-main" || ev.MessageType != "private" ||
		ev.UserID != "u1" || ev.Text != "hello" || ev.MessageID != "m1" || ev.Time != 1700000001 {
		t.Fatalf("bad event: %+v", ev)
	}

	// image with aeskey hex -> base64 of raw bytes
	imageMsg := map[string]any{
		"message_id": "m2", "from_user_id": "u1", "create_time": json.Number("1700000000"),
		"item_list": []any{map[string]any{
			"type": json.Number("2"),
			"image_item": map[string]any{
				"aeskey": "00112233445566778899aabbccddeeff",
				"media":  map[string]any{"encrypt_query_param": "enc param"},
			},
		}},
	}
	ev = convertWeixinOCEvent(cfg, imageMsg, now)
	if ev == nil || len(ev.Message.Segments) != 1 || ev.Message.Segments[0].Type != "image" || ev.Text != "[图片]" {
		t.Fatalf("bad image event: %+v", ev)
	}
	if ev.Message.Segments[0].Data["encrypt_query_param"] != "enc param" ||
		!strings.Contains(ev.Message.Segments[0].Data["url"], "/download?encrypted_query_param=enc+param") {
		t.Fatalf("bad image data: %+v", ev.Message.Segments[0])
	}

	// reply + text item
	replyMsg := map[string]any{
		"message_id": "m3", "from_user_id": "u1",
		"item_list": []any{map[string]any{
			"type":      json.Number("1"),
			"text_item": map[string]any{"text": "reply body"},
			"ref_msg": map[string]any{"message_item": map[string]any{
				"type": json.Number("1"), "message_id": "orig-1", "from_user_id": "u2",
				"text_item": map[string]any{"text": "quoted"},
			}},
		}},
	}
	ev = convertWeixinOCEvent(cfg, replyMsg, now)
	if ev == nil || ev.QuoteID != "orig-1" || len(ev.Message.Segments) != 2 ||
		ev.Message.Segments[0].Type != "reply" || ev.Message.Segments[0].Data["text"] != "quoted" ||
		ev.Message.Segments[1].Type != "text" {
		t.Fatalf("bad reply event: %+v", ev)
	}
	// self filtered
	selfMsg := map[string]any{"message_id": "m4", "from_user_id": "acc-1", "item_list": []any{map[string]any{"type": json.Number("1"), "text_item": map[string]any{"text": "x"}}}}
	if ev := convertWeixinOCEvent(cfg, selfMsg, now); ev != nil {
		t.Fatalf("self message should be dropped: %+v", ev)
	}
}

func TestPollLoopEventsAndStop(t *testing.T) {
	var mu sync.Mutex
	var headerErrs []string
	reqCount := 0
	var syncBufs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ilink/bot/getupdates" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		reqCount++
		n := reqCount
		mu.Unlock()
		if r.Header.Get("iLink-App-Id") != "bot" {
			mu.Lock()
			headerErrs = append(headerErrs, "app-id")
			mu.Unlock()
		}
		if r.Header.Get("iLink-App-ClientVersion") != "132106" {
			mu.Lock()
			headerErrs = append(headerErrs, "client-version="+r.Header.Get("iLink-App-ClientVersion"))
			mu.Unlock()
		}
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			mu.Lock()
			headerErrs = append(headerErrs, "auth")
			mu.Unlock()
		}
		if r.Header.Get("AuthorizationType") != "ilink_bot_token" {
			mu.Lock()
			headerErrs = append(headerErrs, "auth-type")
			mu.Unlock()
		}
		if uin, err := base64.StdEncoding.DecodeString(r.Header.Get("X-WECHAT-UIN")); err != nil || len(uin) == 0 {
			mu.Lock()
			headerErrs = append(headerErrs, "uin")
			mu.Unlock()
		}
		body := decodeTestJSON(t, mustReadAll(r.Body))
		base := asMap(body["base_info"])
		if base["channel_version"] != "2.4.10" {
			mu.Lock()
			headerErrs = append(headerErrs, "channel")
			mu.Unlock()
		}
		mu.Lock()
		syncBufs = append(syncBufs, getStr(body, "get_updates_buf"))
		mu.Unlock()
		if n == 1 {
			_, _ = w.Write([]byte(`{"ret":0,"errcode":0,"get_updates_buf":"buf2","msgs":[{
				"message_id":"m1","from_user_id":"u1","context_token":"ctx1","create_time_ms":1700000000000,
				"item_list":[{"type":1,"text_item":{"text":"hello poll"}}]
			}]}`))
			return
		}
		select {
		case <-r.Context().Done():
		case <-time.After(50 * time.Millisecond):
		}
		_, _ = w.Write([]byte(`{"ret":0,"errcode":0,"get_updates_buf":"buf2","msgs":[]}`))
	}))
	defer srv.Close()

	cfg := InstanceConfig{
		Name:         "wx-main",
		BaseURL:      Str(srv.URL),
		Token:        "tok-1",
		AccountID:    "acc-1",
		CDNBaseURL:   defaultCDNBaseURL,
		LongPollMS:   1000,
		APITimeoutMS: 2000,
	}
	payload, _ := json.Marshal(map[string]any{"instances": []InstanceConfig{cfg}})
	adapter := newPluginAdapter()
	if err := adapter.Start(payload); err != nil {
		t.Fatalf("start: %v", err)
	}
	var gotConnected, gotEvent bool
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && (!gotConnected || !gotEvent) {
		for _, c := range adapter.Poll() {
			var p struct {
				Action string       `json:"action"`
				BotID  string       `json:"bot_id"`
				Nick   string       `json:"nickname"`
				Event  EventPayload `json:"event"`
			}
			_ = json.Unmarshal(c.Payload, &p)
			if p.Action == "bot_connected" && p.BotID == "wx-main" && p.Nick == "acc-1" {
				gotConnected = true
			}
			if p.Action == "event" && p.Event.Text == "hello poll" && p.Event.UserID == "u1" && p.Event.BotID == "wx-main" {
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
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := reqCount
		bufs := append([]string(nil), syncBufs...)
		errs := append([]string(nil), headerErrs...)
		mu.Unlock()
		if n >= 2 && len(bufs) >= 2 && bufs[1] == "buf2" {
			if len(errs) > 0 {
				t.Fatalf("header errors: %v", errs)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	inst := adapter.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].BotID != "wx-main" || inst[0].Protocol != "weixin_oc" {
		t.Fatalf("bad instances: %+v", inst)
	}
	res, err := adapter.API([]byte(`{"bot_id":"wx-main","action":"get_status"}`))
	if err != nil {
		t.Fatal(err)
	}
	status := res.(map[string]any)
	if status["online"] != true || status["sync_buf_set"] != true {
		t.Fatalf("bad status: %+v", status)
	}
	stopCalls := adapter.Stop("test")
	found := false
	for _, c := range stopCalls {
		var p struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(c.Payload, &p)
		if p.Action == "bot_disconnected" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no bot_disconnected")
	}
	mu.Lock()
	n := reqCount
	errs := append([]string(nil), headerErrs...)
	mu.Unlock()
	if n < 2 || len(errs) > 0 {
		t.Fatalf("requests=%d errs=%v", n, errs)
	}
}

func mustReadAll(rc io.ReadCloser) []byte {
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return b
}

func TestSendTextConstruction(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotBody = decodeTestJSON(t, mustReadAll(r.Body))
		_, _ = w.Write([]byte(`{"ret":0,"errcode":0,"message_id":"server-msg-1"}`))
	}))
	defer srv.Close()

	cfg := InstanceConfig{
		Name: "wx-main", BaseURL: Str(srv.URL), Token: "tok-1",
		CDNBaseURL: defaultCDNBaseURL, APITimeoutMS: 2000, LongPollMS: 2000,
		ContextTokens: map[string]string{"u1": "ctx-1"},
	}
	rt := newWeixinRuntime(cfg, newPluginAdapter())
	sent, err := rt.send(MessageTarget{Type: "private", UserID: "u1"}, &Message{
		Segments: []Segment{{Type: "text", Data: map[string]string{"text": "hello "}}, {Type: "at", Data: map[string]string{"name": "bob"}}, {Type: "text", Data: map[string]string{"text": "world"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "server-msg-1" {
		t.Fatalf("message id = %q", sent.MessageID)
	}
	if gotPath != "/ilink/bot/sendmessage" || gotAuth != "Bearer tok-1" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	msg := asMap(gotBody["msg"])
	if msg["to_user_id"] != "u1" || msg["context_token"] != "ctx-1" || msg["message_type"].(json.Number).String() != "2" ||
		msg["message_state"].(json.Number).String() != "2" || msg["client_id"] == "" {
		t.Fatalf("bad msg: %+v", msg)
	}
	items := msg["item_list"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	item := asMap(items[0])
	if item["type"].(json.Number).String() != "1" || asMap(item["text_item"])["text"] != "hello @bob world" {
		t.Fatalf("bad item: %+v", item)
	}

	// missing context token
	if _, err := rt.send(MessageTarget{Type: "private", UserID: "u2"}, &Message{
		Segments: []Segment{{Type: "text", Data: map[string]string{"text": "x"}}},
	}); err == nil || !strings.Contains(err.Error(), "context token missing") {
		t.Fatalf("expected context token error, got %v", err)
	}
	// group target rejected
	if _, err := rt.send(MessageTarget{Type: "group", GroupID: "g"}, &Message{
		Segments: []Segment{{Type: "text", Data: map[string]string{"text": "x"}}},
	}); err == nil {
		t.Fatal("group target should fail")
	}
}

func TestSendImageUploadFlow(t *testing.T) {
	var getuploadBody map[string]any
	var sentBody map[string]any
	var uploadedBytes []byte
	var uploadedQuery string
	rawImage := []byte("fake-image-bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ilink/bot/getuploadurl":
			getuploadBody = decodeTestJSON(t, mustReadAll(r.Body))
			_, _ = w.Write([]byte(`{"ret":0,"errcode":0,"upload_param":"UP PARAM","upload_full_url":""}`))
		case r.URL.Path == "/cdn/upload":
			uploadedQuery = r.URL.RawQuery
			uploadedBytes = mustReadAll(r.Body)
			w.Header().Set("x-encrypted-param", "DOWN PARAM")
			w.WriteHeader(200)
			_, _ = w.Write([]byte("ok"))
		case r.URL.Path == "/ilink/bot/sendmessage":
			sentBody = decodeTestJSON(t, mustReadAll(r.Body))
			_, _ = w.Write([]byte(`{"ret":0,"errcode":0,"message_id":"msg-img-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := InstanceConfig{
		Name: "wx-main", BaseURL: Str(srv.URL), CDNBaseURL: Str(srv.URL + "/cdn"),
		Token: "tok-1", APITimeoutMS: 2000, LongPollMS: 2000,
		ContextTokens: map[string]string{"u1": "ctx-1"},
	}
	rt := newWeixinRuntime(cfg, newPluginAdapter())
	sent, err := rt.send(MessageTarget{Type: "private", UserID: "u1"}, &Message{
		Segments: []Segment{{Type: "image", Attach: &Attachment{Data: rawImage, Name: "pic.png"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "msg-img-1" {
		t.Fatalf("id = %q", sent.MessageID)
	}
	if getuploadBody == nil || getuploadBody["media_type"].(json.Number).String() != "1" || getuploadBody["to_user_id"] != "u1" {
		t.Fatalf("bad getuploadurl body: %+v", getuploadBody)
	}
	if getuploadBody["rawsize"].(json.Number).String() != fmt.Sprint(len(rawImage)) ||
		getuploadBody["rawfilemd5"] != fmt.Sprintf("%x", md5.Sum(rawImage)) {
		t.Fatalf("bad media metadata: %+v", getuploadBody)
	}
	aesKeyHex, _ := getuploadBody["aeskey"].(string)
	if len(aesKeyHex) != 32 {
		t.Fatalf("bad aeskey: %q", aesKeyHex)
	}
	if !strings.Contains(uploadedQuery, "encrypted_query_param=UP+PARAM") || !strings.Contains(uploadedQuery, "filekey="+getuploadBody["filekey"].(string)) {
		t.Fatalf("bad upload query: %q", uploadedQuery)
	}
	keyBytes, _ := hex.DecodeString(aesKeyHex)
	dec, err := aesECBDecrypt(keyBytes, uploadedBytes)
	if err != nil || !bytes.Equal(dec, rawImage) {
		t.Fatalf("uploaded ciphertext wrong: %v %q", err, dec)
	}
	msg := asMap(sentBody["msg"])
	items := msg["item_list"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	item := asMap(items[0])
	if item["type"].(json.Number).String() != "2" {
		t.Fatalf("item type: %+v", item)
	}
	imgItem := asMap(item["image_item"])
	media := asMap(imgItem["media"])
	if media["encrypt_query_param"] != "DOWN PARAM" || media["encrypt_type"].(json.Number).String() != "1" {
		t.Fatalf("bad media payload: %+v", media)
	}
	wantKey := base64.StdEncoding.EncodeToString([]byte(aesKeyHex))
	if media["aes_key"] != wantKey {
		t.Fatalf("media aes_key = %v want %v", media["aes_key"], wantKey)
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
