package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLarkConfigValidation(t *testing.T) {
	if _, err := parseConfigPayload(""); err == nil {
		t.Fatal("empty config must fail")
	}
	if _, err := parseConfigPayload(`{"instances":[]}`); err == nil {
		t.Fatal("empty instances must fail")
	}
	bad := []string{
		`{"instances":[{"name":"a","app_id":"1"}]}`,
		`{"instances":[{"name":"a","app_secret":"s"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s","domain":"ftp://x"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s","path":"bad"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s","port":70000}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s"},{"name":"a","app_id":"2","app_secret":"s"}]}`,
	}
	for _, c := range bad {
		if _, err := parseConfigPayload(c); err == nil {
			t.Fatalf("expected error for %s", c)
		}
	}
	insts, err := parseConfigPayload(`{"instances":[{"name":"feishu","appid":"cli_1","secret":"sec","lark_verification_token":"vt","lark_encrypt_key":"ek","port":"9000"}]}`)
	if err != nil {
		t.Fatalf("alias config: %v", err)
	}
	c := insts[0]
	if c.AppID != "cli_1" || c.AppSecret != "sec" || c.VerificationToken != "vt" || c.EncryptKey != "ek" || c.Port != 9000 {
		t.Fatalf("parsed=%+v", c)
	}
	if c.Host != "0.0.0.0" || c.Path != defaultLarkPath || c.domainURL() != defaultLarkDomain || c.botID() != "cli_1" {
		t.Fatalf("defaults wrong: %+v", c)
	}
	if _, err := parseConfigPayload(`{"instances":[{"name":"l","app_id":"a","app_secret":"s","domain":"https://open.larksuite.com/"}]}`); err != nil {
		t.Fatalf("larksuite domain: %v", err)
	}
	if _, err := parseConfigPayload(`{"adapters":{"lark":{"instances":[{"name":"x","app_id":"a","app_secret":"s"}]}}}`); err != nil {
		t.Fatalf("envelope config: %v", err)
	}
}

func TestConvertLarkTextEvent(t *testing.T) {
	payload := map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "evt-1", "event_type": "im.message.receive_v1", "token": "vt"},
		"event": map[string]any{
			"sender": map[string]any{
				"sender_type": "user",
				"sender_id":   map[string]any{"open_id": "ou_user1"},
			},
			"message": map[string]any{
				"message_id":   "om_1",
				"chat_id":      "oc_1",
				"chat_type":    "group",
				"message_type": "text",
				"content":      `{"text":"@_user_1 hi @_user_2"}`,
				"create_time":  "1700000000000",
				"parent_id":    "om_parent",
				"mentions": []any{
					map[string]any{"key": "@_user_1", "id": map[string]any{"open_id": "ou_bot"}, "name": "Bot"},
					map[string]any{"key": "@_user_2", "id": map[string]any{"open_id": "ou_bob"}, "name": "Bob"},
				},
			},
		},
	}
	ev, ok := convertLarkEvent(payload, "cli_1", "ou_bot", 123)
	if !ok || ev == nil {
		t.Fatal("event should convert")
	}
	if ev.MessageType != "group" || ev.GroupID != "oc_1" || ev.UserID != "ou_user1" || ev.Sender.Nickname != "ou_user1" {
		t.Fatalf("routing fields: %+v", ev)
	}
	if ev.MessageID != "om_1" || ev.Time != 1700000000 || ev.BotID != "cli_1" || ev.Type != "message.group" {
		t.Fatalf("identity fields: %+v", ev)
	}
	if !ev.IsToMe || ev.QuoteID != "om_parent" {
		t.Fatalf("expected IsToMe and quote: %+v", ev)
	}
	if strings.Contains(ev.Text, "@Bot") || strings.Contains(ev.Text, "ou_bot") || !strings.Contains(ev.Text, "hi") || !strings.Contains(ev.Text, "@Bob") {
		t.Fatalf("unexpected text %q", ev.Text)
	}
	var types []string
	for _, s := range ev.Message.Segments {
		types = append(types, s.Type)
		if s.Type == "reply" && s.Data["id"] != "om_parent" {
			t.Fatalf("reply segment=%+v", s)
		}
		if s.Type == "at" && s.Data["qq"] == "ou_bot" {
			t.Fatal("bot self mention must be stripped")
		}
	}
	joined := strings.Join(types, ",")
	if !strings.Contains(joined, "reply") || !strings.Contains(joined, "at") || !strings.Contains(joined, "text") {
		t.Fatalf("segments=%v", types)
	}

	// Self / app messages filtered.
	payload["event"].(map[string]any)["sender"].(map[string]any)["sender_id"] = map[string]any{"open_id": "ou_bot"}
	if _, ok := convertLarkEvent(payload, "cli_1", "ou_bot", 1); ok {
		t.Fatal("self message must be filtered")
	}
	payload["event"].(map[string]any)["sender"].(map[string]any)["sender_type"] = "app"
	payload["event"].(map[string]any)["sender"].(map[string]any)["sender_id"] = map[string]any{"open_id": "ou_other_app"}
	if _, ok := convertLarkEvent(payload, "cli_1", "ou_bot", 1); ok {
		t.Fatal("app sender must be filtered")
	}
	// Non-message event ignored.
	delete(payload, "event")
	delete(payload, "header")
	payload["header"] = map[string]any{"event_type": "im.chat.member.user.added_v1"}
	if _, ok := convertLarkEvent(payload, "cli_1", "ou_bot", 1); ok {
		t.Fatal("other event type must be ignored")
	}
}

func TestConvertLarkPostPrivateAndMedia(t *testing.T) {
	payload := map[string]any{
		"header": map[string]any{"event_type": "im.message.receive_v1"},
		"event": map[string]any{
			"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_u"}},
			"message": map[string]any{
				"message_id":   "om_2",
				"chat_id":      "oc_private",
				"chat_type":    "p2p",
				"message_type": "post",
				"content":      `{"title":"Title","content":[[{"tag":"text","text":"line"}],[{"tag":"at","user_id":"ou_b"},{"tag":"a","text":"link","href":"https://example.com"},{"tag":"img","image_key":"img_1"}]]}`,
				"create_time":  "1700000000",
			},
		},
	}
	ev, ok := convertLarkEvent(payload, "cli_1", "ou_bot", 0)
	if !ok {
		t.Fatal("post event should convert")
	}
	if ev.MessageType != "private" || ev.GroupID != "" || !ev.IsToMe || ev.Time != 1700000000 {
		t.Fatalf("private fields: %+v", ev)
	}
	if !strings.Contains(ev.Text, "Title") || !strings.Contains(ev.Text, "line") || !strings.Contains(ev.Text, "link(https://example.com)") {
		t.Fatalf("post text=%q", ev.Text)
	}
	sawImage, sawAt := false, false
	for _, s := range ev.Message.Segments {
		if s.Type == "image" && s.Data["file_key"] == "img_1" {
			sawImage = true
		}
		if s.Type == "at" && s.Data["qq"] == "ou_b" {
			sawAt = true
		}
	}
	if !sawImage || !sawAt {
		t.Fatalf("post segments=%+v", ev.Message.Segments)
	}
	// Image message.
	imgPayload := map[string]any{
		"header": map[string]any{"event_type": "im.message.receive_v1"},
		"event": map[string]any{
			"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_u"}},
			"message": map[string]any{
				"message_id": "om_3", "chat_id": "oc_g", "chat_type": "group", "message_type": "image",
				"content": `{"image_key":"img_2"}`,
			},
		},
	}
	ev, ok = convertLarkEvent(imgPayload, "cli_1", "", 77)
	if !ok || ev.Text != "" || ev.RawMessage == "" || ev.Time != 77 {
		t.Fatalf("image event=%+v ok=%v", ev, ok)
	}
	if len(ev.Message.Segments) == 0 || ev.Message.Segments[0].Type != "image" || ev.Message.Segments[0].Data["file_key"] != "img_2" {
		t.Fatalf("image segments=%+v", ev.Message.Segments)
	}
}

func TestLarkOutgoingBuild(t *testing.T) {
	msg, err := parseOutgoingMessage(json.RawMessage(`{"segments":[{"type":"reply","data":{"id":"om_0"}},{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"qq":"ou_1"}},{"type":"image","data":{"url":"https://example.com/a.png"}},{"type":"image","data":{"image_key":"img_k"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	text, reply, images := buildLarkText(msg.Segments)
	if text != `hi <at user_id="ou_1"></at>` || reply != "om_0" || len(images) != 2 || images[0].url != "https://example.com/a.png" || images[1].key != "img_k" {
		t.Fatalf("text=%q reply=%q images=%+v", text, reply, images)
	}
}

func larkSign(encryptKey, timestamp, nonce string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(timestamp))
	h.Write([]byte(nonce))
	h.Write([]byte(encryptKey))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func larkEncrypt(t *testing.T, encryptKey string, plain []byte) string {
	t.Helper()
	key := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal(err)
	}
	iv := []byte("0123456789abcdef")
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(append([]byte{}, plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return base64.StdEncoding.EncodeToString(append(append([]byte{}, iv...), out...))
}

func newTestLarkInstance(t *testing.T, cfg InstanceConfig) (*larkInstance, *pluginAdapter) {
	t.Helper()
	a := newPluginAdapter()
	in := newLarkInstance(cfg, a)
	in.setOnline(true, cfg.BotOpenID, cfg.botID())
	return in, a
}

func TestLarkWebhookSecurityEncryptionAndChallenge(t *testing.T) {
	encKey := "test-encrypt-key"
	cfg := InstanceConfig{Name: "l", AppID: "cli_1", AppSecret: "sec", VerificationToken: "vt", EncryptKey: encKey, Domain: defaultLarkDomain, Host: "127.0.0.1", Path: "/cb", BotOpenID: "ou_bot"}
	in, a := newTestLarkInstance(t, cfg)

	// Challenge with encryption + signature.
	plainChallenge := []byte(`{"type":"url_verification","challenge":"ch-123","token":"vt"}`)
	encrypted := larkEncrypt(t, encKey, plainChallenge)
	challengeBody := []byte(`{"encrypt":"` + encrypted + `"}`)
	ts, nonce := "1700000000", "n1"
	req := httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(challengeBody))
	req.Header.Set("X-Lark-Request-Timestamp", ts)
	req.Header.Set("X-Lark-Request-Nonce", nonce)
	req.Header.Set("X-Lark-Signature", larkSign(encKey, ts, nonce, challengeBody))
	rec := httptest.NewRecorder()
	in.handleWebhook(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"challenge":"ch-123"`) {
		t.Fatalf("challenge status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Encrypt key configured but missing signature headers -> 401.
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(challengeBody)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing signature status=%d", rec.Code)
	}
	// Bad signature -> 401.
	req = httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(challengeBody))
	req.Header.Set("X-Lark-Request-Timestamp", ts)
	req.Header.Set("X-Lark-Request-Nonce", nonce)
	req.Header.Set("X-Lark-Signature", strings.Repeat("00", 32))
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status=%d", rec.Code)
	}
	// Valid signature but wrong token -> 401.
	badTokenPlain := []byte(`{"type":"url_verification","challenge":"x","token":"wrong"}`)
	badTokenBody := []byte(`{"encrypt":"` + larkEncrypt(t, encKey, badTokenPlain) + `"}`)
	req = httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(badTokenBody))
	req.Header.Set("X-Lark-Request-Timestamp", ts)
	req.Header.Set("X-Lark-Request-Nonce", nonce)
	req.Header.Set("X-Lark-Signature", larkSign(encKey, ts, nonce, badTokenBody))
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "verification token") {
		t.Fatalf("bad token status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Encrypted message event -> queued.
	eventPlain := []byte(`{"schema":"2.0","header":{"event_id":"evt-enc-1","event_type":"im.message.receive_v1","token":"vt"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"ou_u"}},"message":{"message_id":"om_enc","chat_id":"oc_1","chat_type":"group","message_type":"text","content":"{\"text\":\"secret\"}","create_time":"1700000000000"}}}`)
	eventBody := []byte(`{"encrypt":"` + larkEncrypt(t, encKey, eventPlain) + `"}`)
	req = httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(eventBody))
	req.Header.Set("X-Lark-Request-Timestamp", ts)
	req.Header.Set("X-Lark-Request-Nonce", nonce)
	req.Header.Set("X-Lark-Signature", larkSign(encKey, ts, nonce, eventBody))
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("encrypted event status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := a.Poll()
	if len(calls) != 1 || !strings.Contains(string(calls[0].Payload), `"message_id":"om_enc"`) {
		t.Fatalf("queued calls=%+v", calls)
	}
	// Duplicate event_id -> ack 200 but no new event.
	req = httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(eventBody))
	req.Header.Set("X-Lark-Request-Timestamp", ts)
	req.Header.Set("X-Lark-Request-Nonce", nonce)
	req.Header.Set("X-Lark-Signature", larkSign(encKey, ts, nonce, eventBody))
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, req)
	if rec.Code != http.StatusOK || len(a.Poll()) != 0 {
		t.Fatalf("duplicate handling failed status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Method / invalid JSON / body size.
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodGet, "/cb", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", strings.NewReader("not json")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status=%d", rec.Code)
	}
	big := bytes.Repeat([]byte("a"), maxWebhookBodyBytes+10)
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(big)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize status=%d", rec.Code)
	}
}

func TestLarkWebhookWithoutEncryptTokenCheck(t *testing.T) {
	cfg := InstanceConfig{Name: "l", AppID: "cli_1", AppSecret: "sec", VerificationToken: "vt", Host: "127.0.0.1", Path: "/cb"}
	in, a := newTestLarkInstance(t, cfg)
	// Plain url_verification with correct token.
	body := []byte(`{"type":"url_verification","challenge":"plain-ch","token":"vt"}`)
	rec := httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(body)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"challenge":"plain-ch"`) {
		t.Fatalf("plain challenge status=%d body=%s", rec.Code, rec.Body.String())
	}
	// Encrypted payload without encrypt_key config -> 400.
	body = []byte(`{"encrypt":"abc"}`)
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unexpected encrypt without key status=%d", rec.Code)
	}
	// Plain event with bad token -> 401.
	body = []byte(`{"header":{"event_id":"e1","event_type":"im.message.receive_v1","token":"bad"}}`)
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(body)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad token status=%d", rec.Code)
	}
	if len(a.Poll()) != 0 {
		t.Fatal("no event should be queued")
	}
}

func TestLarkSendREST(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	var uploaded bool
	var srvURL string
	failOpenIDOnce := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.RequestURI()+" auth="+r.Header.Get("Authorization")+" body="+string(buf))
		mu.Unlock()
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-tok", "expire": 7200})
		case r.URL.Path == "/open-apis/im/v1/messages" && r.URL.Query().Get("receive_id_type") == "chat_id" && strings.Contains(string(buf), "img_uploaded"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_sent_image"}})
		case r.URL.Path == "/open-apis/im/v1/messages" && r.URL.Query().Get("receive_id_type") == "chat_id":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_sent_group"}})
		case r.URL.Path == "/open-apis/im/v1/messages" && r.URL.Query().Get("receive_id_type") == "open_id":
			mu.Lock()
			fail := failOpenIDOnce
			failOpenIDOnce = false
			mu.Unlock()
			if fail {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 230001, "msg": "open_id invalid"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_sent_private"}})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages/") && strings.HasSuffix(r.URL.Path, "/reply"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_sent_reply"}})
		case r.URL.Path == "/open-apis/im/v1/images":
			mu.Lock()
			uploaded = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"image_key": "img_uploaded"}})
		case r.URL.Path == "/open-apis/im/v1/messages" && r.URL.Query().Get("receive_id_type") == "open_id" && strings.Contains(string(buf), "img_uploaded"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_sent_image"}})
		case r.URL.Path == "/open-apis/im/v1/messages" && strings.Contains(string(buf), "img_uploaded"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_sent_image"}})
		case r.URL.Path == "/open-apis/im/v1/messages/om_del":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/image.png":
			_, _ = w.Write([]byte("PNGDATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	defaultAdapter = newPluginAdapter()
	if err := defaultAdapter.Start([]byte(`{"instances":[{"name":"l","app_id":"cli_1","app_secret":"sec","domain":"` + srv.URL + `","host":"127.0.0.1","port":0,"path":"/cb"}]}`)); err != nil {
		t.Fatal(err)
	}
	defer defaultAdapter.Stop("cleanup")
	in, _ := defaultAdapter.instanceForBot("cli_1")
	_ = in

	// Group text + at + reply.
	sent, err := defaultAdapter.Send([]byte(`{"bot_id":"cli_1","target":{"type":"group","group_id":"oc_1"},"message":{"segments":[{"type":"reply","data":{"id":"om_prev"}},{"type":"text","data":{"text":"hello "}},{"type":"at","data":{"qq":"ou_x"}}]}}`))
	if err != nil || sent.MessageID != "om_sent_reply" {
		t.Fatalf("reply send: %+v %v", sent, err)
	}
	// Group create.
	sent, err = defaultAdapter.Send([]byte(`{"bot_id":"cli_1","target":{"type":"group","group_id":"oc_1"},"message":{"segments":[{"type":"text","data":{"text":"group"}}]}}`))
	if err != nil || sent.MessageID != "om_sent_group" {
		t.Fatalf("group send: %+v %v", sent, err)
	}
	// Private open_id failure retries with remembered chat_id.
	in.client.rememberPrivateChat("ou_u", "oc_private")
	sent, err = defaultAdapter.Send([]byte(`{"bot_id":"cli_1","target":{"type":"private","user_id":"ou_u"},"message":{"segments":[{"type":"text","data":{"text":"dm"}}]}}`))
	if err != nil || sent.MessageID != "om_sent_group" {
		t.Fatalf("private fallback send: %+v %v", sent, err)
	}
	// Image URL download + upload + send.
	sent, err = defaultAdapter.Send([]byte(`{"bot_id":"cli_1","target":{"type":"group","group_id":"oc_1"},"message":{"segments":[{"type":"image","data":{"url":"` + srvURL + `/image.png"}}]}}`))
	if err != nil || sent.MessageID != "om_sent_image" {
		t.Fatalf("image send: %+v %v", sent, err)
	}
	// delete_msg API.
	res := handleCall("adapter.api", `{"bot_id":"cli_1","action":"delete_msg","params":{"message_id":"om_del"}}`)
	if !strings.Contains(res, `"ok":true`) || !strings.Contains(res, `"message_id":"om_del"`) {
		t.Fatalf("delete_msg=%s", res)
	}

	mu.Lock()
	joined := strings.Join(requests, "\n")
	mu.Unlock()
	if !uploaded || !strings.Contains(joined, "img_uploaded") {
		t.Fatalf("image upload flow missing:\n%s", joined)
	}
	if !strings.Contains(joined, `\"text\":\"hello <at user_id=\\\"ou_x\\\"></at>\"`) {
		// check the raw content field exists with expected text
		if !strings.Contains(joined, "hello ") || !strings.Contains(joined, "ou_x") {
			t.Fatalf("reply text missing:\n%s", joined)
		}
	}
	if !strings.Contains(joined, "POST /open-apis/im/v1/messages/om_prev/reply") {
		t.Fatalf("reply endpoint missing:\n%s", joined)
	}
	if !strings.Contains(joined, "receive_id_type=open_id") || !strings.Contains(joined, "receive_id_type=chat_id") {
		t.Fatalf("private fallback missing:\n%s", joined)
	}
	if !strings.Contains(joined, "Authorization: Bearer") && !strings.Contains(joined, "auth=Bearer t-tok") {
		t.Fatalf("auth missing:\n%s", joined)
	}
	if !strings.Contains(joined, "DELETE /open-apis/im/v1/messages/om_del") {
		t.Fatalf("delete missing:\n%s", joined)
	}
	_ = mime.ErrInvalidMediaParameter
	_ = multipart.ErrMessageTooLarge
}

func TestLarkLifecycleAndHandleCall(t *testing.T) {
	defaultAdapter = newPluginAdapter()
	reg := handleCall("plugin.register", "")
	if !strings.Contains(reg, `"name":"lark"`) || !strings.Contains(reg, `"kind":"adapter"`) {
		t.Fatalf("register=%s", reg)
	}
	if res := handleCall("adapter.validate", `{}`); !strings.Contains(res, "error") {
		t.Fatalf("validate should fail: %s", res)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-tok", "expire": 7200})
		case "/open-apis/bot/v3/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"app_name": "MyBot", "open_id": "ou_bot", "app_id": "cli_1"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := `{"instances":[{"name":"l","app_id":"cli_1","app_secret":"sec","domain":"` + srv.URL + `","host":"127.0.0.1","port":0,"path":"/cb"}]}`
	if res := handleCall("adapter.validate", cfg); res != `{"ok":true}` {
		t.Fatalf("validate=%s", res)
	}
	if res := handleCall("adapter.start", cfg); res != `{"result":"ok"}` {
		t.Fatalf("start=%s", res)
	}
	// Wait for background login to populate bot identity and bot_connected event.
	deadline := time.Now().Add(3 * time.Second)
	gotConnected := false
	for time.Now().Before(deadline) && !gotConnected {
		for _, c := range defaultAdapter.Poll() {
			var p map[string]any
			_ = json.Unmarshal(c.Payload, &p)
			if p["action"] == "bot_connected" && p["bot_id"] == "cli_1" {
				gotConnected = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !gotConnected {
		t.Fatal("start did not emit bot_connected")
	}
	// login may still be in flight; poll until get_login_info shows nickname/open id.
	deadline = time.Now().Add(3 * time.Second)
	var loginRes string
	for time.Now().Before(deadline) {
		loginRes = handleCall("adapter.api", `{"bot_id":"cli_1","action":"get_login_info","params":{}}`)
		if strings.Contains(loginRes, "MyBot") && strings.Contains(loginRes, "ou_bot") {
			break
		}
		defaultAdapter.Poll()
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(loginRes, "MyBot") || !strings.Contains(loginRes, "ou_bot") {
		t.Fatalf("get_login_info=%s", loginRes)
	}
	statusRes := handleCall("adapter.api", `{"bot_id":"cli_1","action":"get_status","params":{}}`)
	if !strings.Contains(statusRes, `"address":"127.0.0.1:`) || !strings.Contains(statusRes, `"path":"/cb"`) || !strings.Contains(statusRes, `"online":true`) {
		t.Fatalf("get_status=%s", statusRes)
	}
	if res := handleCall("adapter.api", `{"bot_id":"cli_1","action":"delete_msg","params":{}}`); !strings.Contains(res, "requires") {
		t.Fatalf("delete_msg without id=%s", res)
	}
	if res := handleCall("adapter.api", `{"bot_id":"cli_1","action":"bogus","params":{}}`); !strings.Contains(res, "unsupported action") {
		t.Fatalf("bogus action=%s", res)
	}
	if res := handleCall("adapter.poll", ""); res != `{"host":[]}` {
		t.Fatalf("empty poll=%s", res)
	}
	stopResp := handleCall("adapter.stop", `{"reason":"test"}`)
	if !strings.Contains(stopResp, `"bot_disconnected"`) || !strings.Contains(stopResp, `"bot_id":"cli_1"`) {
		t.Fatalf("stop=%s", stopResp)
	}
	if res := handleCall("adapter.instances", ""); res != "[]" {
		t.Fatalf("instances after stop=%s", res)
	}
}
