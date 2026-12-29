package main

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWebhookPassiveEncryptedStream(t *testing.T) {
	cfg := webhookConfig(t)
	cfg.PassiveReplyText = "stream hello"
	adapter := newPluginAdapter()
	rt, err := newAIRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rt)
	defer srv.Close()
	key, _ := decodeAESKey(cfg.EncodingAESKey.String())
	ts, nonce := "1700000000", "n1"
	payload := `{"msgid":"m1","msgtype":"text","text":{"content":"hi"},"from":{"userid":"u1"},"chattype":"single"}`
	enc, sig, err := encryptAIEnvelope([]byte(payload), cfg.Token.String(), ts, nonce, key)
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"msg_signature": {sig}, "timestamp": {ts}, "nonce": {nonce}}
	resp, err := http.Post(srv.URL+"/?"+q.Encode(), "application/json", strings.NewReader(fmt.Sprintf(`{"encrypt":%q}`, enc)))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "json") {
		t.Fatalf("bad response: %d %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	var env map[string]any
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatal(err)
	}
	encResp, _ := env["encrypt"].(string)
	sigResp, _ := env["msgsignature"].(string)
	tsResp, _ := env["timestamp"].(string)
	nonceResp, _ := env["nonce"].(string)
	if encResp == "" || sigResp == "" || tsResp == "" || nonceResp == "" {
		t.Fatalf("incomplete emergency response: %s", body)
	}
	plain, err := decryptAIEnvelope(encResp, cfg.Token.String(), tsResp, nonceResp, sigResp, key)
	if err != nil {
		t.Fatalf("decrypt response: %v", err)
	}
	var stream struct {
		MsgType string `json:"msgtype"`
		Stream  struct {
			ID      string `json:"id"`
			Finish  bool   `json:"finish"`
			Content string `json:"content"`
		} `json:"stream"`
	}
	if err := json.Unmarshal(plain, &stream); err != nil {
		t.Fatal(err)
	}
	if stream.MsgType != "stream" || stream.Stream.ID != "m1" || !stream.Stream.Finish || stream.Stream.Content != "stream hello" {
		t.Fatalf("bad stream: %+v", stream)
	}
}

func TestAIBotEventCardButtonWelcomeDecode(t *testing.T) {
	now := time.Unix(1700000000, 0)
	encoded := base64.StdEncoding.EncodeToString([]byte(`{"key":"approve","value":"yes"}`))
	cb, ok := decodeButtonCallback("button:" + encoded)
	if !ok || cb.Key != "approve" || cb.Value != "yes" {
		t.Fatalf("decode button failed: %+v ok=%v", cb, ok)
	}
	ev := convertAIEvent(map[string]any{
		"msgid": "m1", "msgtype": "event",
		"event": map[string]any{
			"eventtype": "template_card_event",
			"template_card_event": map[string]any{
				"event_key": "button:" + encoded, "task_id": "task1", "card_type": "button_interaction", "button_key": "yes",
			},
		},
		"from": map[string]any{"userid": "u1"}, "chattype": "single",
	}, "ai-main", "", now)
	if ev == nil || ev.SubType != "template_card_event" || ev.Text != "yes" {
		t.Fatalf("bad template card event: %+v", ev)
	}
	seg := ev.Message.Segments[0]
	if seg.Data["task_id"] != "task1" || seg.Data["callback_key"] != "approve" || seg.Data["callback_value"] != "yes" {
		t.Fatalf("bad template card segments: %+v", seg)
	}
	welcome := convertAIEvent(map[string]any{
		"msgid": "m2", "msgtype": "event",
		"event": map[string]any{"eventtype": "welcome_msg", "welcome_msg": map[string]any{"text": map[string]any{"content": "welcome!"}}},
		"from":  map[string]any{"userid": "u1"}, "chattype": "single",
	}, "ai-main", "", now)
	if welcome == nil || welcome.Text != "welcome!" {
		t.Fatalf("bad welcome event: %+v", welcome)
	}
	btn := convertAIEvent(map[string]any{
		"msgid": "m3", "msgtype": "event",
		"event": map[string]any{"eventtype": "button_event", "button_key": "button_" + base64.RawURLEncoding.EncodeToString([]byte("action|run"))},
		"from":  map[string]any{"userid": "u1"}, "chattype": "single",
	}, "ai-main", "", now)
	if btn == nil || btn.Text != "run" || btn.Message.Segments[0].Data["callback_key"] != "action" {
		t.Fatalf("bad button event: %+v", btn)
	}
}

func TestAIBotInboundMediaDownloadDecrypt(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	plain := []byte("secret image bytes")
	blk, _ := aes.NewCipher(key)
	padded := pkcs7Pad(plain, 32)
	enc := make([]byte, len(padded))
	cipher.NewCBCEncrypter(blk, key[:16]).CryptBlocks(enc, padded)
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bad" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(enc)
	}))
	defer media.Close()
	cfg := InstanceConfig{Name: "ai-main"}
	rt, err := newAIRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	ev := convertAIEvent(map[string]any{
		"msgid": "m1", "msgtype": "image",
		"image": map[string]any{"url": media.URL + "/img.png", "aeskey": hex.EncodeToString(key)},
		"from":  map[string]any{"userid": "u1"}, "chattype": "single",
	}, "ai-main", "", time.Unix(1700000000, 0))
	rt.attachInboundMedia(ev)
	att := ev.Message.Segments[0].Attach
	if att == nil || string(att.Data) != string(plain) || att.Name != "img.png" || att.Mime != "image/png" {
		t.Fatalf("bad media attachment: %+v", att)
	}
	// encrypted with base64 raw key also works
	if _, err := decryptAIMediaPayload(enc, base64.StdEncoding.EncodeToString(key)); err != nil {
		t.Fatalf("base64 key decrypt failed: %v", err)
	}
	// bad status should not attach data
	bad := convertAIEvent(map[string]any{
		"msgid": "m2", "msgtype": "image",
		"image": map[string]any{"url": media.URL + "/bad"},
		"from":  map[string]any{"userid": "u1"}, "chattype": "single",
	}, "ai-main", "", time.Unix(1700000000, 0))
	rt.attachInboundMedia(bad)
	if bad.Message.Segments[0].Attach != nil && len(bad.Message.Segments[0].Attach.Data) > 0 {
		t.Fatalf("bad media should not attach data")
	}
}

func TestAIWebhookMediaSegmentSend(t *testing.T) {
	var mu sync.Mutex
	var msgTypes []string
	var uploadCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/webhook/upload_media":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
			}
			mu.Lock()
			uploadCount++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"errcode":0,"media_id":"MEDIA1"}`))
		case "/cgi-bin/webhook/send":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			msgTypes = append(msgTypes, fmt.Sprint(body["msgtype"]))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"errcode":0}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "ai-main", MsgPushWebhookURL: Str(srv.URL + "/cgi-bin/webhook/send?key=k")}
	rt, err := newAIRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	msg := &Message{Segments: []Segment{
		{Type: "voice", Attach: &Attachment{Data: []byte("amr"), Name: "a.amr"}},
		{Type: "file", Attach: &Attachment{Data: []byte("pdf"), Name: "a.pdf"}},
		{Type: "video", Attach: &Attachment{Data: []byte("mp4"), Name: "a.mp4"}},
	}}
	if _, err := rt.send(MessageTarget{Type: "private", UserID: "u1"}, msg); err != nil {
		t.Fatal(err)
	}
	if strings.Join(msgTypes, ",") != "voice,file,video" || uploadCount != 2 {
		t.Fatalf("msgTypes=%v uploadCount=%d", msgTypes, uploadCount)
	}
}

func TestWSSendRetriesErrcode6000(t *testing.T) {
	upgrader := websocket.Upgrader{}
	var count int
	var mu sync.Mutex
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var frame map[string]any
			if err := conn.ReadJSON(&frame); err != nil {
				return
			}
			headers, _ := frame["headers"].(map[string]any)
			reqID, _ := headers["req_id"].(string)
			mu.Lock()
			count++
			n := count
			mu.Unlock()
			resp := map[string]any{"headers": map[string]any{"req_id": reqID}, "errcode": 0}
			if n == 1 {
				resp["errcode"] = 6000
				resp["errmsg"] = "busy"
			} else {
				close(done)
			}
			_ = conn.WriteJSON(resp)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "ai-ws", ConnectionMode: "long_connection"}
	rt, err := newAIRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	oldWait := busyRetryWait
	busyRetryWait = 5 * time.Millisecond
	defer func() { busyRetryWait = oldWait }()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			frame, err := decodeFrame(data)
			if err == nil {
				rt.handleWSFrame(frame)
			}
		}
	}()
	resp, err := rt.sendCommandWithID(conn, "req1", "aibot_respond_msg", map[string]any{"x": 1}, 2*time.Second)
	if err != nil {
		t.Fatalf("sendCommandWithID: %v", err)
	}
	if getInt64(resp, "errcode") != 0 {
		t.Fatalf("bad final resp: %+v", resp)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("server did not receive retry")
	}
	mu.Lock()
	defer mu.Unlock()
	if count != 2 {
		t.Fatalf("expected 2 attempts, got %d", count)
	}
}
