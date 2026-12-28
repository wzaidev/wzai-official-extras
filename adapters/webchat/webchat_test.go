package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func decodeMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad json %q: %v", s, err)
	}
	return m
}

func TestRegisterSchemaAndValidate(t *testing.T) {
	reg := decodeMap(t, handleCall("plugin.register", ""))
	if reg["name"] != "webchat" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
		t.Fatalf("unexpected register: %v", reg)
	}
	schema, _ := reg["schema"].(map[string]any)
	if schema == nil || schema["instance_fields"] == nil {
		t.Fatal("schema missing")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{}`)); res["error"] == nil {
		t.Fatal("expected instances required")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"w","port":70000}]}`)); res["error"] == nil {
		t.Fatal("expected port out of range")
	}
	ok := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"w1","host":"127.0.0.1","port":18080}]}`))
	if ok["ok"] != true {
		t.Fatalf("valid config rejected: %v", ok)
	}
}

func TestWebchatHTTPIncomingAndEventFields(t *testing.T) {
	cfg := InstanceConfig{Name: "webchat", Host: "127.0.0.1", Port: 18080}
	c := newWebchatClient(cfg)
	var got []EventPayload
	c.onEvent = func(ev EventPayload) { got = append(got, ev) }
	srv := httptest.NewServer(c.handler())
	defer srv.Close()

	body := `{"conversation_id":"conv-1","user_id":"u-1","username":"alice","text":"hello there"}`
	resp, err := http.Post(srv.URL+"/api/send", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d body %s", resp.StatusCode, raw)
	}
	res := decodeMap(t, string(raw))
	if res["ok"] != true || res["conversation_id"] != "conv-1" || res["message_id"] == "" {
		t.Fatalf("bad response: %v", res)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 event, got %d", len(got))
	}
	ev := got[0]
	if ev.Adapter != "webchat" || ev.BotID != "webchat" || ev.MessageType != "private" || ev.Type != "message.private" {
		t.Fatalf("bad routing: %+v", ev)
	}
	if ev.UserID != "u-1" || ev.GroupID != "" || ev.MessageID != res["message_id"] {
		t.Fatalf("bad ids: %+v", ev)
	}
	if ev.Sender.UserID != "u-1" || ev.Sender.Nickname != "alice" || ev.Sender.Role != "member" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	if ev.Text != "hello there" || ev.RawMessage != "hello there" || ev.Time <= 0 {
		t.Fatalf("bad text/time: %+v", ev)
	}
	if len(ev.Message.Segments) != 1 || ev.Message.Segments[0].Type != "text" || ev.Message.Segments[0].Data["text"] != "hello there" {
		t.Fatalf("bad segments: %+v", ev.Message)
	}

	// Message object with structured segments also works.
	body2 := `{"conversation_id":"conv-1","user_id":"u-1","message":{"segments":[{"type":"reply","data":{"id":"m0"}},{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"user_id":"u-2"}}]}}`
	resp, err = http.Post(srv.URL+"/api/message", "application/json", strings.NewReader(body2))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || len(got) != 2 {
		t.Fatalf("structured message failed: status=%d events=%d", resp.StatusCode, len(got))
	}
	if len(got[1].Message.Segments) != 3 || got[1].Message.Segments[0].Type != "reply" || got[1].Text != "hi @u-2" {
		t.Fatalf("bad structured event: %+v text=%q", got[1].Message, got[1].Text)
	}

	// Missing text errors.
	resp, _ = http.Post(srv.URL+"/api/send", "application/json", strings.NewReader(`{"user_id":"u-1"}`))
	_ = resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("expected 400 for empty message, got %d", resp.StatusCode)
	}

	// History includes the incoming messages.
	resp, _ = http.Get(srv.URL + "/api/history?conversation_id=conv-1")
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var hist struct {
		Messages []map[string]any `json:"messages"`
	}
	_ = json.Unmarshal(raw, &hist)
	if len(hist.Messages) != 2 || hist.Messages[0]["text"] != "hello there" {
		t.Fatalf("bad history: %s", raw)
	}
}

func TestWebchatTokenAuth(t *testing.T) {
	cfg := InstanceConfig{Name: "webchat", Host: "127.0.0.1", Port: 18080, Token: "sekret"}
	c := newWebchatClient(cfg)
	srv := httptest.NewServer(c.handler())
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/api/send", "application/json", strings.NewReader(`{"text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/send", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Authorization", "Bearer sekret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200 with bearer token, got %d", resp.StatusCode)
	}
}

func TestWebchatSendBroadcastOverWebSocket(t *testing.T) {
	cfg := InstanceConfig{Name: "webchat", Host: "127.0.0.1", Port: 18080, Token: "tok"}
	normalizeInstance(&cfg, 0)
	c := newWebchatClient(cfg)
	c.online = true
	a := newPluginAdapter()
	a.clients = []*webchatClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true
	srv := httptest.NewServer(c.handler())
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?token=tok&conversation_id=conv-1&user_id=u-1&username=alice"
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(3 * time.Second))

	if err := ws.WriteJSON(map[string]any{"text": "hello ws"}); err != nil {
		t.Fatal(err)
	}
	var userMsg, ack map[string]any
	for i := 0; i < 2; i++ {
		var m map[string]any
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		switch m["type"] {
		case "user_message":
			userMsg = m
		case "ack":
			ack = m
		}
	}
	if userMsg == nil || userMsg["text"] != "hello ws" || userMsg["user_id"] != "u-1" {
		t.Fatalf("bad user_message: %v", userMsg)
	}
	if ack == nil || ack["conversation"] != "conv-1" {
		t.Fatalf("bad ack: %v", ack)
	}

	// adapter.send broadcasts a bot reply to the WebSocket client and records history.
	sent, err := a.Send([]byte(`{"target":{"type":"private","user_id":"u-1"},"message":{"segments":[{"type":"text","data":{"text":"bot reply"}}]}}`))
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID == "" {
		t.Fatal("missing message id")
	}
	var botMsg map[string]any
	for {
		var m map[string]any
		if err := ws.ReadJSON(&m); err != nil {
			t.Fatalf("read bot msg: %v", err)
		}
		if m["type"] == "message" && m["from"] == "bot" {
			botMsg = m
			break
		}
	}
	if botMsg["text"] != "bot reply" || botMsg["conversation_id"] != "conv-1" || botMsg["message_id"] != sent.MessageID {
		t.Fatalf("bad bot broadcast: %v", botMsg)
	}
	segs, _ := botMsg["message"].(map[string]any)["segments"].([]any)
	if len(segs) != 1 || segs[0].(map[string]any)["type"] != "text" {
		t.Fatalf("bad bot segments: %v", botMsg["message"])
	}

	// API actions.
	status, err := a.API([]byte(`{"action":"get_status"}`))
	if err != nil {
		t.Fatal(err)
	}
	st := status.(map[string]any)
	if st["online"] != true || st["bot_id"] != "webchat" || st["clients"].(int) != 1 {
		t.Fatalf("bad status: %v", st)
	}
	login, _ := a.API([]byte(`{"action":"get_login_info"}`))
	if login.(map[string]any)["user_id"] != "webchat" {
		t.Fatalf("bad login: %v", login)
	}
	if _, err := a.API([]byte(`{"action":"delete_msg"}`)); err == nil {
		t.Fatal("expected delete_msg unsupported")
	}
	inst := a.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].Protocol != "webchat" {
		t.Fatalf("bad instances: %+v", inst)
	}
}

func TestWebchatStartStopAndPoll(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	a := newPluginAdapter()
	raw, _ := json.Marshal(map[string]any{"instances": []map[string]any{{
		"name": "w1", "host": "127.0.0.1", "port": port,
	}}})
	if err := a.Start(raw); err != nil {
		t.Fatalf("start: %v", err)
	}
	hostCalls := a.Poll()
	if len(hostCalls) != 1 || !strings.Contains(string(hostCalls[0].Payload), `"action":"bot_connected"`) {
		t.Fatalf("expected bot_connected, got %+v", hostCalls)
	}
	resp, err := http.Get("http://127.0.0.1:" + itoa(port) + "/api/health")
	if err != nil {
		t.Fatalf("health request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("bad health: %d %s", resp.StatusCode, body)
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
		if p["action"] == "bot_disconnected" && p["bot_id"] == "w1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing bot_disconnected: %+v", calls)
	}
	if res := decodeMap(t, handleCall("adapter.poll", "")); res["host"] == nil {
		t.Fatalf("adapter.poll missing host: %v", res)
	}
}

func itoa(n int) string {
	var buf [20]byte
	i := len(buf)
	if n == 0 {
		return "0"
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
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

var _ = bytes.NewReader
