package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestWebchatHistoryPersistenceBounded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "history.json")
	cfg := InstanceConfig{Name: "webchat", Host: "127.0.0.1", Port: 18080, HistoryPath: path, MaxHistory: 3}
	normalizeInstance(&cfg, 0)
	c := newWebchatClient(cfg)
	for i := 0; i < 5; i++ {
		_, _, err := c.acceptIncoming(webchatIncoming{ConversationID: "c1", UserID: "u1", Text: "msg " + itoa(i+1)})
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("history file not written: %v", err)
	}
	var saved []map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved) != 3 {
		t.Fatalf("bad persisted history: len=%d err=%v", len(saved), err)
	}
	if saved[0]["text"] != "msg 3" || saved[2]["text"] != "msg 5" {
		t.Fatalf("history not bounded in order: %v", saved)
	}
	c2 := newWebchatClient(cfg)
	if len(c2.history) != 3 || c2.history[2]["text"] != "msg 5" {
		t.Fatalf("history not reloaded: %+v", c2.history)
	}
}

func TestWebchatUploadDownloadAndAttachmentSegments(t *testing.T) {
	dir := t.TempDir()
	cfg := InstanceConfig{Name: "webchat", Host: "127.0.0.1", Port: 18080, Token: "tok", MediaDir: dir, MaxUploadBytes: 32}
	normalizeInstance(&cfg, 0)
	c := newWebchatClient(cfg)
	var got []EventPayload
	c.onEvent = func(ev EventPayload) { got = append(got, ev) }
	srv := httptest.NewServer(c.handler())
	defer srv.Close()

	// Multipart upload.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, _ := mw.CreateFormFile("file", "hello.txt")
	_, _ = part.Write([]byte("hello attachment"))
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("upload status=%d body=%s", resp.StatusCode, raw)
	}
	up := decodeMap(t, string(raw))
	att, _ := up["attachment"].(map[string]any)
	if att == nil || att["id"] == "" || att["mime"] == "" || att["url"] == "" {
		t.Fatalf("bad upload response: %v", up)
	}
	urlPath, _ := att["url"].(string)
	if _, err := os.Stat(filepath.Join(dir, att["id"].(string))); err != nil {
		t.Fatalf("media not persisted: %v", err)
	}

	// Unauthorized download rejected; authorized download returns bytes.
	if resp, _ := http.Get(srv.URL + urlPath); resp.StatusCode != 401 {
		t.Fatalf("expected 401, got %d", resp.StatusCode)
	}
	dreq, _ := http.NewRequest(http.MethodGet, srv.URL+urlPath+"?download=1", nil)
	dreq.Header.Set("Authorization", "Bearer tok")
	dresp, err := http.DefaultClient.Do(dreq)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(dresp.Body)
	_ = dresp.Body.Close()
	if dresp.StatusCode != 200 || string(data) != "hello attachment" || !strings.Contains(dresp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("bad download: status=%d data=%q cd=%q", dresp.StatusCode, data, dresp.Header.Get("Content-Disposition"))
	}

	// Too large upload rejected.
	var buf2 bytes.Buffer
	mw2 := multipart.NewWriter(&buf2)
	p2, _ := mw2.CreateFormFile("file", "big.bin")
	_, _ = p2.Write(bytes.Repeat([]byte("x"), 40))
	_ = mw2.Close()
	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/upload", &buf2)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	req2.Header.Set("Authorization", "Bearer tok")
	resp2, _ := http.DefaultClient.Do(req2)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized upload, got %d", resp2.StatusCode)
	}

	// Incoming top-level attachment metadata is stored and exposed as URL segment.
	body := `{"conversation_id":"c1","user_id":"u1","text":"see file","attachments":[{"data":"aGVsbG8=","name":"a.txt","mime":"text/plain"}]}`
	sreq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/send", strings.NewReader(body))
	sreq.Header.Set("Authorization", "Bearer tok")
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil {
		t.Fatal(err)
	}
	_ = sresp.Body.Close()
	if sresp.StatusCode != 200 || len(got) != 1 {
		t.Fatalf("send with attachment: status=%d events=%d", sresp.StatusCode, len(got))
	}
	segs := got[0].Message.Segments
	if len(segs) != 2 || segs[0].Type != "text" || segs[1].Type != "file" || segs[1].Attach == nil {
		t.Fatalf("bad attachment segments: %+v", segs)
	}
	if segs[1].Attach.URL == "" || segs[1].Attach.Name != "a.txt" || len(segs[1].Attach.Data) != 0 {
		t.Fatalf("bad attachment metadata: %+v", segs[1].Attach)
	}
	// Outbound attachment bytes become downloadable metadata too.
	a := newPluginAdapter()
	a.clients = []*webchatClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true
	out := `{"target":{"type":"private","user_id":"u1"},"message":{"segments":[{"type":"text","data":{"text":"reply"}},{"type":"file","attachment":{"data":"b3V0","name":"out.bin","mime":"application/octet-stream"}}]}}`
	if _, err := a.Send([]byte(out)); err != nil {
		t.Fatal(err)
	}
	last := c.history[len(c.history)-1]
	msgs := last["message"].(map[string]any)["segments"].([]Segment)
	oatt := msgs[1].Attach
	if oatt == nil || oatt.URL == "" || oatt.Name != "out.bin" || len(oatt.Data) != 0 {
		t.Fatalf("bad outbound attachment: %+v", oatt)
	}
}

func TestWebchatDeleteSSEAndStreaming(t *testing.T) {
	cfg := InstanceConfig{Name: "webchat", Host: "127.0.0.1", Port: 18080, HistoryPath: filepath.Join(t.TempDir(), "h.json")}
	normalizeInstance(&cfg, 0)
	c := newWebchatClient(cfg)
	a := newPluginAdapter()
	a.clients = []*webchatClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true
	srv := httptest.NewServer(c.handler())
	defer srv.Close()

	_, _, err := c.acceptIncoming(webchatIncoming{ConversationID: "c1", UserID: "u1", Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := a.Send([]byte(`{"target":{"type":"private","user_id":"u1"},"message":"bot reply"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.history) != 2 {
		t.Fatalf("history len=%d", len(c.history))
	}
	// delete_msg without message_id stays an error; with id removes history.
	if _, err := a.API([]byte(`{"action":"delete_msg"}`)); err == nil {
		t.Fatal("expected missing message_id error")
	}
	res, err := a.API([]byte(`{"action":"delete_msg","params":{"message_id":"` + sent.MessageID + `"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["deleted"] != true || len(c.history) != 1 {
		t.Fatalf("delete failed: res=%v history=%d", res, len(c.history))
	}

	// SSE receives initial event and streaming chunks.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("bad content type: %s", resp.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(resp.Body)
	readUntil := func(substr string) string {
		var acc strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("sse read failed before %q: %v (got %q)", substr, err, acc.String())
			}
			acc.WriteString(line)
			if strings.Contains(acc.String(), substr) {
				return acc.String()
			}
		}
	}
	readUntil("event: connected")
	if _, err := a.API([]byte(`{"action":"stream_chunk","params":{"conversation_id":"c1","stream_id":"s1","delta":"hel"}}`)); err != nil {
		t.Fatal(err)
	}
	chunk := readUntil("hel")
	if !strings.Contains(chunk, "event: stream_chunk") || !strings.Contains(chunk, `"stream_id":"s1"`) {
		t.Fatalf("bad SSE chunk: %q", chunk)
	}
	if _, err := a.API([]byte(`{"action":"stream_chunk","params":{"conversation_id":"c1","stream_id":"s1","delta":"lo","done":true}}`)); err != nil {
		t.Fatal(err)
	}
	doneChunk := readUntil(`"done":true`)
	if !strings.Contains(doneChunk, "event: stream_chunk") {
		t.Fatalf("bad SSE done chunk: %q", doneChunk)
	}
}
