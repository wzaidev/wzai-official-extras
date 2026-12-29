package main

import (
	"bytes"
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
)

func TestQQMediaUploadAndChannelMultipart(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	var channelField string
	var channelFileContent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path+" "+string(body))
		mu.Unlock()
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 7200})
		case "/v2/groups/g-1/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"file_info": "fi-group"})
		case "/v2/groups/g-1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg-group"})
		case "/v2/users/u-1/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"file_info": "fi-user"})
		case "/v2/users/u-1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg-user"})
		case "/channels/chan-1/files":
			_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if mr := multipart.NewReader(bytes.NewReader(body), params["boundary"]); mr != nil {
				for {
					part, err := mr.NextPart()
					if err != nil {
						break
					}
					if part.FormName() == "file_image" {
						raw, _ := io.ReadAll(part)
						mu.Lock()
						channelField = part.FormName()
						channelFileContent = string(raw)
						mu.Unlock()
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "chan-file-id"})
		case "/channels/chan-1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "msg-chan"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldToken, oldBase := qqTokenURL, qqAPIBaseURL
	qqTokenURL, qqAPIBaseURL = srv.URL+"/token", srv.URL
	defer func() { qqTokenURL, qqAPIBaseURL = oldToken, oldBase }()

	cfg := InstanceConfig{Name: "main", AppID: "app", AppSecret: "secret", MediaMaxBytes: 1 << 20}
	c := newQQClient(cfg)
	c.setScene("chan-1", "channel")
	ctx := context.Background()

	// Base64 image to group.
	img := []byte("PNGDATA")
	sent, err := c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "g-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "text", Data: map[string]string{"text": "caption"}},
		{Type: "image", Data: map[string]string{"base64": base64.StdEncoding.EncodeToString(img), "name": "a.png"}},
	}})
	if err != nil || sent.MessageID != "msg-group" {
		t.Fatalf("group base64 send: %+v %v", sent, err)
	}

	// Local file as voice record to C2C.
	tmp := t.TempDir()
	local := filepath.Join(tmp, "voice.ogg")
	if err := os.WriteFile(local, []byte("localvoice"), 0o600); err != nil {
		t.Fatal(err)
	}
	sent, err = c.sendMessage(ctx, SendTarget{Type: "private", UserID: "u-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "record", Data: map[string]string{"file": local, "name": "voice.ogg"}},
	}})
	if err != nil || sent.MessageID != "msg-user" {
		t.Fatalf("c2c local voice send: %+v %v", sent, err)
	}

	// Video URL to group.
	sent, err = c.sendMessage(ctx, SendTarget{Type: "group", GroupID: "g-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "video", Data: map[string]string{"url": "https://example.com/v.mp4"}},
	}})
	if err != nil || sent.MessageID != "msg-group" {
		t.Fatalf("group video url send: %+v %v", sent, err)
	}

	// Channel image uses multipart /files upload then messages image id.
	sent, err = c.sendMessage(ctx, SendTarget{Type: "channel", GroupID: "chan-1"}, &OutgoingMessage{Segments: []Segment{
		{Type: "image", Data: map[string]string{"base64": base64.StdEncoding.EncodeToString([]byte("CHANIMG")), "name": "c.png"}},
	}})
	if err != nil || sent.MessageID != "msg-chan" {
		t.Fatalf("channel media send: %+v %v", sent, err)
	}

	mu.Lock()
	joined := strings.Join(requests, "\n")
	mu.Unlock()
	if !strings.Contains(joined, `"file_type":1`) || !strings.Contains(joined, `"file_type":3`) || !strings.Contains(joined, `"file_type":2`) {
		t.Fatalf("media file_type fields missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"file_data":"`+base64.StdEncoding.EncodeToString(img)+`"`) {
		t.Fatalf("base64 file_data missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"file_data":"`+base64.StdEncoding.EncodeToString([]byte("localvoice"))+`"`) {
		t.Fatalf("local file_data missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"url":"https://example.com/v.mp4"`) {
		t.Fatalf("video url missing:\n%s", joined)
	}
	if !strings.Contains(joined, `"msg_type":7`) || !strings.Contains(joined, `"file_info":"fi-group"`) || !strings.Contains(joined, `"content":"caption"`) {
		t.Fatalf("media message body missing:\n%s", joined)
	}
	if channelField != "file_image" || channelFileContent != "CHANIMG" {
		t.Fatalf("channel multipart wrong field=%q content=%q", channelField, channelFileContent)
	}
	if !strings.Contains(joined, `"image":"chan-file-id"`) {
		t.Fatalf("channel image id missing:\n%s", joined)
	}
}

func TestQQInboundAttachmentMetadataAndInteraction(t *testing.T) {
	raw := json.RawMessage(`{
		"id":"m-att","content":"file","author":{"user_openid":"u-1"},
		"attachments":[{"content_type":"application/pdf","filename":"doc.pdf","url":"https://example.com/doc.pdf","size":1234}]
	}`)
	ev, _, ok := convertQQEvent("C2C_MESSAGE_CREATE", raw, "bot", "app", 1)
	if !ok || ev == nil || len(ev.Message.Segments) < 2 {
		t.Fatalf("attachment event missing: %+v", ev)
	}
	found := false
	for _, s := range ev.Message.Segments {
		if s.Type == "file" {
			found = true
			if s.Data["mime"] != "application/pdf" || s.Data["size"] != "1234" || s.Data["url"] != "https://example.com/doc.pdf" {
				t.Fatalf("attachment metadata wrong: %+v", s)
			}
			if s.Attachment == nil || s.Attachment.Size != 1234 || s.Attachment.Mime != "application/pdf" {
				t.Fatalf("attachment struct wrong: %+v", s.Attachment)
			}
		}
	}
	if !found {
		t.Fatal("file segment missing")
	}

	interactionRaw := json.RawMessage(`{
		"id":"int-1","type":11,"chat_type":2,"group_openid":"g-1",
		"user_openid":"u-9","message_id":"msg-9","timestamp":"1700000000000",
		"data":{"type":11,"resolved":{"button_id":"btn-1","button_data":"{\"action\":\"ok\"}","user_id":"u-9"}}
	}`)
	iev, scene, ok := convertQQInteraction(interactionRaw, "bot", "app-1", 99)
	if !ok || iev == nil {
		t.Fatal("interaction should convert")
	}
	if iev.Kind != "interaction" || iev.Type != "interaction.button" || scene != "group" || iev.GroupID != "g-1" || iev.UserID != "u-9" {
		t.Fatalf("interaction core fields wrong: %+v scene=%s", iev, scene)
	}
	if iev.Interaction == nil || iev.Interaction.ID != "int-1" || iev.Interaction.ButtonID != "btn-1" || !strings.Contains(iev.Interaction.ButtonData, "ok") {
		t.Fatalf("interaction metadata wrong: %+v", iev.Interaction)
	}
	if iev.EventID != "int-1" || iev.MessageID != "msg-9" || !iev.IsToMe {
		t.Fatalf("interaction identity wrong: %+v", iev)
	}
}

func TestQQProfileCacheAndAttachmentDownloadAPI(t *testing.T) {
	var mu sync.Mutex
	profileCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 7200})
		case "/v2/users/u-1/info":
			mu.Lock()
			profileCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"username": "Alice", "role": "admin", "avatar": "https://a"})
		case "/att":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("ATTACH-OK"))
		case "/big":
			_, _ = w.Write([]byte(strings.Repeat("x", 100)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldToken, oldBase := qqTokenURL, qqAPIBaseURL
	qqTokenURL, qqAPIBaseURL = srv.URL+"/token", srv.URL
	defer func() { qqTokenURL, qqAPIBaseURL = oldToken, oldBase }()

	cfg := InstanceConfig{Name: "main", AppID: "app", AppSecret: "secret", MediaMaxBytes: 50}
	a := newPluginAdapter()
	in := newQQInstance(cfg)
	a.instances = []*qqInstance{in}
	a.started = true

	res, err := a.API([]byte(`{"bot_id":"app","action":"get_user_info","params":{"user_id":"u-1"}}`))
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["nickname"] != "Alice" || m["role"] != "admin" {
		t.Fatalf("profile result=%v", m)
	}
	if _, err := a.API([]byte(`{"bot_id":"app","action":"get_user_info","params":{"user_id":"u-1"}}`)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	calls := profileCalls
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("profile cache not used, calls=%d", calls)
	}

	attRes, err := a.API([]byte(`{"bot_id":"app","action":"download_attachment","params":{"url":"` + srv.URL + `/att"}}`))
	if err != nil {
		t.Fatal(err)
	}
	am := attRes.(map[string]any)
	if am["base64"] != base64.StdEncoding.EncodeToString([]byte("ATTACH-OK")) || am["mime"] != "text/plain" {
		t.Fatalf("attachment download result=%v", am)
	}
	if _, err := a.API([]byte(`{"bot_id":"app","action":"download_attachment","params":{"url":"` + srv.URL + `/big"}}`)); err == nil {
		t.Fatal("oversized attachment download should fail")
	}
}
