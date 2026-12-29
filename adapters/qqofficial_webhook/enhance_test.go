package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWebhookInteractionAndReplayProtection(t *testing.T) {
	secret := "test-secret"
	in, a := newTestWebhookInstance(t, secret)
	nowTS := strconv.FormatInt(time.Now().Unix(), 10)
	body := []byte(`{"id":"evt-int-1","op":0,"t":"INTERACTION_CREATE","d":{
		"id":"int-1","type":11,"chat_type":2,"group_openid":"g-1","user_openid":"u-1",
		"message_id":"msg-1","timestamp":"1700000000000",
		"data":{"type":11,"resolved":{"button_id":"btn-7","button_data":"payload-ok","user_id":"u-1"}}
	}}`)
	rec := httptest.NewRecorder()
	in.handleWebhook(rec, signedRequest(t, secret, nowTS, body))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"opcode":12`) {
		t.Fatalf("interaction status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := a.Poll()
	if len(calls) != 1 {
		t.Fatalf("expected one interaction event, got %d", len(calls))
	}
	var payload map[string]any
	if err := json.Unmarshal(calls[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	evRaw, _ := json.Marshal(payload["event"])
	evJSON := string(evRaw)
	if !strings.Contains(evJSON, `"kind":"interaction"`) || !strings.Contains(evJSON, `"type":"interaction.button"`) ||
		!strings.Contains(evJSON, `"event_id":"evt-int-1"`) || !strings.Contains(evJSON, `"button_data":"payload-ok"`) ||
		!strings.Contains(evJSON, `"group_id":"g-1"`) || !strings.Contains(evJSON, `"user_id":"u-1"`) {
		t.Fatalf("interaction event wrong: %s", evJSON)
	}

	// Replaying the identical signed callback must be dropped.
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, signedRequest(t, secret, nowTS, body))
	if rec.Code != http.StatusOK || len(a.Poll()) != 0 {
		t.Fatalf("replay not dropped status=%d", rec.Code)
	}

	// An old timestamp outside the replay window is rejected even with a valid signature.
	oldTS := strconv.FormatInt(time.Now().Add(-2*time.Hour).Unix(), 10)
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, signedRequest(t, secret, oldTS, body))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("stale callback status=%d body=%s", rec.Code, rec.Body.String())
	}

	// respond_interaction calls PUT /interactions/{id}.
	var mu sync.Mutex
	var captured string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		mu.Lock()
		captured = r.Method + " " + r.URL.Path + " " + string(buf)
		mu.Unlock()
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 7200})
		case "/interactions/int-1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "int-1", "code": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldToken, oldBase := qqTokenURL, qqAPIBaseURL
	qqTokenURL, qqAPIBaseURL = srv.URL+"/token", srv.URL
	defer func() { qqTokenURL, qqAPIBaseURL = oldToken, oldBase }()
	a.instances = []*webhookInstance{in}
	a.started = true
	res, err := a.API([]byte(`{"bot_id":"app-1","action":"respond_interaction","params":{"interaction_id":"int-1","data":{"type":2}}} `))
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := res.(map[string]any); !ok || m["ok"] != true {
		t.Fatalf("respond_interaction result=%v", res)
	}
	mu.Lock()
	got := captured
	mu.Unlock()
	if !strings.Contains(got, "PUT /interactions/int-1") || !strings.Contains(got, `"code":0`) || !strings.Contains(got, `"type":2`) {
		t.Fatalf("respond_interaction request=%q", got)
	}
}

func TestWebhookMediaSendAndProfileEnrichment(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	profileCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path+" "+string(buf))
		mu.Unlock()
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 7200})
		case "/v2/groups/g-1/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"file_info": "fi-1"})
		case "/v2/groups/g-1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "sent-media"})
		case "/v2/users/u-1/info":
			mu.Lock()
			profileCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"username": "Alice", "role": "member"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldToken, oldBase := qqTokenURL, qqAPIBaseURL
	qqTokenURL, qqAPIBaseURL = srv.URL+"/token", srv.URL
	defer func() { qqTokenURL, qqAPIBaseURL = oldToken, oldBase }()

	cfg := InstanceConfig{Name: "w", AppID: "app-1", AppSecret: "secret", Host: "127.0.0.1", Port: 0, Path: "/cb"}
	a := newPluginAdapter()
	in := newWebhookInstance(cfg, a)
	in.setOnline(true, "bot", "app-1")
	a.instances = []*webhookInstance{in}
	a.started = true

	// Base64 file upload -> msg_type 7.
	sent, err := a.Send([]byte(`{"bot_id":"app-1","target":{"type":"group","group_id":"g-1"},"message":{"segments":[
		{"type":"text","data":{"text":"doc"}},
		{"type":"file","data":{"base64":"` + base64.StdEncoding.EncodeToString([]byte("PDFDATA")) + `","name":"a.pdf","mime":"application/pdf"}}
	]}}`))
	if err != nil || sent.MessageID != "sent-media" {
		t.Fatalf("media send: %+v %v", sent, err)
	}

	// Profile lookup cached across API calls.
	res, err := a.API([]byte(`{"bot_id":"app-1","action":"get_user_info","params":{"user_id":"u-1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["nickname"] != "Alice" {
		t.Fatalf("profile result=%v", res)
	}
	if _, err := a.API([]byte(`{"bot_id":"app-1","action":"get_user_info","params":{"user_id":"u-1"}}`)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	calls := profileCalls
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("profile cache calls=%d", calls)
	}

	// Inbound event with missing nickname is enriched via cached profile.
	nowTS := strconv.FormatInt(time.Now().Unix(), 10)
	eventBody := []byte(`{"id":"evt-enrich-1","op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{
		"id":"m-2","content":"hi","group_openid":"g-1","timestamp":"1700000000",
		"author":{"member_openid":"u-1"}
	}}`)
	rec := httptest.NewRecorder()
	in.handleWebhook(rec, signedRequest(t, "secret", nowTS, eventBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("event status=%d body=%s", rec.Code, rec.Body.String())
	}
	evCalls := a.Poll()
	if len(evCalls) != 1 {
		t.Fatalf("expected enriched event, got %d", len(evCalls))
	}
	var payload map[string]any
	_ = json.Unmarshal(evCalls[0].Payload, &payload)
	evRaw, _ := json.Marshal(payload["event"])
	if !strings.Contains(string(evRaw), `"nickname":"Alice"`) || !strings.Contains(string(evRaw), `"role":"member"`) {
		t.Fatalf("event not enriched: %s", evRaw)
	}

	mu.Lock()
	joined := strings.Join(requests, "\n")
	mu.Unlock()
	if !strings.Contains(joined, `"file_type":4`) || !strings.Contains(joined, `"file_data":"`+base64.StdEncoding.EncodeToString([]byte("PDFDATA"))+`"`) {
		t.Fatalf("media upload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msg_type":7`) || !strings.Contains(joined, `"file_info":"fi-1"`) || !strings.Contains(joined, `"content":"doc"`) {
		t.Fatalf("media message missing:\n%s", joined)
	}
	_ = context.Background()
}
