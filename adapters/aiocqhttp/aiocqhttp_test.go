package main

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	if reg["name"] != "aiocqhttp" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
		t.Fatalf("unexpected register: %v", reg)
	}
	if _, ok := reg["schema"].(map[string]any); !ok {
		t.Fatal("schema missing")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{}`)); res["error"] == nil {
		t.Fatal("expected instances required")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"protocol":"ftp"}]}`)); res["error"] == nil {
		t.Fatal("expected protocol error")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"protocol":"ws","port":70000}]}`)); res["error"] == nil {
		t.Fatal("expected port error")
	}
	ok := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"ob1","protocol":"ws","host":"127.0.0.1","port":3001,"path":"/","token":"t","reconnect":true,"reconnect_interval":3000}]}`))
	if ok["ok"] != true {
		t.Fatalf("valid ws config rejected: %v", ok)
	}
	// Legacy AstrBot fields infer ws-reverse and defaults.
	insts, err := parseConfigPayload(`{"instances":[{"ws_reverse_host":"0.0.0.0","ws_reverse_port":6199,"ws_reverse_token":"rt"}]}`)
	if err != nil {
		t.Fatalf("legacy config rejected: %v", err)
	}
	if insts[0].Protocol != protocolWSReverse || insts[0].Host != "0.0.0.0" || insts[0].Port != 6199 || insts[0].Token != "rt" {
		t.Fatalf("bad legacy normalization: %+v", insts[0])
	}
	httpOK := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"protocol":"http","host":"127.0.0.1","port":18090,"path":"/onebot","api_base_url":"http://127.0.0.1:5700"}]}`))
	if httpOK["ok"] != true {
		t.Fatalf("valid http config rejected: %v", httpOK)
	}
}

func TestConvertOnebotEvents(t *testing.T) {
	raw := []byte(`{
		"post_type":"message","message_type":"group","sub_type":"normal","time":1700000000,
		"self_id":100,"user_id":200,"group_id":300,"group_name":"G","message_id":400,
		"sender":{"user_id":200,"nickname":"alice","card":"AliceCard","role":"admin"},
		"raw_message":"hi [CQ:at]",
		"message":[
			{"type":"reply","data":{"id":"399"}},
			{"type":"text","data":{"text":"hi "}},
			{"type":"at","data":{"qq":"100"}},
			{"type":"image","data":{"file":"https://e/a.png","url":"https://e/a.png"}}
		]
	}`)
	ev := convertOnebotEvent(raw, "", 1800000000)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "aiocqhttp" || ev.BotID != "100" || ev.MessageType != "group" || ev.Type != "message.group" {
		t.Fatalf("bad routing: %+v", ev)
	}
	if ev.GroupID != "300" || ev.GroupName != "G" || ev.UserID != "200" || ev.MessageID != "400" {
		t.Fatalf("bad ids: %+v", ev)
	}
	if ev.Time != 1700000000 || ev.SubType != "normal" {
		t.Fatalf("bad time/subtype: %+v", ev)
	}
	if ev.Sender.UserID != "200" || ev.Sender.Nickname != "alice" || ev.Sender.Card != "AliceCard" || ev.Sender.Role != "admin" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	if ev.Message == nil || len(ev.Message.Segments) != 4 || ev.Message.Segments[0].Type != "reply" || ev.Message.Segments[1].Type != "text" || ev.Message.Segments[2].Type != "at" || ev.Message.Segments[3].Type != "image" {
		t.Fatalf("bad segments: %+v", ev.Message.Segments)
	}
	if ev.Message.Segments[0].Data["id"] != "399" || ev.Message.Segments[2].Data["qq"] != "100" || ev.Message.Segments[3].Data["url"] != "https://e/a.png" {
		t.Fatalf("bad segment data: %+v", ev.Message.Segments)
	}
	if ev.Text != "hi @100[image]" {
		t.Fatalf("bad text: %q", ev.Text)
	}
	if ev.RawMessage != "hi [CQ:at]" {
		t.Fatalf("bad raw message: %q", ev.RawMessage)
	}

	// Self message and message_sent filtered.
	evSelf := convertOnebotEvent([]byte(`{"post_type":"message","message_type":"private","self_id":100,"user_id":100,"message":"x"}`), "", 1)
	if evSelf != nil {
		t.Fatal("self message not filtered")
	}
	evSent := convertOnebotEvent([]byte(`{"post_type":"message_sent","message_type":"private","self_id":100,"user_id":100,"message":"x"}`), "", 1)
	if evSent != nil {
		t.Fatal("message_sent not filtered")
	}

	// CQ string private message.
	ev2 := convertOnebotEvent([]byte(`{"post_type":"message","message_type":"private","time":1700000001,"self_id":100,"user_id":200,"message_id":401,"sender":{"user_id":200,"nickname":"bob"},"message":"hello [CQ:at,qq=100] [CQ:image,file=https://e/b.png]"}`), "", 1800000000)
	if ev2 == nil || ev2.MessageType != "private" || ev2.GroupID != "" || ev2.Sender.Role != "member" {
		t.Fatalf("bad private event: %+v", ev2)
	}
	if ev2.Text != "hello @100 [image]" || ev2.Message == nil || len(ev2.Message.Segments) != 4 {
		t.Fatalf("bad CQ parse: text=%q segs=%+v", ev2.Text, ev2.Message.Segments)
	}
}

func TestOnebotForwardWebSocketEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var actions []map[string]any
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		for {
			var req map[string]any
			if err := ws.ReadJSON(&req); err != nil {
				return
			}
			mu.Lock()
			actions = append(actions, req)
			mu.Unlock()
			action, _ := req["action"].(string)
			echo := req["echo"]
			var data any = map[string]any{}
			switch action {
			case "get_login_info":
				data = map[string]any{"user_id": 100, "nickname": "OBot"}
			case "send_group_msg":
				data = map[string]any{"message_id": 12345}
			case "delete_msg":
				data = map[string]any{}
			case "get_group_info":
				data = map[string]any{"group_name": "GroupX"}
			}
			_ = ws.WriteJSON(map[string]any{"status": "ok", "retcode": 0, "data": data, "echo": echo})
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	a := newPluginAdapter()
	raw, _ := json.Marshal(map[string]any{"instances": []map[string]any{{
		"name": "ob1", "protocol": "ws", "host": wsURL, "port": 3001, "path": "/", "token": "tok",
		"reconnect": false, "reconnect_interval": 100,
	}}})
	if err := a.Start(raw); err != nil {
		t.Fatalf("start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var connected bool
	for time.Now().Before(deadline) && !connected {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "bot_connected" && p["bot_id"] == "100" && p["nickname"] == "OBot" {
				connected = true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !connected {
		t.Fatal("bot_connected not emitted")
	}
	inst := a.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].BotID != "100" || inst[0].Protocol != "ws" {
		t.Fatalf("bad instances: %+v", inst)
	}

	sent, err := a.Send([]byte(`{"bot_id":"100","target":{"type":"group","group_id":"200"},"message":{"segments":[{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"qq":"300"}},{"type":"image","data":{"file":"https://e/a.png"}},{"type":"reply","data":{"id":"99"}}]}}`))
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID != "12345" {
		t.Fatalf("bad message id: %+v", sent)
	}
	mu.Lock()
	var sendReq map[string]any
	for _, act := range actions {
		if act["action"] == "send_group_msg" {
			sendReq = act
		}
	}
	mu.Unlock()
	if sendReq == nil {
		t.Fatal("send_group_msg not called")
	}
	params := sendReq["params"].(map[string]any)
	if params["group_id"] != float64(200) {
		t.Fatalf("bad group_id: %v", params)
	}
	segs := params["message"].([]any)
	if len(segs) != 4 || segs[0].(map[string]any)["type"] != "text" || segs[1].(map[string]any)["type"] != "at" ||
		segs[2].(map[string]any)["type"] != "image" || segs[3].(map[string]any)["type"] != "reply" {
		t.Fatalf("bad segments sent: %v", segs)
	}

	// API actions pass through OneBot.
	if _, err := a.API([]byte(`{"action":"delete_msg","params":{"message_id":"99"}}`)); err != nil {
		t.Fatalf("delete_msg failed: %v", err)
	}
	info, err := a.API([]byte(`{"action":"get_login_info"}`))
	if err != nil {
		t.Fatalf("get_login_info failed: %v", err)
	}
	if toStr(info.(map[string]any)["user_id"]) != "100" {
		t.Fatalf("bad login info: %v", info)
	}
	group, err := a.API([]byte(`{"action":"get_group_info","params":{"group_id":200}}`))
	if err != nil {
		t.Fatalf("generic action failed: %v", err)
	}
	if group.(map[string]any)["group_name"] != "GroupX" {
		t.Fatalf("bad generic result: %v", group)
	}
	status, _ := a.API([]byte(`{"action":"get_status"}`))
	if status.(map[string]any)["online"] != true {
		t.Fatalf("bad status: %v", status)
	}

	calls := a.Stop("test stop")
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "100" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing bot_disconnected: %+v", calls)
	}
}

func TestOnebotReverseWebSocketEndToEnd(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	a := newPluginAdapter()
	raw, _ := json.Marshal(map[string]any{"instances": []map[string]any{{
		"name": "ob1", "protocol": "ws-reverse", "host": "127.0.0.1", "port": port, "path": "/ws", "token": "rtok",
	}}})
	if err := a.Start(raw); err != nil {
		t.Fatalf("start: %v", err)
	}

	header := http.Header{}
	header.Set("Authorization", "Bearer rtok")
	header.Set("X-Self-ID", "200")
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", port)
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, header)
	if err != nil {
		t.Fatalf("dial reverse server: %v", err)
	}
	defer ws.Close()
	var writeMu sync.Mutex
	writeJSON := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return ws.WriteJSON(v)
	}
	var actionsMu sync.Mutex
	var actions []map[string]any
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var req map[string]any
			if err := ws.ReadJSON(&req); err != nil {
				return
			}
			actionsMu.Lock()
			actions = append(actions, req)
			actionsMu.Unlock()
			action, _ := req["action"].(string)
			data := any(map[string]any{})
			switch action {
			case "get_login_info":
				data = map[string]any{"user_id": 200, "nickname": "RevBot"}
			case "send_private_msg":
				data = map[string]any{"message_id": 321}
			}
			_ = writeJSON(map[string]any{"status": "ok", "retcode": 0, "data": data, "echo": req["echo"]})
		}
	}()

	deadline := time.Now().Add(5 * time.Second)
	var connected bool
	for time.Now().Before(deadline) && !connected {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "bot_connected" && p["bot_id"] == "200" && p["nickname"] == "RevBot" {
				connected = true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !connected {
		t.Fatal("reverse bot_connected not emitted")
	}

	event := `{"post_type":"message","message_type":"group","time":1700000000,"self_id":200,"user_id":201,"group_id":202,"message_id":203,"sender":{"user_id":201,"nickname":"u","role":"member"},"message":[{"type":"text","data":{"text":"from reverse"}}]}`
	if err := writeJSON(json.RawMessage(event)); err != nil {
		t.Fatalf("write event: %v", err)
	}
	var eventSeen bool
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !eventSeen {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "event" {
				ev, _ := p["event"].(map[string]any)
				if ev["text"] == "from reverse" && ev["message_id"] == "203" && ev["bot_id"] == "200" && ev["group_id"] == "202" {
					eventSeen = true
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !eventSeen {
		t.Fatal("reverse event not emitted")
	}

	sent, err := a.Send([]byte(`{"bot_id":"200","target":{"type":"private","user_id":"301"},"message":"hello private"}`))
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID != "321" {
		t.Fatalf("bad message id: %+v", sent)
	}
	actionsMu.Lock()
	var sendAction map[string]any
	for _, act := range actions {
		if act["action"] == "send_private_msg" {
			sendAction = act
		}
	}
	actionsMu.Unlock()
	if sendAction == nil {
		t.Fatal("send_private_msg not called")
	}
	params := sendAction["params"].(map[string]any)
	if params["user_id"] != float64(301) {
		t.Fatalf("bad user_id: %v", params)
	}
	segs := params["message"].([]any)
	if len(segs) != 1 || segs[0].(map[string]any)["data"].(map[string]any)["text"] != "hello private" {
		t.Fatalf("bad message: %v", segs)
	}

	calls := a.Stop("test stop")
	_ = ws.Close()
	<-done
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "200" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing reverse bot_disconnected: %+v", calls)
	}
}

func TestOnebotHTTPModeEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var apiCalls []string
	var lastParams map[string]any
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer htok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		action := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		apiCalls = append(apiCalls, action)
		lastParams = params
		mu.Unlock()
		var data any = map[string]any{}
		switch action {
		case "get_login_info":
			data = map[string]any{"user_id": 42, "nickname": "HttpBot"}
		case "send_private_msg":
			data = map[string]any{"message_id": 77}
		case "get_group_info":
			data = map[string]any{"group_name": "HG"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "retcode": 0, "data": data})
	}))
	defer apiSrv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	a := newPluginAdapter()
	raw, _ := json.Marshal(map[string]any{"instances": []map[string]any{{
		"name": "obh", "protocol": "http", "host": "127.0.0.1", "port": port, "path": "/onebot",
		"token": "htok", "api_base_url": apiSrv.URL,
	}}})
	if err := a.Start(raw); err != nil {
		t.Fatalf("start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var connected bool
	for time.Now().Before(deadline) && !connected {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "bot_connected" && p["bot_id"] == "42" && p["nickname"] == "HttpBot" {
				connected = true
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !connected {
		t.Fatal("http bot_connected not emitted")
	}

	eventBody := `{"post_type":"message","message_type":"private","time":1700000000,"self_id":42,"user_id":7,"message_id":9,"sender":{"user_id":7,"nickname":"u"},"message":[{"type":"text","data":{"text":"over http"}}]}`
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/onebot", port), strings.NewReader(eventBody))
	req.Header.Set("Authorization", "Bearer htok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post event: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("expected 204, got %d", resp.StatusCode)
	}
	var eventSeen bool
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !eventSeen {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] == "event" {
				ev, _ := p["event"].(map[string]any)
				if ev["text"] == "over http" && ev["message_id"] == "9" && ev["bot_id"] == "42" {
					eventSeen = true
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !eventSeen {
		t.Fatal("http event not emitted")
	}

	sent, err := a.Send([]byte(`{"bot_id":"42","target":{"type":"private","user_id":"8"},"message":"hello http"}`))
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID != "77" {
		t.Fatalf("bad message id: %+v", sent)
	}
	mu.Lock()
	lastAction := apiCalls[len(apiCalls)-1]
	p := lastParams
	mu.Unlock()
	if lastAction != "send_private_msg" || p["user_id"] != float64(8) {
		t.Fatalf("bad api call: %s %v", lastAction, p)
	}

	if _, err := a.API([]byte(`{"action":"delete_msg","params":{"message_id":"12345"}}`)); err != nil {
		t.Fatalf("delete_msg failed: %v", err)
	}
	mu.Lock()
	lastAction = apiCalls[len(apiCalls)-1]
	p = lastParams
	mu.Unlock()
	if lastAction != "delete_msg" || p["message_id"] != float64(12345) {
		t.Fatalf("bad delete_msg call: %s %v", lastAction, p)
	}
	group, err := a.API([]byte(`{"action":"get_group_info","params":{"group_id":200}}`))
	if err != nil || group.(map[string]any)["group_name"] != "HG" {
		t.Fatalf("bad generic api: %v err=%v", group, err)
	}
	info, err := a.API([]byte(`{"action":"get_login_info"}`))
	if err != nil || toStr(info.(map[string]any)["user_id"]) != "42" {
		t.Fatalf("bad login info: %v err=%v", info, err)
	}
	status, _ := a.API([]byte(`{"action":"get_status"}`))
	if status.(map[string]any)["online"] != true {
		t.Fatalf("bad status: %v", status)
	}
	inst := a.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].Protocol != "http" {
		t.Fatalf("bad instances: %+v", inst)
	}

	calls := a.Stop("test stop")
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "42" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing http bot_disconnected: %+v", calls)
	}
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
	if res := decodeMap(t, handleCall("adapter.poll", "")); res["host"] == nil {
		t.Fatalf("adapter.poll missing host: %v", res)
	}
}

func TestOnebotExtraSegmentsAndCQConversion(t *testing.T) {
	raw := []byte(`{
		"post_type":"message","message_type":"private","time":1700000000,"self_id":100,"user_id":200,"message_id":401,
		"sender":{"user_id":200,"nickname":"bob"},
		"message":[
			{"type":"face","data":{"id":"14"}},
			{"type":"record","data":{"file":"https://e/a.amr"}},
			{"type":"video","data":{"file":"https://e/v.mp4"}},
			{"type":"file","data":{"file":"https://e/f.pdf","name":"f.pdf"}},
			{"type":"forward","data":{"id":"fw-1"}},
			{"type":"text","data":{"text":" hi"}}
		]
	}`)
	ev := convertOnebotEvent(raw, "", 1800000000)
	if ev == nil || ev.Message == nil {
		t.Fatal("nil event")
	}
	wantTypes := []string{"face", "record", "video", "file", "forward", "text"}
	if len(ev.Message.Segments) != len(wantTypes) {
		t.Fatalf("segments: %+v", ev.Message.Segments)
	}
	for i, want := range wantTypes {
		if ev.Message.Segments[i].Type != want {
			t.Fatalf("segment %d type=%s want=%s", i, ev.Message.Segments[i].Type, want)
		}
	}
	if ev.Message.Segments[0].Data["id"] != "14" || ev.Message.Segments[1].Data["url"] != "https://e/a.amr" ||
		ev.Message.Segments[2].Data["file"] != "https://e/v.mp4" || ev.Message.Segments[3].Data["name"] != "f.pdf" ||
		ev.Message.Segments[4].Data["id"] != "fw-1" {
		t.Fatalf("bad segment data: %+v", ev.Message.Segments)
	}
	if ev.Text != "[face][record][video][file][forward] hi" {
		t.Fatalf("bad text: %q", ev.Text)
	}

	// CQ string parsing with richer segments.
	cq := `[CQ:face,id=14][CQ:record,file=https://e/a.amr][CQ:video,file=https://e/v.mp4][CQ:file,file=https://e/f.pdf,name=f.pdf][CQ:forward,id=fw-1]ok`
	segs, _, ok := parseCQString(cq)
	if !ok || len(segs) != 6 || segs[0].Type != "face" || segs[1].Type != "record" || segs[2].Type != "video" || segs[3].Type != "file" || segs[4].Type != "forward" || segs[5].Type != "text" {
		t.Fatalf("bad CQ parse: %+v", segs)
	}

	// Outbound conversion: segment array and CQ string with escaping.
	m := &Message{Segments: []Segment{
		{Type: "text", Data: map[string]string{"text": "a[b]&c"}},
		{Type: "face", Data: map[string]string{"id": "14"}},
		{Type: "record", Attach: &Attachment{Data: []byte("rec"), Name: "a.amr"}},
		{Type: "video", Data: map[string]string{"file": "https://e/v.mp4"}},
		{Type: "file", Attach: &Attachment{URL: "https://e/f.pdf?x=1&y=2", Name: "f.pdf"}},
		{Type: "forward", Data: map[string]string{"id": "fw-1"}},
		{Type: "reply", Data: map[string]string{"id": "99"}},
	}}
	arr := toOnebotSegments(m)
	types := []string{}
	for _, s := range arr {
		types = append(types, s["type"].(string))
	}
	if strings.Join(types, ",") != "text,face,record,video,file,forward,reply" {
		t.Fatalf("bad outbound types: %v", types)
	}
	if arr[2]["data"].(map[string]any)["file"] != "base64://cmVj" {
		t.Fatalf("bad record data: %v", arr[2])
	}
	cqOut := toOnebotCQMessage(m)
	want := "a&#91;b&#93;&amp;c[CQ:face,id=14][CQ:record,file=base64://cmVj,name=a.amr][CQ:video,file=https://e/v.mp4][CQ:file,file=https://e/f.pdf?x=1&amp;y=2,name=f.pdf][CQ:forward,id=fw-1][CQ:reply,id=99]"
	if cqOut != want {
		t.Fatalf("CQ out mismatch:\n got %s\nwant %s", cqOut, want)
	}

	// message_format=string sends CQ string over OneBot API.
	var sentParams map[string]any
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sentParams = nil
		_ = json.Unmarshal(raw, &sentParams)
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"message_id":42}}`))
	}))
	defer apiSrv.Close()
	cfg := InstanceConfig{Name: "ob", Protocol: protocolHTTP, Host: "127.0.0.1", Port: 1, Path: "/onebot", APIBaseURL: apiSrv.URL, MessageFormat: "string"}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	rt := newOnebotRuntime(cfg, a)
	sess := newOnebotSession(rt, nil)
	sess.canAPI = true
	a.sessions[sess] = struct{}{}
	a.runtimes = []*onebotRuntime{rt}
	a.started = true
	sent, err := a.Send([]byte(`{"target":{"type":"private","user_id":"200"},"message":{"segments":[{"type":"text","data":{"text":"hi [x]"}},{"type":"face","data":{"id":"1"}}]}}`))
	if err != nil {
		t.Fatalf("send string: %v", err)
	}
	if sent.MessageID != "42" || sentParams["message"] != "hi &#91;x&#93;[CQ:face,id=1]" {
		t.Fatalf("bad string send: id=%+v params=%v", sent, sentParams)
	}
}

func TestOnebotSignatureHTTPAndSSE(t *testing.T) {
	if !verifyOnebotSignature("", []byte("x"), "") {
		t.Fatal("empty secret should disable signature check")
	}
	body := []byte(`{"post_type":"message"}`)
	mac := hmac.New(sha1.New, []byte("sec"))
	mac.Write(body)
	sig := "sha1=" + hex.EncodeToString(mac.Sum(nil))
	if !verifyOnebotSignature("sec", body, sig) || verifyOnebotSignature("sec", body, "sha1=deadbeef") {
		t.Fatal("signature verification failed")
	}

	cfg := InstanceConfig{Name: "ob", Protocol: protocolHTTP, Host: "127.0.0.1", Port: 1, Path: "/onebot", SSEPath: "/events", Token: "tok", Secret: "sec"}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	r := newOnebotRuntime(cfg, a)
	mux := http.NewServeMux()
	mux.HandleFunc("/onebot", r.handleHTTPEvent)
	mux.HandleFunc("/events", r.handleEventsSSE)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// SSE requires token.
	if resp, _ := http.Get(srv.URL + "/events"); resp.StatusCode != 401 {
		t.Fatalf("expected 401 SSE, got %d", resp.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/events", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	readUntil := func(substr string) string {
		var acc strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("sse read failed before %q: %v (%q)", substr, err, acc.String())
			}
			acc.WriteString(line)
			if strings.Contains(acc.String(), substr) {
				return acc.String()
			}
		}
	}
	readUntil("event: connected")

	eventBody := []byte(`{"post_type":"message","message_type":"private","time":1700000000,"self_id":42,"user_id":7,"message_id":9,"sender":{"user_id":7,"nickname":"u"},"message":[{"type":"text","data":{"text":"over sse"}}]}`)
	mac = hmac.New(sha1.New, []byte("sec"))
	mac.Write(eventBody)
	eventSig := "sha1=" + hex.EncodeToString(mac.Sum(nil))

	// Bad signature rejected.
	badReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/onebot", strings.NewReader(string(eventBody)))
	badReq.Header.Set("Authorization", "Bearer tok")
	badReq.Header.Set("X-Signature", "sha1=00")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != 401 {
		t.Fatalf("expected 401 bad signature, got %d", badResp.StatusCode)
	}
	okReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/onebot", strings.NewReader(string(eventBody)))
	okReq.Header.Set("Authorization", "Bearer tok")
	okReq.Header.Set("X-Signature", eventSig)
	okResp, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != 204 {
		t.Fatalf("expected 204, got %d", okResp.StatusCode)
	}
	chunk := readUntil("over sse")
	if !strings.Contains(chunk, "data: ") || !strings.Contains(chunk, `"self_id":42`) {
		t.Fatalf("bad SSE event: %q", chunk)
	}
	// Event also queued to host.
	deadline := time.Now().Add(2 * time.Second)
	seen := false
	for time.Now().Before(deadline) && !seen {
		for _, call := range a.Poll() {
			if strings.Contains(string(call.Payload), `"action":"event"`) && strings.Contains(string(call.Payload), "over sse") {
				seen = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !seen {
		t.Fatal("SSE HTTP event not emitted")
	}
}

func TestOnebotMemberCacheAndDegrade(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	fail := false
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		shouldFail := fail
		mu.Unlock()
		if shouldFail {
			w.WriteHeader(500)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var params map[string]any
		_ = json.Unmarshal(raw, &params)
		if r.URL.Path != "/get_group_member_info" || params["group_id"] != float64(300) || params["user_id"] != float64(200) {
			t.Errorf("bad member params: path=%s %v", r.URL.Path, params)
		}
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":{"group_id":300,"user_id":200,"nickname":"Alice","card":"Al","role":"admin"}}`))
	}))
	defer apiSrv.Close()
	cfg := InstanceConfig{Name: "ob", Protocol: protocolHTTP, Host: "127.0.0.1", Port: 1, Path: "/onebot", APIBaseURL: apiSrv.URL, MemberCacheTTL: 60}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	r := newOnebotRuntime(cfg, a)
	sess := newOnebotSession(r, nil)
	sess.canAPI = true
	a.sessions[sess] = struct{}{}
	a.runtimes = []*onebotRuntime{r}
	a.started = true

	info, degraded, err := r.groupMemberInfo(sess, "300", "200")
	if err != nil || degraded || info["role"] != "admin" || info["nickname"] != "Alice" {
		t.Fatalf("bad lookup: info=%v degraded=%v err=%v", info, degraded, err)
	}
	if _, _, err := r.groupMemberInfo(sess, "300", "200"); err != nil || calls != 1 {
		t.Fatalf("cache not used: calls=%d err=%v", calls, err)
	}
	// API action uses cache.
	apiRes, err := a.API([]byte(`{"action":"get_group_member_info","params":{"group_id":300,"user_id":200}}`))
	if err != nil {
		t.Fatal(err)
	}
	am := apiRes.(map[string]any)
	if am["role"] != "admin" || am["degraded"] != false || calls != 1 {
		t.Fatalf("bad API member: %v calls=%d", am, calls)
	}
	// Failure degrades to member.
	mu.Lock()
	fail = true
	mu.Unlock()
	info2, degraded2, err := r.groupMemberInfo(sess, "300", "201")
	if err != nil || !degraded2 || info2["role"] != "member" {
		t.Fatalf("bad degrade: info=%v degraded=%v err=%v", info2, degraded2, err)
	}
}

func TestOnebotReverseRoleSeparation(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	a := newPluginAdapter()
	raw, _ := json.Marshal(map[string]any{"instances": []map[string]any{{
		"name": "ob1", "protocol": "ws-reverse", "host": "127.0.0.1", "port": port, "path": "/ws", "token": "rtok",
	}}})
	if err := a.Start(raw); err != nil {
		t.Fatalf("start: %v", err)
	}
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/ws", port)

	// Event-only connection: receives no API calls.
	evHeader := http.Header{}
	evHeader.Set("Authorization", "Bearer rtok")
	evHeader.Set("X-Self-ID", "200")
	evHeader.Set("X-Client-Role", "Event")
	evWS, _, err := websocket.DefaultDialer.Dial(wsURL, evHeader)
	if err != nil {
		t.Fatalf("dial event ws: %v", err)
	}
	defer evWS.Close()
	var evWriteMu sync.Mutex
	sendEv := func(v any) error { evWriteMu.Lock(); defer evWriteMu.Unlock(); return evWS.WriteJSON(v) }
	evActionSeen := make(chan string, 4)
	go func() {
		for {
			var m map[string]any
			if err := evWS.ReadJSON(&m); err != nil {
				close(evActionSeen)
				return
			}
			if action, _ := m["action"].(string); action != "" {
				evActionSeen <- action
			}
		}
	}()

	// API-only connection: answers login + send actions.
	apiHeader := http.Header{}
	apiHeader.Set("Authorization", "Bearer rtok")
	apiHeader.Set("X-Self-ID", "200")
	apiHeader.Set("X-Client-Role", "API")
	apiWS, _, err := websocket.DefaultDialer.Dial(wsURL, apiHeader)
	if err != nil {
		t.Fatalf("dial api ws: %v", err)
	}
	defer apiWS.Close()
	var apiWriteMu sync.Mutex
	var apiActions []string
	var apiMu sync.Mutex
	go func() {
		for {
			var req map[string]any
			if err := apiWS.ReadJSON(&req); err != nil {
				return
			}
			action, _ := req["action"].(string)
			apiMu.Lock()
			apiActions = append(apiActions, action)
			apiMu.Unlock()
			data := any(map[string]any{})
			switch action {
			case "get_login_info":
				data = map[string]any{"user_id": 200, "nickname": "ApiBot"}
			case "send_private_msg":
				data = map[string]any{"message_id": 555}
			}
			apiWriteMu.Lock()
			_ = apiWS.WriteJSON(map[string]any{"status": "ok", "retcode": 0, "data": data, "echo": req["echo"]})
			apiWriteMu.Unlock()
		}
	}()

	deadline := time.Now().Add(4 * time.Second)
	connected := false
	for time.Now().Before(deadline) && !connected {
		for _, call := range a.Poll() {
			if strings.Contains(string(call.Payload), `"action":"bot_connected"`) {
				connected = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !connected {
		t.Fatal("reverse bot_connected not emitted")
	}
	// Event over event-only connection.
	ev := map[string]any{
		"post_type": "message", "message_type": "private", "time": 1700000000, "self_id": 200, "user_id": 201,
		"message_id": 203, "sender": map[string]any{"user_id": 201, "nickname": "u"}, "message": []map[string]any{{"type": "text", "data": map[string]any{"text": "from event-only"}}},
	}
	if err := sendEv(ev); err != nil {
		t.Fatal(err)
	}
	evSeen := false
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !evSeen {
		for _, call := range a.Poll() {
			if strings.Contains(string(call.Payload), "from event-only") {
				evSeen = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !evSeen {
		t.Fatal("event-only event not emitted")
	}
	// Send uses API-only session; event-only session must not receive action calls.
	sent, err := a.Send([]byte(`{"bot_id":"200","target":{"type":"private","user_id":"301"},"message":"hello role"}`))
	if err != nil {
		t.Fatalf("send through api session failed: %v", err)
	}
	if sent.MessageID != "555" {
		t.Fatalf("bad message id: %+v", sent)
	}
	select {
	case action := <-evActionSeen:
		t.Fatalf("event-only connection received API action %q", action)
	case <-time.After(150 * time.Millisecond):
	}
	apiMu.Lock()
	joined := strings.Join(apiActions, ",")
	apiMu.Unlock()
	if !strings.Contains(joined, "get_login_info") || !strings.Contains(joined, "send_private_msg") {
		t.Fatalf("api-only actions: %s", joined)
	}
	_ = a.Stop("test stop")
	_ = apiWS.Close()
	_ = evWS.Close()
}
