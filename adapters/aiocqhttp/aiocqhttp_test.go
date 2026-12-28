package main

import (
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
