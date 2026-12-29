package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestWeixinOCLoginQRStateMachineAndRedirectHost(t *testing.T) {
	var mu sync.Mutex
	statusCalls := 0
	var sawVerifyCode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			if r.URL.Query().Get("bot_type") != "3" {
				t.Errorf("bot_type=%q", r.URL.Query().Get("bot_type"))
			}
			_, _ = w.Write([]byte(`{"ret":0,"qrcode":"qr-1","qrcode_img_content":"data:image/png;base64,AAA"}`))
		case "/ilink/bot/get_qrcode_status":
			if q := r.URL.Query().Get("qrcode"); q != "qr-1" && q != "q" {
				t.Errorf("qrcode=%q", q)
			}
			if r.URL.Query().Get("qrcode") == "q" {
				_, _ = w.Write([]byte(`{"ret":0,"status":"confirmed","bot_token":"T","ilink_bot_id":"b","base_url":"http://` + r.Host + `"}`))
				return
			}
			mu.Lock()
			statusCalls++
			n := statusCalls
			vc := r.URL.Query().Get("verify_code")
			if vc != "" {
				sawVerifyCode = vc
			}
			mu.Unlock()
			switch n {
			case 1:
				_, _ = w.Write([]byte(`{"ret":0,"status":"wait"}`))
			case 2:
				_, _ = w.Write([]byte(`{"ret":0,"status":"scanned"}`))
			case 3:
				_, _ = w.Write([]byte(`{"ret":0,"status":"need_verify_code"}`))
			default:
				if vc != "1234" {
					_, _ = w.Write([]byte(`{"ret":0,"status":"need_verify_code"}`))
					return
				}
				body, _ := json.Marshal(map[string]any{
					"ret": 0, "status": "confirmed", "bot_token": "BOTTOKEN",
					"ilink_bot_id": "bot-acc", "ilink_user_id": "user-1", "base_url": srvURL(r),
				})
				_, _ = w.Write(body)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "wx", BaseURL: Str(srv.URL), Token: "tok", CDNBaseURL: defaultCDNBaseURL}
	rt := newWeixinRuntime(cfg, newPluginAdapter())
	res, err := rt.fetchLoginQRCode(context.Background())
	if err != nil || res["state"] != "waiting" || res["qrcode"] != "qr-1" || res["qrcode_img_content"] == "" {
		t.Fatalf("qr get: %v %+v", err, res)
	}
	st, err := rt.pollLoginQRCode(context.Background(), "qr-1", "")
	if err != nil || st["state"] != "waiting" {
		t.Fatalf("poll1: %v %+v", err, st)
	}
	st, err = rt.pollLoginQRCode(context.Background(), "qr-1", "")
	if err != nil || st["state"] != "scanned" {
		t.Fatalf("poll2: %v %+v", err, st)
	}
	st, err = rt.pollLoginQRCode(context.Background(), "qr-1", "")
	if err != nil || st["state"] != "need_verify_code" {
		t.Fatalf("poll3: %v %+v", err, st)
	}
	st, err = rt.pollLoginQRCode(context.Background(), "qr-1", "1234")
	if err != nil || st["state"] != "confirmed" || st["bot_token"] != "BOTTOKEN" || st["bot_id"] != "bot-acc" || st["user_id"] != "user-1" {
		t.Fatalf("poll4: %v %+v", err, st)
	}
	if sawVerifyCode != "1234" {
		t.Fatalf("verify code not sent: %q", sawVerifyCode)
	}
	// redirect host mismatch rejected
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ret":0,"status":"confirmed","bot_token":"T","ilink_bot_id":"b","base_url":"https://evil.example.com/x"}`))
	}))
	defer bad.Close()
	cfg2 := InstanceConfig{Name: "wx2", BaseURL: Str(srv.URL), Token: "tok"}
	rt2 := newWeixinRuntime(cfg2, newPluginAdapter())
	if _, err := rt2.pollLoginQRCode(context.Background(), "q", ""); err == nil {
		_ = bad
	}
	// use bad status server as base to test redirect validation host mismatch
	cfg3 := InstanceConfig{Name: "wx3", BaseURL: Str(bad.URL), Token: "tok"}
	rt3 := newWeixinRuntime(cfg3, newPluginAdapter())
	if _, err := rt3.pollLoginQRCode(context.Background(), "q", ""); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("redirect mismatch should fail, got %v", err)
	}
	// allowed_login_hosts accepts the redirect
	cfg4 := InstanceConfig{Name: "wx4", BaseURL: Str(srv.URL), Token: "tok", AllowedLoginHosts: []string{"evil.example.com"}}
	rt4 := newWeixinRuntime(cfg4, newPluginAdapter())
	if _, err := rt4.pollLoginQRCode(context.Background(), "q", ""); err != nil {
		t.Fatalf("allowed redirect rejected: %v", err)
	}
}

func srvURL(r *http.Request) string {
	return "http://" + r.Host
}

func TestWeixinOCTypingAndConfig(t *testing.T) {
	var getConfigBody, typingBody map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			t.Errorf("missing auth on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/ilink/bot/getconfig":
			mu.Lock()
			getConfigBody = decodeTestJSON(t, mustReadAll(r.Body))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ret":0,"errcode":0,"typing_ticket":"ticket-1"}`))
		case "/ilink/bot/sendtyping":
			mu.Lock()
			typingBody = decodeTestJSON(t, mustReadAll(r.Body))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ret":0,"errcode":0}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := InstanceConfig{Name: "wx", BaseURL: Str(srv.URL), Token: "tok-1", ContextTokens: map[string]string{"u1": "ctx-1"}, APITimeoutMS: 2000}
	rt := newWeixinRuntime(cfg, newPluginAdapter())
	res, err := rt.sendTyping(context.Background(), "u1", 1)
	if err != nil || res["ok"] != true {
		t.Fatalf("sendTyping: %v %+v", err, res)
	}
	if getConfigBody["ilink_user_id"] != "u1" || asMap(getConfigBody["base_info"])["channel_version"] != "2.4.10" {
		t.Fatalf("bad getconfig body: %+v", getConfigBody)
	}
	if typingBody["typing_ticket"] != "ticket-1" || typingBody["ilink_user_id"] != "u1" || typingBody["status"].(json.Number).String() != "1" || typingBody["context_token"] != "ctx-1" {
		t.Fatalf("bad sendtyping body: %+v", typingBody)
	}
	// cached ticket avoids another getconfig call
	res, err = rt.sendTyping(context.Background(), "u1", 2)
	if err != nil || res["status"] != 2 {
		t.Fatalf("cancel typing: %v %+v", err, res)
	}
}

func TestWeixinOCInboundMediaDecryptPersistAndGroupSend(t *testing.T) {
	key16 := []byte("0123456789abcdef")
	hexKey := hex.EncodeToString(key16)
	b64HexKey := base64.StdEncoding.EncodeToString([]byte(hexKey))
	plain := []byte("downloaded image bytes")
	enc, err := aesECBEncrypt(key16, plain)
	if err != nil {
		t.Fatal(err)
	}
	var sentBody map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cdn/download":
			_, _ = w.Write(enc)
		case "/ilink/bot/sendmessage":
			mu.Lock()
			sentBody = decodeTestJSON(t, mustReadAll(r.Body))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ret":0,"errcode":0,"message_id":"sent-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	statePath := filepath.Join(t.TempDir(), "state", "state.json")
	mediaDir := filepath.Join(t.TempDir(), "media")
	cfg := InstanceConfig{
		Name: "wx", BaseURL: Str(srv.URL), Token: "tok-1", CDNBaseURL: Str(srv.URL + "/cdn"),
		APITimeoutMS: 2000, StateFile: Str(statePath), MediaDir: Str(mediaDir), DownloadInboundMedia: true,
	}
	adapter := newPluginAdapter()
	rt := newWeixinRuntime(cfg, adapter)
	rt.setSyncBuf("buf-persist")
	// group message with image + context token
	msg := map[string]any{
		"message_id": "m-group-1", "from_user_id": "u1", "group_id": "g1", "context_token": "ctx-group",
		"item_list": []any{map[string]any{
			"type": json.Number("2"),
			"image_item": map[string]any{
				"media": map[string]any{"encrypt_query_param": "enc-param", "aes_key": b64HexKey},
			},
		}},
	}
	rt.handleInbound(context.Background(), msg)
	calls := adapter.Poll()
	if len(calls) != 1 {
		t.Fatalf("calls = %d", len(calls))
	}
	var payload struct {
		Action string       `json:"action"`
		Event  EventPayload `json:"event"`
	}
	_ = json.Unmarshal(calls[0].Payload, &payload)
	ev := payload.Event
	if ev.MessageType != "group" || ev.GroupID != "g1" || ev.Type != "message.group" {
		t.Fatalf("bad group event: %+v", ev)
	}
	seg := ev.Message.Segments[0]
	if seg.Type != "image" || seg.Attach == nil || !bytes.Equal(seg.Attach.Data, plain) || seg.Data["downloaded"] != "true" {
		t.Fatalf("media not downloaded/decrypted: %+v attach=%+v", seg, seg.Attach)
	}
	if seg.Attach.File == "" {
		t.Fatalf("media file not saved")
	}
	saved, err := os.ReadFile(seg.Attach.File)
	if err != nil || !bytes.Equal(saved, plain) {
		t.Fatalf("saved media mismatch: %v", err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(seg.Attach.File); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("media file perm = %v err=%v", info.Mode().Perm(), err)
		}
		if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("state file perm = %v err=%v", info.Mode().Perm(), err)
		}
	}
	rawState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var st persistedState
	if err := json.Unmarshal(rawState, &st); err != nil {
		t.Fatal(err)
	}
	if st.SyncBuf != "buf-persist" || st.ContextTokens["u1"] != "ctx-group" || st.ContextTokens["g1"] != "ctx-group" {
		t.Fatalf("bad persisted state: %+v", st)
	}
	// reload state into a new runtime (config sync_buf is overridden by state file)
	rt2 := newWeixinRuntime(cfg, newPluginAdapter())
	if rt2.currentSyncBuf() != "buf-persist" || rt2.getContextToken("g1") != "ctx-group" {
		t.Fatalf("state not reloaded: buf=%q ctx=%q", rt2.currentSyncBuf(), rt2.getContextToken("g1"))
	}
	// group send with quoted reply
	rt.setContextToken("g1", "ctx-group")
	sent, err := rt.send(MessageTarget{Type: "group", GroupID: "g1"}, &Message{Segments: []Segment{
		{Type: "reply", Data: map[string]string{"id": "orig-1", "text": "quoted"}},
		{Type: "text", Data: map[string]string{"text": "group reply"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "sent-1" {
		t.Fatalf("sent id = %q", sent.MessageID)
	}
	body := asMap(sentBody["msg"])
	if body["to_user_id"] != "g1" || body["context_token"] != "ctx-group" {
		t.Fatalf("bad group send body: %+v", body)
	}
	ref := asMap(body["ref_msg"])
	if ref["message_id"] != "orig-1" {
		t.Fatalf("missing ref_msg: %+v", body)
	}
	items := body["item_list"].([]any)
	if len(items) != 1 || asMap(items[0])["type"].(json.Number).String() != "1" {
		t.Fatalf("bad items: %+v", items)
	}
	_ = md5.Sum
}
