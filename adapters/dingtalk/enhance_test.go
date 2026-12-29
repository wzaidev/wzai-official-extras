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
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestDingtalkEventAndCardConverters(t *testing.T) {
	cardRaw := []byte(`{
		"cardInstanceId":"card-1","outTrackId":"track-1","userId":"staff-9",
		"conversationId":"cid-9","actionIds":["act-1"],
		"cardPrivateData":{"key":"value"},"content":"clicked"
	}`)
	ev, staff, ok := convertDingtalkCardEvent(cardRaw, "bot-1", 100)
	if !ok || ev == nil {
		t.Fatal("card callback should convert")
	}
	if ev.Kind != "interaction" || ev.Type != "interaction.card" || ev.UserID != "staff-9" || ev.GroupID != "cid-9" {
		t.Fatalf("card core fields wrong: %+v", ev)
	}
	if ev.MessageType != "group" || ev.SubType != "act-1" || ev.EventID != "card-1" || staff != "staff-9" {
		t.Fatalf("card identity wrong: %+v staff=%s", ev, staff)
	}
	if ev.Interaction == nil || ev.Interaction.CardInstanceID != "card-1" || ev.Interaction.ActionID != "act-1" ||
		ev.Interaction.CardData["key"] != "value" || ev.Interaction.CardPrivateData["key"] != "value" {
		t.Fatalf("card interaction wrong: %+v", ev.Interaction)
	}
	if ev.Text == "" || !ev.IsToMe || ev.Message == nil || len(ev.Message.Segments) < 2 {
		t.Fatalf("card text/segments wrong: %+v", ev)
	}

	eventRaw := []byte(`{"eventId":"e-1","userId":"staff-2","openConversationId":"cid-2","content":"something happened","extra":{"a":1}}`)
	eev := convertDingtalkEvent("/v1.0/event/callback", eventRaw, "bot-1", "hdr-1", 200)
	if eev == nil {
		t.Fatal("event should convert")
	}
	if eev.Kind != "event" || eev.Type != "event.v1.0.event.callback" || eev.SubType != "/v1.0/event/callback" {
		t.Fatalf("event type fields wrong: %+v", eev)
	}
	if eev.EventID != "hdr-1" || eev.UserID != "staff-2" || eev.GroupID != "cid-2" || eev.Text != "something happened" {
		t.Fatalf("event fields wrong: %+v", eev)
	}
	if eev.EventData == nil || eev.EventData["eventId"] != "e-1" {
		t.Fatalf("event data missing: %+v", eev.EventData)
	}
}

func TestDingtalkStreamEventsCardsAndInboundMedia(t *testing.T) {
	defaultAdapter = newPluginAdapter()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	var srvURL string
	var openBody string
	var mu sync.Mutex
	ackCh := make(chan map[string]any, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/gateway/connections/open":
			buf, _ := io.ReadAll(r.Body)
			mu.Lock()
			openBody = string(buf)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"endpoint": "ws" + strings.TrimPrefix(srvURL, "http") + "/ws", "ticket": "t1"})
		case "/ws":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			frames := []map[string]any{
				{
					"specVersion": "1.0", "type": "EVENT",
					"headers": map[string]string{"topic": "/v1.0/event/callback", "messageId": "evt-msg-1"},
					"data":    `{"eventId":"e-1","userId":"staff-9","content":"event body"}`,
				},
				{
					"specVersion": "1.0", "type": "CALLBACK",
					"headers": map[string]string{"topic": "/v1.0/card/instances/callback", "messageId": "card-msg-1"},
					"data":    `{"cardInstanceId":"card-1","userId":"staff-9","conversationId":"cid-9","actionIds":["act-1"],"cardPrivateData":{"k":"v"}}`,
				},
				{
					"specVersion": "1.0", "type": "CALLBACK",
					"headers": map[string]string{"topic": "/v1.0/im/bot/messages/get", "messageId": "pic-msg-1"},
					"data":    `{"msgId":"m-pic","conversationType":"2","conversationId":"cid-1","senderId":"u-1","msgtype":"picture","content":{"downloadCode":"dc-pic"},"robotCode":"id-1"}`,
				},
			}
			for _, frame := range frames {
				if err := conn.WriteJSON(frame); err != nil {
					return
				}
				_, raw, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var ack map[string]any
				_ = json.Unmarshal(raw, &ack)
				ackCh <- ack
			}
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		case "/v1.0/oauth2/accessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok", "expireIn": 7200})
		case "/v1.0/robot/messageFiles/download":
			buf, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(buf), `"downloadCode":"dc-pic"`) {
				http.Error(w, "bad download body", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"downloadUrl": srvURL + "/media/pic.png"})
		case "/media/pic.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PICDATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	oldOpen, oldBase, oldOAuth := dingtalkOpenURL, dingtalkAPIBase, dingtalkOAuthURL
	dingtalkOpenURL = srv.URL + "/v1.0/gateway/connections/open"
	dingtalkAPIBase = srv.URL
	dingtalkOAuthURL = srv.URL + "/v1.0/oauth2/accessToken"
	defer func() {
		dingtalkOpenURL, dingtalkAPIBase, dingtalkOAuthURL = oldOpen, oldBase, oldOAuth
	}()

	cfg := `{"instances":[{"name":"main","client_id":"id-1","client_secret":"secret-1","reconnect":false,"enable_events":true,"download_inbound_media":true}]}`
	if err := defaultAdapter.Start([]byte(cfg)); err != nil {
		t.Fatal(err)
	}
	defer defaultAdapter.Stop("cleanup")

	for i := 0; i < 3; i++ {
		select {
		case ack := <-ackCh:
			if ack["code"].(float64) != 200 {
				t.Fatalf("ack %d wrong: %v", i, ack)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing ack %d", i)
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	var seenEvent, seenCard, seenMedia bool
	for time.Now().Before(deadline) && (!seenEvent || !seenCard || !seenMedia) {
		for _, call := range defaultAdapter.Poll() {
			var p map[string]any
			_ = json.Unmarshal(call.Payload, &p)
			if p["action"] != "event" {
				continue
			}
			raw, _ := json.Marshal(p["event"])
			evJSON := string(raw)
			if strings.Contains(evJSON, `"kind":"event"`) && strings.Contains(evJSON, `"type":"event.v1.0.event.callback"`) &&
				strings.Contains(evJSON, `"content":"event body"`) {
				seenEvent = true
			}
			if strings.Contains(evJSON, `"kind":"interaction"`) && strings.Contains(evJSON, `"type":"interaction.card"`) &&
				strings.Contains(evJSON, `"card_instance_id":"card-1"`) && strings.Contains(evJSON, `"action_id":"act-1"`) {
				seenCard = true
			}
			if strings.Contains(evJSON, `"message_id":"m-pic"`) && strings.Contains(evJSON, `"url":"`+srvURL+`/media/pic.png"`) &&
				strings.Contains(evJSON, `"base64":"`+base64.StdEncoding.EncodeToString([]byte("PICDATA"))+`"`) {
				seenMedia = true
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !seenEvent || !seenCard || !seenMedia {
		t.Fatalf("stream events incomplete: event=%v card=%v media=%v", seenEvent, seenCard, seenMedia)
	}
	mu.Lock()
	open := openBody
	mu.Unlock()
	if !strings.Contains(open, `"topic":"/v1.0/event/callback"`) || !strings.Contains(open, `"type":"EVENT"`) {
		t.Fatalf("EVENT subscription missing: %s", open)
	}
}

func TestDingtalkOutboundMediaAtQuoteMarkdown(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	var uploadNames []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok", "expireIn": 7200})
		case "/v1.0/robot/messageFiles/upload":
			_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			mr := multipart.NewReader(strings.NewReader(string(body)), params["boundary"])
			name := ""
			if part, err := mr.NextPart(); err == nil {
				name = part.FileName()
				if part.FormName() != "file" {
					http.Error(w, "bad field", http.StatusBadRequest)
					return
				}
				_, _ = io.ReadAll(part)
			}
			mu.Lock()
			uploadNames = append(uploadNames, name+"?robot="+r.URL.Query().Get("robotCode"))
			mu.Unlock()
			if strings.HasSuffix(name, ".png") {
				_ = json.NewEncoder(w).Encode(map[string]any{"url": "https://example.com/uploaded.png"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"downloadCode": "dc-" + name, "fileName": name})
		case "/v1.0/robot/groupMessages/send":
			mu.Lock()
			requests = append(requests, "SEND "+string(body))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"processQueryKey": "pqk"})
		case "/v.mp4":
			_, _ = w.Write([]byte("VIDEO"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldBase, oldOAuth := dingtalkAPIBase, dingtalkOAuthURL
	dingtalkAPIBase, dingtalkOAuthURL = srv.URL, srv.URL+"/v1.0/oauth2/accessToken"
	defer func() { dingtalkAPIBase, dingtalkOAuthURL = oldBase, oldOAuth }()

	tmp := t.TempDir()
	audioPath := filepath.Join(tmp, "voice.ogg")
	if err := os.WriteFile(audioPath, []byte("AUDIO"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := InstanceConfig{Name: "main", ClientID: "id", ClientSecret: "secret", RobotCode: "robot-1", BotID: "id", MediaMaxBytes: 1 << 20}
	c := newDingtalkClient(cfg)
	ctx := context.Background()
	sent, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "cid-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "reply", Data: map[string]string{"id": "m0"}},
		{Type: "text", Data: map[string]string{"text": "hello "}},
		{Type: "at", Data: map[string]string{"qq": "u1"}},
		{Type: "file", Data: map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte("PDF")), "name": "report.pdf", "mime": "application/pdf"}},
		{Type: "record", Data: map[string]string{"file": audioPath, "name": "voice.ogg"}},
		{Type: "video", Data: map[string]string{"url": srv.URL + "/v.mp4", "name": "clip.mp4"}},
		{Type: "image", Data: map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte("PNG")), "name": "pic.png"}},
	}})
	if err != nil || sent.MessageID != "pqk" {
		t.Fatalf("media send: %+v %v", sent, err)
	}
	// Markdown mode with quote/at fields.
	c.cfg.Markdown = true
	if _, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "cid-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "reply", Data: map[string]string{"id": "m1"}},
		{Type: "text", Data: map[string]string{"text": "md body"}},
		{Type: "at", Data: map[string]string{"qq": "u2"}},
	}}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	joined := strings.Join(requests, "\n")
	names := strings.Join(uploadNames, "\n")
	mu.Unlock()
	if !strings.Contains(joined, `"msgKey":"sampleText"`) || !strings.Contains(joined, `atUsers`) ||
		!strings.Contains(joined, `\"atUsers\":[\"u1\"]`) || !strings.Contains(joined, `[引用 #m0] hello @u1`) {
		t.Fatalf("text at/quote payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msgKey":"sampleFile"`) || !strings.Contains(joined, `\"fileType\":\"pdf\"`) ||
		!strings.Contains(joined, `\"fileName\":\"report.pdf\"`) || !strings.Contains(joined, `\"downloadCode\":\"dc-report.pdf\"`) {
		t.Fatalf("file payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msgKey":"sampleAudio"`) || !strings.Contains(joined, `\"downloadCode\":\"dc-voice.ogg\"`) {
		t.Fatalf("audio payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msgKey":"sampleVideo"`) || !strings.Contains(joined, `\"downloadCode\":\"dc-clip.mp4\"`) ||
		!strings.Contains(joined, `\"videoType\":\"mp4\"`) {
		t.Fatalf("video payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msgKey":"sampleImageMsg"`) || !strings.Contains(joined, `\"photoURL\":\"https://example.com/uploaded.png\"`) {
		t.Fatalf("uploaded image payload missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msgKey":"sampleMarkdown"`) || !strings.Contains(joined, `\"atUsers\":[\"u2\"]`) ||
		!strings.Contains(joined, `引用 #m1`) {
		t.Fatalf("markdown at/quote payload missing:\n%s", joined)
	}
	if !strings.Contains(names, "report.pdf?robot=robot-1") || !strings.Contains(names, "voice.ogg?robot=robot-1") ||
		!strings.Contains(names, "clip.mp4?robot=robot-1") || !strings.Contains(names, "pic.png?robot=robot-1") {
		t.Fatalf("upload names/robotCode wrong:\n%s", names)
	}
}
