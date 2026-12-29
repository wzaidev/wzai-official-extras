package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestLarkOutboundFileAudioVideoUpload(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	type uploadInfo struct {
		fileType string
		fileName string
		data     string
	}
	var uploads []uploadInfo
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path+" "+r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/im/v1/files":
			_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			mr := multipart.NewReader(strings.NewReader(string(body)), params["boundary"])
			info := uploadInfo{}
			for {
				part, err := mr.NextPart()
				if err != nil {
					break
				}
				raw, _ := io.ReadAll(part)
				switch part.FormName() {
				case "file_type":
					info.fileType = string(raw)
				case "file_name":
					info.fileName = string(raw)
				case "file":
					info.data = string(raw)
				}
			}
			mu.Lock()
			uploads = append(uploads, info)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"file_key": "fk_" + info.fileType}})
		case "/open-apis/im/v1/images":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"image_key": "img_uploaded"}})
		case "/open-apis/im/v1/messages":
			mu.Lock()
			requests[len(requests)-1] += " body=" + string(body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message_id": "om_sent"}})
		case "/v.mp4":
			_, _ = w.Write([]byte("VIDEO"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "l", AppID: "cli_1", AppSecret: "sec", Domain: srv.URL, BotID: "cli_1", MaxDownloadBytes: 1 << 20}
	c := newLarkClient(cfg)
	ctx := context.Background()
	sent, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "oc_1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "file", Data: map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte("PDF")), "name": "a.pdf", "mime": "application/pdf"}},
		{Type: "record", Data: map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte("OGG")), "name": "v.ogg"}},
		{Type: "video", Data: map[string]string{"url": srv.URL + "/v.mp4", "name": "clip.mp4"}},
		{Type: "image", Data: map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte("PNG")), "name": "pic.png"}},
	}})
	if err != nil || sent.MessageID != "om_sent" {
		t.Fatalf("media send: %+v %v", sent, err)
	}
	mu.Lock()
	joined := strings.Join(requests, "\n")
	uploadCopy := append([]uploadInfo(nil), uploads...)
	mu.Unlock()
	if len(uploadCopy) != 3 {
		t.Fatalf("expected 3 file uploads, got %+v", uploadCopy)
	}
	wantTypes := []string{"pdf", "opus", "mp4"}
	wantNames := []string{"a.pdf", "v.ogg", "clip.mp4"}
	wantData := []string{"PDF", "OGG", "VIDEO"}
	for i := range wantTypes {
		if uploadCopy[i].fileType != wantTypes[i] || uploadCopy[i].fileName != wantNames[i] || uploadCopy[i].data != wantData[i] {
			t.Fatalf("upload %d wrong: %+v", i, uploadCopy[i])
		}
	}
	for _, want := range []string{`"msg_type":"file"`, `"msg_type":"audio"`, `"msg_type":"media"`, `\"file_key\":\"fk_pdf\"`, `\"file_key\":\"fk_opus\"`, `\"file_key\":\"fk_mp4\"`, `"msg_type":"image"`, `\"image_key\":\"img_uploaded\"`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("request missing %s:\n%s", want, joined)
		}
	}
}

func TestLarkInboundResourceDownloadSaveAndAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/im/v1/messages/om_1/resources/file_1":
			if r.URL.Query().Get("type") != "image" {
				http.Error(w, "bad type", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("IMG-BYTES"))
		case "/open-apis/im/v1/messages/om_1/resources/file_2":
			if r.URL.Query().Get("type") != "file" {
				http.Error(w, "bad type", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("FILE-BYTES"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	auto := true
	cfg := InstanceConfig{
		Name: "l", AppID: "cli_1", AppSecret: "sec", Domain: srv.URL, BotID: "cli_1",
		DownloadDir: dir, AutoDownloadMedia: &auto, MaxDownloadBytes: 100,
	}
	a := newPluginAdapter()
	in := newLarkInstance(cfg, a)
	in.setOnline(true, "ou_bot", "cli_1")
	a.instances = []*larkInstance{in}
	a.started = true

	payload := map[string]any{
		"header": map[string]any{"event_id": "evt-media-1", "event_type": "im.message.receive_v1"},
		"event": map[string]any{
			"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_u"}},
			"message": map[string]any{
				"message_id": "om_1", "chat_id": "oc_1", "chat_type": "group", "message_type": "image",
				"content": `{"image_key":"file_1"}`,
			},
		},
	}
	in.processEventPayload(a, payload, "")
	calls := a.Poll()
	if len(calls) != 1 {
		t.Fatalf("expected media event, got %d", len(calls))
	}
	var callPayload map[string]any
	_ = json.Unmarshal(calls[0].Payload, &callPayload)
	evRaw, _ := json.Marshal(callPayload["event"])
	evJSON := string(evRaw)
	if !strings.Contains(evJSON, `"file_path"`) || !strings.Contains(evJSON, `"mime":"image/png"`) || !strings.Contains(evJSON, `"size":"9"`) {
		t.Fatalf("media event missing metadata: %s", evJSON)
	}
	var ev struct {
		Message struct {
			Segments []Segment `json:"segments"`
		} `json:"message"`
	}
	_ = json.Unmarshal(evRaw, &ev)
	savedPath := ""
	for _, s := range ev.Message.Segments {
		if s.Type == "image" {
			savedPath = s.Data["file_path"]
		}
	}
	if savedPath == "" {
		t.Fatalf("saved path missing: %s", evJSON)
	}
	content, err := os.ReadFile(savedPath)
	if err != nil || string(content) != "IMG-BYTES" {
		t.Fatalf("saved file wrong path=%q content=%q err=%v", savedPath, string(content), err)
	}
	if filepath.Dir(savedPath) != filepath.Clean(dir) {
		t.Fatalf("saved outside download dir: %q", savedPath)
	}

	// API download_resource returns bytes + saved path.
	res, err := a.API([]byte(`{"bot_id":"cli_1","action":"download_resource","params":{"message_id":"om_1","file_key":"file_2","type":"file","name":"doc.bin"}}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["base64"] != base64.StdEncoding.EncodeToString([]byte("FILE-BYTES")) || m["size"] != 10 {
		t.Fatalf("download_resource result=%v", m)
	}
	sp, _ := m["saved_path"].(string)
	if sp == "" {
		t.Fatalf("saved_path missing: %v", m)
	}
	cdata, _ := os.ReadFile(sp)
	if string(cdata) != "FILE-BYTES" {
		t.Fatalf("api saved content=%q", string(cdata))
	}

	// Size limit enforced.
	small := cfg
	small.MaxDownloadBytes = 5
	smallClient := newLarkClient(small)
	if _, _, err := smallClient.downloadMessageResource(context.Background(), "om_1", "file_1", "image"); err == nil {
		t.Fatal("oversized resource should fail")
	}
}

func TestLarkUserLookupCacheFallbackAndEnrichment(t *testing.T) {
	var mu sync.Mutex
	userCalls := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case strings.HasPrefix(r.URL.Path, "/open-apis/contact/v3/users/"):
			id := strings.TrimPrefix(r.URL.Path, "/open-apis/contact/v3/users/")
			mu.Lock()
			userCalls[id]++
			mu.Unlock()
			if id == "ou_1" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"user": map[string]any{"name": "Alice", "open_id": id}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991663, "msg": "not found"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	enrich := true
	cfg := InstanceConfig{Name: "l", AppID: "cli_1", AppSecret: "sec", Domain: srv.URL, BotID: "cli_1", EnrichUserNames: &enrich, UserCacheSeconds: 600}
	a := newPluginAdapter()
	in := newLarkInstance(cfg, a)
	in.setOnline(true, "ou_bot", "cli_1")
	a.instances = []*larkInstance{in}
	a.started = true

	res, err := a.API([]byte(`{"bot_id":"cli_1","action":"get_user_info","params":{"user_id":"ou_1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if m := res.(map[string]any); m["nickname"] != "Alice" || m["resolved"] != true {
		t.Fatalf("user info=%v", m)
	}
	if _, err := a.API([]byte(`{"bot_id":"cli_1","action":"get_user_info","params":{"user_id":"ou_1"}}`)); err != nil {
		t.Fatal(err)
	}
	res, err = a.API([]byte(`{"bot_id":"cli_1","action":"get_user_info","params":{"user_id":"ou_missing_long_id"}}`))
	if err != nil {
		t.Fatal(err)
	}
	fb := res.(map[string]any)
	if fb["resolved"] != false || fb["nickname"] != "ou_missi" {
		t.Fatalf("fallback result=%v", fb)
	}
	mu.Lock()
	calls := userCalls["ou_1"]
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("user cache not used, calls=%d", calls)
	}

	// Inbound event sender nickname enriched via cached lookup.
	payload := map[string]any{
		"header": map[string]any{"event_id": "evt-user-1", "event_type": "im.message.receive_v1"},
		"event": map[string]any{
			"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_1"}},
			"message": map[string]any{
				"message_id": "om_u1", "chat_id": "oc_1", "chat_type": "group", "message_type": "text",
				"content": `{"text":"hi"}`,
			},
		},
	}
	in.processEventPayload(a, payload, "")
	evCalls := a.Poll()
	if len(evCalls) != 1 {
		t.Fatalf("expected one event, got %d", len(evCalls))
	}
	var cp map[string]any
	_ = json.Unmarshal(evCalls[0].Payload, &cp)
	evRaw, _ := json.Marshal(cp["event"])
	if !strings.Contains(string(evRaw), `"nickname":"Alice"`) {
		t.Fatalf("event nickname not enriched: %s", evRaw)
	}

	// Failing lookup keeps open_id prefix fallback for inbound events.
	payload["header"].(map[string]any)["event_id"] = "evt-user-2"
	payload["event"].(map[string]any)["sender"].(map[string]any)["sender_id"] = map[string]any{"open_id": "ou_missing_long_id"}
	payload["event"].(map[string]any)["message"].(map[string]any)["message_id"] = "om_u2"
	in.processEventPayload(a, payload, "")
	evCalls = a.Poll()
	if len(evCalls) != 1 {
		t.Fatalf("expected fallback event, got %d", len(evCalls))
	}
	var cp2 map[string]any
	_ = json.Unmarshal(evCalls[0].Payload, &cp2)
	evRaw, _ = json.Marshal(cp2["event"])
	if !strings.Contains(string(evRaw), `"nickname":"ou_missi"`) {
		t.Fatalf("fallback nickname wrong: %s", evRaw)
	}
}

func TestLarkCardActionParseAndWebhook(t *testing.T) {
	payload := map[string]any{
		"schema": "2.0",
		"token":  "card-token",
		"header": map[string]any{"event_id": "evt-card-1", "event_type": "card.action.trigger"},
		"event": map[string]any{
			"operator": map[string]any{"open_id": "ou_op"},
			"token":    "card-token",
			"context":  map[string]any{"open_chat_id": "oc_1", "open_message_id": "om_card"},
			"action": map[string]any{
				"tag":        "button",
				"name":       "btn-1",
				"value":      map[string]any{"action": "approve"},
				"form_value": map[string]any{"field": "x"},
			},
		},
	}
	ev, ok := convertLarkCardAction(payload, "cli_1", 100)
	if !ok || ev == nil {
		t.Fatal("card action should convert")
	}
	if ev.Kind != "interaction" || ev.Type != "interaction.card" || ev.UserID != "ou_op" || ev.GroupID != "oc_1" ||
		ev.MessageID != "om_card" || ev.EventID != "evt-card-1" || ev.SubType != "btn-1" {
		t.Fatalf("card action core fields wrong: %+v", ev)
	}
	if ev.Interaction == nil || ev.Interaction.Token != "card-token" || ev.Interaction.ActionTag != "button" ||
		ev.Interaction.ActionName != "btn-1" || !strings.Contains(ev.Interaction.ActionValue, "approve") ||
		ev.Interaction.FormValue["field"] != "x" {
		t.Fatalf("card interaction wrong: %+v", ev.Interaction)
	}
	var sawButton bool
	for _, s := range ev.Message.Segments {
		if s.Type == "button" && s.Data["id"] == "btn-1" {
			sawButton = true
		}
	}
	if !sawButton {
		t.Fatalf("button segment missing: %+v", ev.Message.Segments)
	}

	cfg := InstanceConfig{Name: "l", AppID: "cli_1", AppSecret: "sec", Host: "127.0.0.1", Path: "/cb", BotOpenID: "ou_bot"}
	in, a := newTestLarkInstance(t, cfg)
	body, _ := json.Marshal(payload)
	rec := httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("card webhook status=%d body=%s", rec.Code, rec.Body.String())
	}
	calls := a.Poll()
	if len(calls) != 1 || !strings.Contains(string(calls[0].Payload), `"type":"interaction.card"`) {
		t.Fatalf("card webhook event=%+v", calls)
	}
	// Duplicate event id is dropped.
	rec = httptest.NewRecorder()
	in.handleWebhook(rec, httptest.NewRequest(http.MethodPost, "/cb", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK || len(a.Poll()) != 0 {
		t.Fatalf("duplicate card webhook not dropped status=%d", rec.Code)
	}
}

func TestLarkLongConnectionWebSocketReconnectAndEvents(t *testing.T) {
	oldDelay := larkWSReconnectDelay
	larkWSReconnectDelay = 20 * time.Millisecond
	defer func() { larkWSReconnectDelay = oldDelay }()

	defaultAdapter = newPluginAdapter()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var srvURL string
	var connCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/bot/v3/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"app_name": "WSBot", "open_id": "ou_bot", "app_id": "cli_ws"}})
		case "/callback/ws/endpoint":
			buf, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(buf), `"AppID":"cli_ws"`) {
				http.Error(w, "bad app id", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"URL": "ws" + strings.TrimPrefix(srvURL, "http") + "/ws"}})
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			n := connCount.Add(1)
			if n == 1 {
				_ = conn.WriteJSON(map[string]any{
					"schema": "2.0",
					"header": map[string]any{"event_id": "evt-ws-1", "event_type": "im.message.receive_v1"},
					"event": map[string]any{
						"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_u"}},
						"message": map[string]any{
							"message_id": "om_ws_1", "chat_id": "oc_1", "chat_type": "group", "message_type": "text",
							"content": `{"text":"first"}`,
						},
					},
				})
				_ = conn.WriteJSON(map[string]any{"type": "ping"})
				time.Sleep(100 * time.Millisecond)
				_ = conn.Close()
				return
			}
			_ = conn.WriteJSON(map[string]any{
				"schema": "2.0",
				"header": map[string]any{"event_id": "evt-ws-2", "event_type": "im.message.receive_v1"},
				"event": map[string]any{
					"sender": map[string]any{"sender_type": "user", "sender_id": map[string]any{"open_id": "ou_u"}},
					"message": map[string]any{
						"message_id": "om_ws_2", "chat_id": "oc_1", "chat_type": "group", "message_type": "text",
						"content": `{"text":"second"}`,
					},
				},
			})
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	cfg := `{"instances":[{"name":"l","app_id":"cli_ws","app_secret":"sec","domain":"` + srv.URL + `","host":"127.0.0.1","port":0,"connection_mode":"socket","reconnect":false}]}`
	if err := defaultAdapter.Start([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	defer defaultAdapter.Stop("cleanup")
	// Socket mode must not bind an HTTP listener.
	insts := defaultAdapter.Instances()
	if len(insts) != 1 || insts[0].BotID != "cli_ws" {
		t.Fatalf("instances=%+v", insts)
	}
	status := handleCall("adapter.api", `{"bot_id":"cli_ws","action":"get_status","params":{}}`)
	if !strings.Contains(status, `"connection_mode":"socket"`) || !strings.Contains(status, `"address":""`) {
		t.Fatalf("socket status=%s", status)
	}
	deadline := time.Now().Add(5 * time.Second)
	seen1, seen2 := false, false
	for time.Now().Before(deadline) && (!seen1 || !seen2) {
		for _, call := range defaultAdapter.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] != "event" {
				continue
			}
			raw, _ := json.Marshal(p["event"])
			s := string(raw)
			if strings.Contains(s, `"message_id":"om_ws_1"`) && strings.Contains(s, `"text":"first"`) {
				seen1 = true
			}
			if strings.Contains(s, `"message_id":"om_ws_2"`) && strings.Contains(s, `"text":"second"`) {
				seen2 = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !seen1 || !seen2 {
		t.Fatalf("long connection events incomplete: first=%v second=%v conns=%d", seen1, seen2, connCount.Load())
	}
}
