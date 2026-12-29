package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWebhookConfigValidation(t *testing.T) {
	if _, err := parseConfigPayload(""); err == nil {
		t.Fatal("empty config must fail")
	}
	if _, err := parseConfigPayload(`{"instances":[]}`); err == nil {
		t.Fatal("empty instances must fail")
	}
	bad := []string{
		`{"instances":[{"name":"a","app_id":"1"}]}`,
		`{"instances":[{"name":"a","app_secret":"s"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s","path":"no-slash"}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s","port":70000}]}`,
		`{"instances":[{"name":"a","app_id":"1","app_secret":"s","host":"127.0.0.1","port":6196},{"name":"b","app_id":"2","app_secret":"s","host":"127.0.0.1","port":6196}]}`,
	}
	for _, c := range bad {
		if _, err := parseConfigPayload(c); err == nil {
			t.Fatalf("expected error for %s", c)
		}
	}
	insts, err := parseConfigPayload(`{"instances":[{"name":"w","appid":"id","secret":"sec","callback_server_host":"127.0.0.1","port":"6196"}]}`)
	if err != nil {
		t.Fatalf("alias config: %v", err)
	}
	if insts[0].AppID != "id" || insts[0].AppSecret != "sec" || insts[0].Host != "127.0.0.1" || insts[0].Port != 6196 || insts[0].Path != "/astrbot-qo-webhook/callback" {
		t.Fatalf("parsed=%+v", insts[0])
	}
}

func newTestWebhookInstance(t *testing.T, secret string) (*webhookInstance, *pluginAdapter) {
	t.Helper()
	a := newPluginAdapter()
	cfg := InstanceConfig{Name: "w", AppID: "app-1", AppSecret: secret, Host: "127.0.0.1", Port: 0, Path: "/cb"}
	in := newWebhookInstance(cfg, a)
	in.setOnline(true, "", "app-1")
	return in, a
}

func signedRequest(t *testing.T, secret, timestamp string, body []byte) *http.Request {
	t.Helper()
	sig, err := signQQWebhook(secret, timestamp, body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(body))
	req.Header.Set("X-Signature-Timestamp", timestamp)
	req.Header.Set("X-Signature-Ed25519", sig)
	return req
}

func TestWebhookSignatureAndChallenge(t *testing.T) {
	secret := "test-secret"
	ts := "1700000000"
	body := []byte(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{}}`)
	sig, err := signQQWebhook(secret, ts, body)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyQQWebhookSignature(secret, ts, sig, body) {
		t.Fatal("valid signature rejected")
	}
	if verifyQQWebhookSignature(secret, ts, sig, append(body, ' ')) {
		t.Fatal("tampered body accepted")
	}
	if verifyQQWebhookSignature("other", ts, sig, body) {
		t.Fatal("wrong secret accepted")
	}
	if verifyQQWebhookSignature(secret, "", sig, body) || verifyQQWebhookSignature(secret, ts, "zz", body) {
		t.Fatal("missing/malformed signature accepted")
	}

	in, _ := newTestWebhookInstance(t, secret)
	validation := []byte(`{"op":13,"d":{"event_ts":"1700000000","plain_token":"token_abc-123"}}`)
	rec := httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(validation)))
	if rec.Code != http.StatusOK {
		t.Fatalf("validation status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["plain_token"] != "token_abc-123" {
		t.Fatalf("validation response=%v", resp)
	}
	wantSig, _ := signQQWebhook(secret, "1700000000", []byte("token_abc-123"))
	if resp["signature"] != wantSig {
		t.Fatalf("signature mismatch: got %q want %q", resp["signature"], wantSig)
	}

	// Invalid validation payload -> 400.
	bad := httptest.NewRecorder()
	in.handleWebhook(bad, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader([]byte(`{"op":13,"d":{"event_ts":"x","plain_token":"a"}}`))))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad validation status=%d", bad.Code)
	}
}

func TestWebhookEventFlowSecurityAndDedup(t *testing.T) {
	secret := "test-secret"
	in, a := newTestWebhookInstance(t, secret)

	eventBody := []byte(`{"id":"evt-1","op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{
		"id":"m-1","content":"hi","group_openid":"g-1","timestamp":"1700000000",
		"author":{"member_openid":"u-1","member_nickname":"Alice"}
	}}`)
	// Missing signature -> 401, no event.
	rec := httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(eventBody)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing signature status=%d", rec.Code)
	}
	if len(a.Poll()) != 0 {
		t.Fatal("unsigned event must not be enqueued")
	}
	// Invalid signature -> 401.
	req := httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(eventBody))
	req.Header.Set("X-Signature-Timestamp", "1700000000")
	req.Header.Set("X-Signature-Ed25519", strings.Repeat("00", 64))
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status=%d", rec.Code)
	}
	// Valid signature -> 200 opcode 12 and event queued.
	nowTS := strconv.FormatInt(time.Now().Unix(), 10)
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, signedRequest(t, secret, nowTS, eventBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"opcode":12`) {
		t.Fatalf("valid event status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := a.Poll()
	if len(calls) != 1 {
		t.Fatalf("expected one queued event, got %d", len(calls))
	}
	var callPayload map[string]any
	if err := json.Unmarshal(calls[0].Payload, &callPayload); err != nil {
		t.Fatal(err)
	}
	if callPayload["action"] != "event" {
		t.Fatalf("payload=%v", callPayload)
	}
	evJSON, _ := json.Marshal(callPayload["event"])
	if !strings.Contains(string(evJSON), `"message_id":"m-1"`) || !strings.Contains(string(evJSON), `"bot_id":"app-1"`) || !strings.Contains(string(evJSON), `"group_id":"g-1"`) {
		t.Fatalf("event=%s", evJSON)
	}
	// Duplicate event id -> ack without queueing.
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, signedRequest(t, secret, nowTS, eventBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate status=%d", rec.Code)
	}
	if len(a.Poll()) != 0 {
		t.Fatal("duplicate event must be dropped")
	}
	// Content-Type method check.
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodGet, "/cb", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status=%d", rec.Code)
	}
	// Body limit.
	big := bytes.Repeat([]byte("a"), maxWebhookBodyBytes+100)
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", bytes.NewReader(big)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize body status=%d", rec.Code)
	}
	// Invalid JSON.
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", strings.NewReader("not json")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status=%d", rec.Code)
	}
}

func TestWebhookSendREST(t *testing.T) {
	var mu sync.Mutex
	var captured string
	auth := ""
	tokenCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		switch r.URL.Path {
		case "/token":
			mu.Lock()
			tokenCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 7200})
		case "/v2/groups/g-1/messages":
			mu.Lock()
			captured = buf.String()
			auth = r.Header.Get("Authorization")
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent-1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldToken, oldBase := qqTokenURL, qqAPIBaseURL
	qqTokenURL, qqAPIBaseURL = srv.URL+"/token", srv.URL
	defer func() { qqTokenURL, qqAPIBaseURL = oldToken, oldBase }()

	defaultAdapter = newPluginAdapter()
	if err := defaultAdapter.Start([]byte(`{"instances":[{"name":"w","app_id":"app-1","app_secret":"sec","host":"127.0.0.1","port":0}]}`)); err != nil {
		t.Fatal(err)
	}
	defer defaultAdapter.Stop("cleanup")
	// Drain bot_connected.
	time.Sleep(10 * time.Millisecond)
	_ = defaultAdapter.Poll()

	in, _ := defaultAdapter.instanceForBot("app-1")
	in.client.setScene("g-1", "group")
	sent, err := defaultAdapter.Send([]byte(`{"bot_id":"app-1","target":{"type":"group","group_id":"g-1"},"message":{"segments":[{"type":"text","data":{"text":"hello"}}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "sent-1" {
		t.Fatalf("sent=%+v", sent)
	}
	mu.Lock()
	defer mu.Unlock()
	if auth != "QQBot tok" || !strings.Contains(captured, `"content":"hello"`) || !strings.Contains(captured, `"msg_type":0`) {
		t.Fatalf("captured auth=%q body=%s", auth, captured)
	}
	if tokenCalls == 0 {
		t.Fatal("token endpoint not used")
	}
}

func TestWebhookLifecycleAndHandleCall(t *testing.T) {
	defaultAdapter = newPluginAdapter()
	reg := handleCall("plugin.register", "")
	if !strings.Contains(reg, `"name":"qqofficial_webhook"`) || !strings.Contains(reg, `"kind":"adapter"`) {
		t.Fatalf("register=%s", reg)
	}
	if res := handleCall("adapter.validate", `{}`); !strings.Contains(res, "error") {
		t.Fatalf("validate should fail: %s", res)
	}
	cfg := `{"instances":[{"name":"w","app_id":"app-1","app_secret":"sec","host":"127.0.0.1","port":0,"path":"/cb"}]}`
	if res := handleCall("adapter.validate", cfg); res != `{"ok":true}` {
		t.Fatalf("validate=%s", res)
	}
	if res := handleCall("adapter.start", cfg); res != `{"result":"ok"}` {
		t.Fatalf("start=%s", res)
	}
	calls := defaultAdapter.Poll()
	foundConnected := false
	for _, c := range calls {
		var p map[string]any
		_ = json.Unmarshal(c.Payload, &p)
		if p["action"] == "bot_connected" && p["bot_id"] == "app-1" {
			foundConnected = true
		}
	}
	if !foundConnected {
		t.Fatalf("start did not emit bot_connected: %+v", calls)
	}
	// Double start must fail.
	if res := handleCall("adapter.start", cfg); !strings.Contains(res, "error") {
		t.Fatalf("second start should error: %s", res)
	}
	// get_status should report the bound ephemeral address.
	apiRes := handleCall("adapter.api", `{"bot_id":"app-1","action":"get_status","params":{}}`)
	if !strings.Contains(apiRes, `"address":"127.0.0.1:`) || !strings.Contains(apiRes, `"path":"/cb"`) {
		t.Fatalf("get_status=%s", apiRes)
	}
	if res := handleCall("adapter.api", `{"bot_id":"app-1","action":"delete_msg","params":{}}`); !strings.Contains(res, "not supported") {
		t.Fatalf("delete_msg=%s", res)
	}
	if res := handleCall("adapter.poll", ""); res != `{"host":[]}` {
		t.Fatalf("empty poll=%s", res)
	}
	var stopResp struct {
		Result string     `json:"result"`
		Host   []HostCall `json:"host"`
	}
	if err := json.Unmarshal([]byte(handleCall("adapter.stop", `{"reason":"test"}`)), &stopResp); err != nil {
		t.Fatal(err)
	}
	if stopResp.Result != "ok" || len(stopResp.Host) == 0 {
		t.Fatalf("stop response=%+v", stopResp)
	}
	// Instances should be empty after stop.
	if res := handleCall("adapter.instances", ""); res != "[]" {
		t.Fatalf("instances after stop=%s", res)
	}
}
