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
	if reg["name"] != "satori" || reg["kind"] != "adapter" || reg["version"] != "1.0.0" {
		t.Fatalf("unexpected register: %v", reg)
	}
	if _, ok := reg["schema"].(map[string]any); !ok {
		t.Fatalf("missing schema")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{}`)); res["error"] == nil {
		t.Fatal("expected instances required error")
	}
	if res := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"endpoint":"http://bad"}]}`)); res["error"] == nil {
		t.Fatal("expected endpoint scheme error")
	}
	ok := decodeMap(t, handleCall("adapter.validate", `{"instances":[{"name":"s1","endpoint":"ws://127.0.0.1:1/satori/v1/events","api_base_url":"http://127.0.0.1:1/satori/v1","token":"t"}]}`))
	if ok["ok"] != true {
		t.Fatalf("valid config rejected: %v", ok)
	}
}

func TestConvertSatoriMessageEvent(t *testing.T) {
	content := `<at id="u-2" name="bob"/> hello <img src="https://example.com/a.png"/><quote id="q1">old</quote>`
	ev := satoriEventData{
		Type:      "message-created",
		Timestamp: 1700000000,
		Message:   &satoriMessage{ID: "m-1", Content: content},
		User:      &satoriUser{ID: "u-1", Name: "alice"},
		Channel:   &satoriChannel{ID: "chan-1", Type: 0},
		Guild:     &satoriGuild{ID: "guild-1", Name: "Guild One"},
		Member:    &satoriMember{Role: "admin"},
		Login:     &satoriLogin{Platform: "qq", User: satoriUser{ID: "bot-1", Name: "Bot"}},
	}
	payload := convertSatoriMessageEvent(ev, satoriLogin{}, 1800000000)
	if payload == nil {
		t.Fatal("nil payload")
	}
	if payload.Adapter != "satori" || payload.BotID != "bot-1" || payload.MessageType != "group" || payload.Type != "message.group" {
		t.Fatalf("bad routing: %+v", payload)
	}
	if payload.GroupID != "chan-1" || payload.GroupName != "Guild One" || payload.UserID != "u-1" || payload.MessageID != "m-1" {
		t.Fatalf("bad ids: %+v", payload)
	}
	if payload.Time != 1700000000 {
		t.Fatalf("bad time: %d", payload.Time)
	}
	if payload.Sender.UserID != "u-1" || payload.Sender.Nickname != "alice" || payload.Sender.Role != "admin" {
		t.Fatalf("bad sender: %+v", payload.Sender)
	}
	var types []string
	for _, s := range payload.Message.Segments {
		types = append(types, s.Type)
	}
	joined := strings.Join(types, ",")
	if !strings.Contains(joined, "at") || !strings.Contains(joined, "image") || !strings.Contains(joined, "reply") || !strings.Contains(joined, "text") {
		t.Fatalf("missing segments: %v (%+v)", types, payload.Message)
	}
	if !strings.Contains(payload.Text, "@bob") || !strings.Contains(payload.Text, "hello") || !strings.Contains(payload.Text, "[image]") {
		t.Fatalf("bad text: %q", payload.Text)
	}
	if payload.RawMessage != content {
		t.Fatalf("raw_message not preserved: %q", payload.RawMessage)
	}

	// Self message filtered.
	ev.User.ID = "bot-1"
	if p := convertSatoriMessageEvent(ev, satoriLogin{}, 1); p != nil {
		t.Fatalf("self message not filtered: %+v", p)
	}

	// Private message.
	ev.User.ID = "u-1"
	ev.Guild = nil
	ev.Member = nil
	ev.Message.Content = `<p>hi there</p>`
	p := convertSatoriMessageEvent(ev, satoriLogin{}, 1800000000)
	if p == nil || p.MessageType != "private" || p.GroupID != "" || p.Text != "hi there" || p.Sender.Role != "member" {
		t.Fatalf("bad private event: %+v", p)
	}
}

func TestBuildSatoriContent(t *testing.T) {
	m := &Message{Segments: []Segment{
		{Type: "text", Data: map[string]string{"text": `a < b & c`}},
		{Type: "at", Data: map[string]string{"qq": "u-9"}},
		{Type: "image", Data: map[string]string{"url": "https://e/x.png"}},
		{Type: "reply", Data: map[string]string{"id": "q-1"}},
	}}
	got := buildSatoriContent(m)
	want := `a &lt; b &amp; c<at id="u-9"/><img src="https://e/x.png"/><reply id="q-1"/>`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestSatoriSendAndDelete(t *testing.T) {
	var lastPath, lastAuth, lastPlatform, lastUser string
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		lastPlatform = r.Header.Get("satori-platform")
		lastUser = r.Header.Get("satori-user-id")
		raw, _ := io.ReadAll(r.Body)
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/message.create" {
			_, _ = w.Write([]byte(`{"code":0,"message":"","data":{"id":"sm-1"}}`))
			return
		}
		if r.URL.Path == "/message.delete" {
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	cfg := InstanceConfig{Name: "s1", Endpoint: "ws://127.0.0.1:1/satori/v1/events", APIBaseURL: srv.URL, Token: "tok"}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	c := newSatoriClient(cfg)
	c.logins = []satoriLogin{{Platform: "qq", User: satoriUser{ID: "bot-1", Name: "Bot"}}}
	c.online = true
	a.clients = []*satoriClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true

	sent, err := a.Send([]byte(`{"bot_id":"bot-1","target":{"type":"group","group_id":"chan-9"},"message":{"segments":[{"type":"text","data":{"text":"hi"}},{"type":"at","data":{"user_id":"u-2"}},{"type":"reply","data":{"id":"m-old"}}]}}`))
	if err != nil {
		t.Fatalf("send failed: %v", err)
	}
	if sent.MessageID != "sm-1" {
		t.Fatalf("bad id: %+v", sent)
	}
	if lastPath != "/message.create" || lastAuth != "Bearer tok" || lastPlatform != "qq" || lastUser != "bot-1" {
		t.Fatalf("bad request meta: path=%s auth=%s platform=%s user=%s", lastPath, lastAuth, lastPlatform, lastUser)
	}
	if lastBody["channel_id"] != "chan-9" || lastBody["content"] != `hi<at id="u-2"/><reply id="m-old"/>` {
		t.Fatalf("bad body: %v", lastBody)
	}

	// Private chat resolves the channel id remembered from inbound events.
	c.setPrivateChannel("bot-1", "u-7", "private-chan-7")
	if _, err := a.Send([]byte(`{"bot_id":"bot-1","target":{"type":"private","user_id":"u-7"},"message":"yo"}`)); err != nil {
		t.Fatalf("private send failed: %v", err)
	}
	if lastBody["channel_id"] != "private-chan-7" || lastBody["content"] != "yo" {
		t.Fatalf("bad private send: %v", lastBody)
	}

	if _, err := a.API([]byte(`{"action":"delete_msg","params":{"message_id":"m-1"}}`)); err != nil {
		t.Fatalf("delete failed: %v", err)
	}
	if lastPath != "/message.delete" || lastBody["message_id"] != "m-1" {
		t.Fatalf("bad delete call: %s %v", lastPath, lastBody)
	}
	status, err := a.API([]byte(`{"action":"get_status"}`))
	if err != nil {
		t.Fatal(err)
	}
	st := status.(map[string]any)
	if st["online"] != true || st["bot_id"] != "bot-1" {
		t.Fatalf("bad status: %v", st)
	}
	login, err := a.API([]byte(`{"action":"get_login_info"}`))
	if err != nil {
		t.Fatal(err)
	}
	if login.(map[string]any)["user_id"] != "bot-1" {
		t.Fatalf("bad login info: %v", login)
	}
	inst := a.Instances()
	if len(inst) != 1 || !inst[0].Online || inst[0].BotID != "bot-1" || inst[0].Protocol != "satori" {
		t.Fatalf("bad instances: %+v", inst)
	}

	a.emitEvent(EventPayload{Adapter: "satori", Text: "x"})
	if len(a.Poll()) != 1 {
		t.Fatal("poll did not drain event")
	}
	if res := decodeMap(t, handleCall("adapter.poll", "")); res["host"] == nil {
		t.Fatalf("adapter.poll missing host: %v", res)
	}
}

func TestSatoriStartFakeWebSocket(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/satori/v1/events" {
			http.NotFound(w, r)
			return
		}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		var identify map[string]any
		if err := ws.ReadJSON(&identify); err != nil {
			return
		}
		if identify["op"] != float64(3) {
			return
		}
		body, _ := identify["body"].(map[string]any)
		if body["token"] != "tok154" {
			return
		}
		_ = ws.WriteJSON(map[string]any{"op": 4, "body": map[string]any{
			"logins": []map[string]any{{"platform": "qq", "user": map[string]any{"id": "sbot", "name": "Sbot"}}},
		}})
		_ = ws.WriteJSON(map[string]any{"op": 0, "body": map[string]any{
			"type": "message-created", "sn": 1, "timestamp": 1700000000,
			"message": map[string]any{"id": "m-9", "content": "hello <at id=\"u-2\"/>"},
			"user":    map[string]any{"id": "u-1", "name": "alice"},
			"channel": map[string]any{"id": "chan-9"},
			"guild":   map[string]any{"id": "g-9", "name": "G9"},
			"login":   map[string]any{"platform": "qq", "user": map[string]any{"id": "sbot", "name": "Sbot"}},
		}})
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	a := newPluginAdapter()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/satori/v1/events"
	cfg := map[string]any{"instances": []map[string]any{{
		"name": "s1", "endpoint": wsURL, "api_base_url": srv.URL, "token": "tok154",
		"auto_reconnect": false, "heartbeat_interval": 60,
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
				if p["bot_id"] == "sbot" && p["nickname"] == "Sbot" {
					connected = true
				}
			case "event":
				ev, _ := p["event"].(map[string]any)
				if ev["message_id"] == "m-9" && ev["text"] == "hello @u-2" && ev["group_id"] == "chan-9" {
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
	found := false
	for _, call := range calls {
		var p map[string]any
		_ = json.Unmarshal(call.Payload, &p)
		if p["action"] == "bot_disconnected" && p["bot_id"] == "sbot" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing bot_disconnected: %+v", calls)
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
}

func TestConvertSatoriButtonAndMediaElements(t *testing.T) {
	content := `<file src="https://e/f.txt" name="a.txt" size="12"/><audio src="https://e/a.mp3"/><video src="https://e/v.mp4"/><face id="1" name="smile"/>`
	ev := satoriEventData{
		Type:      "interaction/button",
		Timestamp: 1700000000,
		Button:    map[string]any{"id": "btn-1", "arguments": map[string]any{"ok": true}},
		User:      &satoriUser{ID: "u-1", Name: "alice"},
		Channel:   &satoriChannel{ID: "chan-1"},
		Guild:     &satoriGuild{ID: "g-1", Name: "G"},
		Member:    &satoriMember{Role: "admin"},
		Login:     &satoriLogin{Platform: "qq", User: satoriUser{ID: "bot-1"}},
	}
	btn := convertSatoriEvent(ev, satoriLogin{}, 1800000000)
	if btn == nil {
		t.Fatal("nil button event")
	}
	if btn.Kind != "notice" || btn.NoticeType != "interaction/button" || btn.Type != "notice.interaction.button" {
		t.Fatalf("bad button kind: %+v", btn)
	}
	if btn.BotID != "bot-1" || btn.UserID != "u-1" || btn.GroupID != "chan-1" || btn.MessageID != "btn-1" || btn.Sender.Role != "admin" {
		t.Fatalf("bad button fields: %+v", btn)
	}
	if !strings.Contains(btn.Text, "btn-1") || !strings.Contains(btn.Text, `"ok":true`) {
		t.Fatalf("bad button text: %q", btn.Text)
	}

	msgEv := satoriEventData{
		Type:    "message-created",
		Message: &satoriMessage{ID: "m-1", Content: content},
		User:    &satoriUser{ID: "u-1", Name: "alice"},
		Login:   &satoriLogin{Platform: "qq", User: satoriUser{ID: "bot-1"}},
	}
	p := convertSatoriEvent(msgEv, satoriLogin{}, 1800000000)
	if p == nil {
		t.Fatal("nil media event")
	}
	segs := p.Message.Segments
	if len(segs) != 4 || segs[0].Type != "file" || segs[1].Type != "audio" || segs[2].Type != "video" || segs[3].Type != "face" {
		t.Fatalf("bad media segments: %+v", segs)
	}
	if segs[0].Data["name"] != "a.txt" || segs[0].Data["size"] != "12" || segs[1].Data["url"] != "https://e/a.mp3" || segs[3].Data["name"] != "smile" {
		t.Fatalf("bad media metadata: %+v", segs)
	}
	if p.Text != "[file][audio][video][face:smile]" {
		t.Fatalf("bad media text: %q", p.Text)
	}
}

func TestSatoriUploadResourcesAndPrivateChannelLookup(t *testing.T) {
	var uploadCalls, createCalls, channelCalls int
	var lastBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload":
			uploadCalls++
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
				w.WriteHeader(400)
				return
			}
			f, h, err := r.FormFile("file")
			if err != nil {
				t.Errorf("form: %v", err)
				w.WriteHeader(400)
				return
			}
			raw, _ := io.ReadAll(f)
			if h.Filename != "a.png" || string(raw) != "img-bytes" {
				t.Errorf("bad upload %s %q", h.Filename, raw)
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"res-1","url":"https://cdn.example/r.png"}}`))
		case "/message.create":
			createCalls++
			raw, _ := io.ReadAll(r.Body)
			lastBody = nil
			_ = json.Unmarshal(raw, &lastBody)
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"sm-2"}}`))
		case "/user.channel.create":
			channelCalls++
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"priv-chan-9"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "s1", Endpoint: "ws://127.0.0.1:1/x", APIBaseURL: srv.URL, Token: "tok", MaxUploadBytes: 1 << 20}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	c := newSatoriClient(cfg)
	c.logins = []satoriLogin{{Platform: "qq", User: satoriUser{ID: "bot-1", Name: "Bot"}}}
	c.online = true
	a.clients = []*satoriClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true

	payload := `{"bot_id":"bot-1","target":{"type":"group","group_id":"chan-1"},"message":{"segments":[{"type":"image","attachment":{"data":"aW1nLWJ5dGVz","name":"a.png","mime":"image/png"}}]}}`
	if _, err := a.Send([]byte(payload)); err != nil {
		t.Fatalf("upload send: %v", err)
	}
	if uploadCalls != 1 || createCalls != 1 {
		t.Fatalf("calls upload=%d create=%d", uploadCalls, createCalls)
	}
	if lastBody["content"] != `<img src="https://cdn.example/r.png"/>` {
		t.Fatalf("bad content: %v", lastBody["content"])
	}
	res, _ := lastBody["resources"].([]any)
	if len(res) != 1 || res[0].(map[string]any)["id"] != "res-1" {
		t.Fatalf("bad resources: %v", lastBody["resources"])
	}

	// Private send without cached channel queries user.channel.create once.
	if _, err := a.Send([]byte(`{"bot_id":"bot-1","target":{"type":"private","user_id":"u-9"},"message":"hi"}`)); err != nil {
		t.Fatalf("private send: %v", err)
	}
	if channelCalls != 1 || lastBody["channel_id"] != "priv-chan-9" {
		t.Fatalf("private lookup failed: calls=%d body=%v", channelCalls, lastBody)
	}
	if _, err := a.Send([]byte(`{"bot_id":"bot-1","target":{"type":"private","user_id":"u-9"},"message":"hi2"}`)); err != nil {
		t.Fatalf("private cached send: %v", err)
	}
	if channelCalls != 1 || lastBody["channel_id"] != "priv-chan-9" {
		t.Fatalf("private channel not cached: calls=%d body=%v", channelCalls, lastBody)
	}
}

func TestSatoriGuildCacheAndMemberLookup(t *testing.T) {
	var guildCalls, memberCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		switch r.URL.Path {
		case "/guild.get":
			guildCalls++
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":"g-1","name":"Guild One"}}`))
		case "/guild.member.list":
			memberCalls++
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[{"user":{"id":"u-1","name":"alice"},"nick":"Alice","roles":["admin"]}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "s1", Endpoint: "ws://127.0.0.1:1/x", APIBaseURL: srv.URL, CacheTTL: 60}
	normalizeInstance(&cfg, 0)
	a := newPluginAdapter()
	c := newSatoriClient(cfg)
	c.logins = []satoriLogin{{Platform: "qq", User: satoriUser{ID: "bot-1"}}}
	a.clients = []*satoriClient{c}
	a.instances = []InstanceConfig{cfg}
	a.started = true

	g1, err := a.API([]byte(`{"action":"get_guild","params":{"guild_id":"g-1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if g1.(map[string]any)["cached"] != false {
		t.Fatalf("first guild call should miss cache: %v", g1)
	}
	g2, err := a.API([]byte(`{"action":"get_guild","params":{"guild_id":"g-1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if g2.(map[string]any)["cached"] != true || guildCalls != 1 {
		t.Fatalf("guild cache miss: calls=%d %v", guildCalls, g2)
	}
	m, err := a.API([]byte(`{"action":"get_guild_member","params":{"guild_id":"g-1","user_id":"u-1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	mm := m.(map[string]any)
	if mm["cached"] != false || memberCalls != 1 {
		t.Fatalf("member lookup: %v calls=%d", mm, memberCalls)
	}
	member := mm["member"].(map[string]any)
	if member["nick"] != "Alice" {
		t.Fatalf("bad member: %v", member)
	}
	if _, err := a.API([]byte(`{"action":"get_guild_member","params":{"guild_id":"g-1","user_id":"u-1"}}`)); err != nil {
		t.Fatal(err)
	}
	if memberCalls != 1 {
		t.Fatalf("member cache not used: %d", memberCalls)
	}
}
