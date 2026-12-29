package main

import (
	"encoding/json"
	"io"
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
	if reg["name"] != "kook" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
		t.Fatalf("unexpected register: %v", reg)
	}
	perms, _ := reg["permissions"].([]any)
	foundNetwork := false
	for _, p := range perms {
		if p == "network" {
			foundNetwork = true
		}
	}
	if !foundNetwork {
		t.Fatalf("network permission missing: %v", reg["permissions"])
	}
	schema, _ := reg["schema"].(map[string]any)
	fields, _ := schema["instance_fields"].([]any)
	if len(fields) == 0 {
		t.Fatalf("schema missing instance_fields")
	}
	hasToken := false
	for _, f := range fields {
		fm := f.(map[string]any)
		if fm["key"] == "token" {
			hasToken = true
		}
	}
	if !hasToken {
		t.Fatalf("token field missing from schema")
	}

	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"k1"}]}`)); res["error"] == nil {
		t.Fatalf("expected token required error")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"k1","token":"tok"}]}`)); res["error"] != nil {
		// token is present, but api_base_url default is valid; should pass
		t.Fatalf("unexpected error: %v", res["error"])
	}
	ok := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"k1","token":"tok","api_base_url":"http://127.0.0.1:1"}]}`))
	if ok["ok"] != true {
		t.Fatalf("valid config rejected: %v", ok)
	}
}

func TestConvertKookGroupKMarkdown(t *testing.T) {
	data := kookMessageData{
		ChannelType:  "GROUP",
		Type:         9,
		TargetID:     "chan-1",
		AuthorID:     "u-1",
		MsgID:        "msg-1",
		MsgTimestamp: 1700000000123,
		Content:      json.RawMessage(`"fallback content"`),
	}
	data.Extra.ChannelName = "general"
	data.Extra.Role = "admin"
	data.Extra.Author = &struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Nickname string `json:"nickname"`
		Bot      bool   `json:"bot"`
	}{ID: "u-1", Username: "alice"}
	data.Extra.KMarkdown = &struct {
		RawContent  string `json:"raw_content"`
		MentionPart []struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			FullName string `json:"full_name"`
		} `json:"mention_part"`
		MentionRolePart []struct {
			Name   string `json:"name"`
			RoleID int64  `json:"role_id"`
		} `json:"mention_role_part"`
	}{RawContent: "hello (met)u-2(met) (met)all(met)", MentionPart: []struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		FullName string `json:"full_name"`
	}{{ID: "u-2", Username: "bob"}}}

	ev := convertKookMessage(data, "bot-1", 1800000000)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.Adapter != "kook" || ev.BotID != "bot-1" || ev.MessageType != "group" || ev.Type != "message.group" {
		t.Fatalf("bad routing fields: %+v", ev)
	}
	if ev.GroupID != "chan-1" || ev.GroupName != "general" || ev.UserID != "u-1" || ev.MessageID != "msg-1" {
		t.Fatalf("bad ids: %+v", ev)
	}
	if ev.Time != 1700000000 {
		t.Fatalf("bad time: %d", ev.Time)
	}
	if ev.Sender.UserID != "u-1" || ev.Sender.Nickname != "alice" || ev.Sender.Role != "admin" {
		t.Fatalf("bad sender: %+v", ev.Sender)
	}
	var ats []Segment
	for _, seg := range ev.Message.Segments {
		if seg.Type == "at" {
			ats = append(ats, seg)
		}
	}
	if len(ats) != 2 || ats[0].Data["user_id"] != "u-2" || ats[0].Data["name"] != "bob" || ats[1].Data["user_id"] != "all" {
		t.Fatalf("bad at segments: %+v", ev.Message)
	}
	if !strings.Contains(ev.Text, "hello") || !strings.Contains(ev.Text, "@bob") || !strings.Contains(ev.Text, "@all") {
		t.Fatalf("bad text: %q", ev.Text)
	}
	if !strings.Contains(ev.RawMessage, "(met)u-2(met)") {
		t.Fatalf("bad raw message: %q", ev.RawMessage)
	}

	// Self messages must be filtered.
	data2 := data
	data2.AuthorID = "bot-1"
	if ev := convertKookMessage(data2, "bot-1", 1); ev != nil {
		t.Fatalf("self message not filtered: %+v", ev)
	}
}

func TestConvertKookPrivateAndImage(t *testing.T) {
	data := kookMessageData{
		ChannelType: "PERSON",
		Type:        2,
		TargetID:    "ch",
		AuthorID:    "u-1",
		MsgID:       "m2",
		Content:     json.RawMessage(`"https://example.com/a.png"`),
	}
	data.Extra.Role = ""
	ev := convertKookMessage(data, "bot-1", 100)
	if ev == nil {
		t.Fatal("nil event")
	}
	if ev.MessageType != "private" || ev.GroupID != "" || ev.UserID != "u-1" {
		t.Fatalf("bad private routing: %+v", ev)
	}
	if ev.Sender.Role != "member" {
		t.Fatalf("default role should be member, got %q", ev.Sender.Role)
	}
	if len(ev.Message.Segments) != 1 || ev.Message.Segments[0].Type != "image" || ev.Message.Segments[0].Data["url"] != "https://example.com/a.png" {
		t.Fatalf("bad image segment: %+v", ev.Message)
	}
}

func TestKookSendRequestConstruction(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"msg_id":"k-msg-1"}}`))
	}))
	defer srv.Close()

	cfg := InstanceConfig{Name: "k1", Token: "secret-token", APIBaseURL: srv.URL}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	a.clients = []*kookClient{newKookClient(cfg)}
	a.instances = []InstanceConfig{cfg}

	payload := `{"bot_id":"","target":{"type":"group","group_id":"chan-9"},"message":{"segments":[{"type":"text","data":{"text":"hi "}},{"type":"at","data":{"qq":"u-9"}},{"type":"reply","data":{"id":"old-1"}}]}}`
	sent, err := a.Send([]byte(payload))
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID != "k-msg-1" {
		t.Fatalf("bad message id: %+v", sent)
	}
	if gotPath != "/api/v3/message/create" {
		t.Fatalf("bad path: %s", gotPath)
	}
	if gotAuth != "Bot secret-token" {
		t.Fatalf("bad auth: %s", gotAuth)
	}
	if gotBody["target_id"] != "chan-9" || gotBody["type"] != float64(9) {
		t.Fatalf("bad body: %v", gotBody)
	}
	if gotBody["content"] != "hi (met)u-9(met)" {
		t.Fatalf("bad content: %v", gotBody["content"])
	}
	if gotBody["reply_msg_id"] != "old-1" || gotBody["quote"] != "old-1" {
		t.Fatalf("bad reply fields: %v", gotBody)
	}

	// Private messages use the direct-message endpoint.
	_, err = a.Send([]byte(`{"target":{"type":"private","user_id":"u-5"},"message":"hello"}`))
	if err != nil {
		t.Fatalf("private send failed: %v", err)
	}
	if gotPath != "/api/v3/direct-message/create" || gotBody["target_id"] != "u-5" || gotBody["content"] != "hello" {
		t.Fatalf("bad private send: path=%s body=%v", gotPath, gotBody)
	}
}

func TestKookAPIAndInstancesAndPoll(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/message/delete" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if body["msg_id"] != "m-del" {
			w.WriteHeader(400)
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{}}`))
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "k1", Token: "t", APIBaseURL: srv.URL}
	a := newPluginAdapter()
	c := newKookClient(cfg)
	c.botID = "bot-1"
	c.nickname = "Nick"
	c.online = true
	a.clients = []*kookClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true

	inst := a.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].BotID != "bot-1" || inst[0].Protocol != "kook" {
		t.Fatalf("bad instances: %+v", inst)
	}
	res, err := a.API([]byte(`{"action":"get_status"}`))
	if err != nil {
		t.Fatal(err)
	}
	status := res.(map[string]any)
	if status["online"] != true || status["bot_id"] != "bot-1" {
		t.Fatalf("bad status: %v", status)
	}
	if _, err := a.API([]byte(`{"action":"delete_msg","params":{"message_id":"m-del"}}`)); err != nil {
		t.Fatalf("delete_msg failed: %v", err)
	}
	if _, err := a.API([]byte(`{"action":"delete_msg","params":{}}`)); err == nil {
		t.Fatal("expected missing message_id error")
	}
	if _, err := a.API([]byte(`{"action":"nope"}`)); err == nil {
		t.Fatal("expected unsupported action error")
	}

	a.emitEvent(EventPayload{Adapter: "kook", BotID: "bot-1", Text: "x"})
	a.emitBotConnected("bot-1", "Nick")
	host := a.Poll()
	if len(host) != 2 {
		t.Fatalf("expected 2 host calls, got %d", len(host))
	}
	if host[0].Method != "adapter.emit" || !strings.Contains(string(host[0].Payload), `"action":"event"`) {
		t.Fatalf("bad event call: %+v", host[0])
	}
	if !strings.Contains(string(host[1].Payload), `"action":"bot_connected"`) {
		t.Fatalf("bad connected call: %+v", host[1])
	}
	if len(a.Poll()) != 0 {
		t.Fatal("poll should drain queue")
	}
	if res := decodeMap(t, handleCall("adapter.poll", "")); res["host"] == nil {
		t.Fatalf("adapter.poll missing host array: %v", res)
	}
}

func TestEmitQueueBounded(t *testing.T) {
	q := newEmitQueue()
	for i := 0; i < maxQueuedHostCalls+10; i++ {
		q.push("adapter.emit", map[string]any{"action": "log", "msg": "x"})
	}
	if q.size() != maxQueuedHostCalls {
		t.Fatalf("queue not bounded: %d", q.size())
	}
	if len(q.drain()) != maxQueuedHostCalls {
		t.Fatalf("drain mismatch")
	}
}

func TestKookStartFakeGateway(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/user/me":
			_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"id":"bot-1","username":"botuser","nickname":"BotNick"}}`))
		case "/api/v3/gateway/index":
			wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/gateway"
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "message": "ok", "data": map[string]any{"url": wsURL}})
		case "/gateway":
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			_ = ws.WriteJSON(map[string]any{"s": 1, "d": map[string]any{"code": 0, "session_id": "sess"}})
			_ = ws.WriteJSON(map[string]any{"s": 0, "sn": 5, "d": map[string]any{
				"channel_type": "GROUP", "type": 9, "target_id": "chan-1", "author_id": "u-1",
				"content": "hello (met)u-2(met)", "msg_id": "m-1", "msg_timestamp": 1700000000000,
				"extra": map[string]any{
					"channel_name": "general",
					"author":       map[string]any{"id": "u-1", "username": "alice", "bot": false},
					"kmarkdown":    map[string]any{"raw_content": "hello (met)u-2(met)", "mention_part": []map[string]any{{"id": "u-2", "username": "bob"}}},
				},
			}})
			// keep connection open until client closes
			for {
				if _, _, err := ws.ReadMessage(); err != nil {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := newPluginAdapter()
	cfg := map[string]any{"instances": []map[string]any{{
		"name": "k1", "token": "tok", "api_base_url": srv.URL, "reconnect_delay": 1, "heartbeat_interval": 60,
	}}}
	raw, _ := json.Marshal(cfg)
	if err := a.Start(raw); err != nil {
		t.Fatalf("start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var connected, eventSeen bool
	for time.Now().Before(deadline) && (!connected || !eventSeen) {
		for _, call := range a.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			switch p["action"] {
			case "bot_connected":
				if p["bot_id"] == "bot-1" && p["nickname"] == "BotNick" {
					connected = true
				}
			case "event":
				ev, _ := p["event"].(map[string]any)
				if ev["message_id"] == "m-1" && ev["text"] == "hello @bob" {
					eventSeen = true
				}
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !connected || !eventSeen {
		t.Fatalf("connected=%v event=%v", connected, eventSeen)
	}
	calls := a.Stop("test stop")
	foundDisconnect := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "bot-1" {
			foundDisconnect = true
		}
	}
	if !foundDisconnect {
		t.Fatalf("missing bot_disconnected in stop calls: %+v", calls)
	}
}

func TestKookUploadCardChatCode(t *testing.T) {
	var assetCalls, msgCalls int
	var lastBody map[string]any
	var uploadedName, uploadedContent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/asset/create":
			assetCalls++
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
				w.WriteHeader(400)
				return
			}
			f, h, err := r.FormFile("file")
			if err != nil {
				t.Errorf("form file: %v", err)
				w.WriteHeader(400)
				return
			}
			uploadedName = h.Filename
			raw, _ := io.ReadAll(f)
			uploadedContent = string(raw)
			_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"url":"https://cdn.example/up.png"}}`))
		case "/api/v3/message/create", "/api/v3/direct-message/create":
			msgCalls++
			raw, _ := io.ReadAll(r.Body)
			lastBody = nil
			_ = json.Unmarshal(raw, &lastBody)
			_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"msg_id":"m-ok"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "k1", Token: "tok", APIBaseURL: srv.URL, MaxUploadBytes: 1 << 20}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	a.clients = []*kookClient{newKookClient(cfg)}
	a.instances = []InstanceConfig{cfg}
	a.started = true

	// Image bytes are uploaded through asset/create and embedded as KMarkdown image.
	payload := `{"target":{"type":"group","group_id":"ch"},"message":{"segments":[{"type":"text","data":{"text":"pic "}},{"type":"image","attachment":{"data":"aGVsbG8=","name":"a.png","mime":"image/png"}}]}}`
	if _, err := a.Send([]byte(payload)); err != nil {
		t.Fatalf("upload send: %v", err)
	}
	if assetCalls != 1 || uploadedName != "a.png" || uploadedContent != "hello" {
		t.Fatalf("bad upload: calls=%d name=%s content=%q", assetCalls, uploadedName, uploadedContent)
	}
	if lastBody["content"] != "pic ![image](https://cdn.example/up.png)" || lastBody["type"] != float64(9) {
		t.Fatalf("bad image body: %v", lastBody)
	}

	// Card message uses type 10 with JSON content.
	card := `{"target":{"type":"group","group_id":"ch"},"message":{"card":{"type":"card","theme":"secondary","modules":[{"type":"section","text":{"type":"plain-text","content":"hi"}}]}}}`
	if _, err := a.Send([]byte(card)); err != nil {
		t.Fatalf("card send: %v", err)
	}
	if lastBody["type"] != float64(10) {
		t.Fatalf("card type not 10: %v", lastBody)
	}
	cs, _ := lastBody["content"].(string)
	if !strings.Contains(cs, `"type":"card"`) || !strings.Contains(cs, `"content":"hi"`) {
		t.Fatalf("bad card content: %v", lastBody["content"])
	}

	// chat_code direct message can omit user_id.
	if _, err := a.Send([]byte(`{"target":{"type":"private","chat_code":"cc-1"},"message":"hi"}`)); err != nil {
		t.Fatalf("chat_code send: %v", err)
	}
	if lastBody["chat_code"] != "cc-1" {
		t.Fatalf("missing chat_code: %v", lastBody)
	}
	if _, ok := lastBody["target_id"]; ok {
		t.Fatalf("unexpected target_id: %v", lastBody)
	}
	if msgCalls != 3 {
		t.Fatalf("expected 3 message calls, got %d", msgCalls)
	}
}

func TestKookButtonSystemEvent(t *testing.T) {
	data := kookMessageData{
		ChannelType: "GROUP",
		Type:        255,
		TargetID:    "chan-1",
		MsgID:       "sys-1",
		Content:     json.RawMessage(`{"msg_id":"m-card","user_id":"u-1","value":"approve","guild_id":"g-1"}`),
	}
	data.Extra.Type = json.RawMessage(`"message_btn_click"`)
	data.Extra.ChannelName = "general"
	data.Extra.Role = "admin"
	ev := convertKookMessage(data, "bot-1", 1800000000)
	if ev == nil {
		t.Fatal("nil button event")
	}
	if ev.Kind != "notice" || ev.NoticeType != "message_btn_click" || ev.Type != "notice.message_btn_click" {
		t.Fatalf("bad notice type: %+v", ev)
	}
	if ev.Text != "approve" || ev.UserID != "u-1" || ev.OperatorID != "u-1" || ev.GroupID != "chan-1" || ev.MessageID != "m-card" {
		t.Fatalf("bad button fields: %+v", ev)
	}
	// Plain system message without body/type is ignored.
	plain := kookMessageData{ChannelType: "GROUP", Type: 255, TargetID: "c"}
	if convertKookMessage(plain, "bot-1", 1) != nil {
		t.Fatal("plain system message should be ignored")
	}
}

func TestKookGuildRoleCacheAndMember(t *testing.T) {
	var roleCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/guild/role/list":
			roleCalls++
			if r.URL.Query().Get("guild_id") != "g-1" {
				w.WriteHeader(400)
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"items":[{"role_id":1,"name":"Admin","color":0,"position":1},{"role_id":2,"name":"Member","position":2}]}}`))
		case "/api/v3/guild/user-list":
			_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"items":[{"id":"u-1","username":"alice","nickname":"Alice","online":true,"roles":[1,2]}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "k1", Token: "tok", APIBaseURL: srv.URL, RoleCacheTTL: 60}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	c := newKookClient(cfg)
	a.clients = []*kookClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true

	res, err := a.API([]byte(`{"action":"get_guild_roles","params":{"guild_id":"g-1"}}`))
	if err != nil {
		t.Fatalf("roles: %v", err)
	}
	if res.(map[string]any)["cached"] != false {
		t.Fatalf("first call should miss cache: %v", res)
	}
	res2, err := a.API([]byte(`{"action":"get_guild_roles","params":{"guild_id":"g-1"}}`))
	if err != nil {
		t.Fatalf("roles cached: %v", err)
	}
	if res2.(map[string]any)["cached"] != true || roleCalls != 1 {
		t.Fatalf("role cache not used: calls=%d res=%v", roleCalls, res2)
	}
	member, err := a.API([]byte(`{"action":"get_guild_member","params":{"guild_id":"g-1","user_id":"u-1"}}`))
	if err != nil {
		t.Fatalf("member: %v", err)
	}
	mm := member.(map[string]any)
	if mm["nickname"] != "Alice" || mm["role_lookup"] != true {
		t.Fatalf("bad member: %v", mm)
	}
	rn, _ := mm["role_names"].([]string)
	if len(rn) != 2 || rn[0] != "Admin" || rn[1] != "Member" {
		t.Fatalf("bad role names: %v", mm["role_names"])
	}
}

func TestKookUploadLimitAndConfig(t *testing.T) {
	cfg := InstanceConfig{Name: "k", Token: "t", APIBaseURL: "http://127.0.0.1:1", MaxUploadBytes: 64 << 20}
	normalizeInstance(&cfg, 0)
	if err := validateInstance(cfg, 0); err != nil {
		t.Fatalf("max upload cap should be allowed: %v", err)
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"k","token":"t","max_upload_bytes":999999999}]}`)); res["error"] == nil {
		t.Fatal("expected max_upload_bytes range error")
	}
}
