package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestWecomTemplateCardEventAndPassiveReply(t *testing.T) {
	cfg := validConfig(t, 18648)
	cfg.PassiveReplyText = "auto"
	adapter := newPluginAdapter()
	rt, err := newWecomRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	ev := convertWecomMessage(cfg, wecomMessageXML{
		FromUserName: "zhangsan", MsgType: "event", Event: "template_card_event",
		EventKey: "approve", ButtonKey: "btn_ok", CardType: "button_interaction",
		TaskID: "task1", CreateTime: "1700000000",
	}, time.Unix(1700000000, 0))
	if ev == nil || ev.Kind != "notice" || ev.Type != "notice.template_card_event" || ev.SubType != "template_card_event" {
		t.Fatalf("bad template card event: %+v", ev)
	}
	if ev.Message == nil || ev.Message.Segments[0].Data["event_key"] != "approve" || ev.Message.Segments[0].Data["button_key"] != "btn_ok" {
		t.Fatalf("bad template event data: %+v", ev.Message)
	}

	srv := httptest.NewServer(rt)
	defer srv.Close()
	key, _ := decodeAESKey(cfg.EncodingAESKey.String())
	ts, nonce := "1700000000", "n1"
	inner := `<xml><ToUserName><![CDATA[ww1234567890abcdef]]></ToUserName><FromUserName><![CDATA[zhangsan]]></FromUserName><CreateTime>1700000001</CreateTime><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[hi]]></Content><MsgId>777</MsgId><AgentID>1000002</AgentID></xml>`
	enc, sig, err := encryptWecomEnvelope([]byte(inner), cfg.Token.String(), ts, nonce, cfg.CorpID.String(), key)
	if err != nil {
		t.Fatal(err)
	}
	outer := fmt.Sprintf(`<xml><ToUserName><![CDATA[ww1234567890abcdef]]></ToUserName><Encrypt><![CDATA[%s]]></Encrypt></xml>`, enc)
	q := url.Values{"msg_signature": {sig}, "timestamp": {ts}, "nonce": {nonce}}
	resp, err := http.Post(srv.URL+"/?"+q.Encode(), "application/xml", strings.NewReader(outer))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var env wecomPassiveEnvelopeXML
	if err := xml.Unmarshal(body, &env); err != nil {
		t.Fatalf("bad passive envelope: %v %s", err, body)
	}
	plainReply, err := decryptWecomEnvelope(env.Encrypt, cfg.Token.String(), env.TimeStamp, env.Nonce, env.MsgSignature, cfg.CorpID.String(), key)
	if err != nil {
		t.Fatalf("decrypt passive reply: %v", err)
	}
	if !strings.Contains(string(plainReply), "<Content><![CDATA[auto]]></Content>") || !strings.Contains(string(plainReply), "<ToUserName><![CDATA[zhangsan]]></ToUserName>") {
		t.Fatalf("bad passive reply: %s", plainReply)
	}
}

func TestWecomKFModeSyncSendAndMedia(t *testing.T) {
	var syncBody map[string]any
	var kfSend map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			_, _ = w.Write([]byte(`{"errcode":0,"access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/kf/sync_msg":
			_ = json.NewDecoder(r.Body).Decode(&syncBody)
			_, _ = w.Write([]byte(`{"errcode":0,"next_cursor":"cur2","has_more":0,"msg_list":[{"msgid":"kf-m1","open_kfid":"kf1","external_userid":"ext1","send_time":"1700000000","msgtype":"text","text":{"content":"kf hello"}},{"msgid":"kf-m2","open_kfid":"kf1","external_userid":"ext1","send_time":"1700000001","msgtype":"image","image":{"media_id":"IMG1"}}]}`))
		case "/cgi-bin/media/get":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("IMAGEBYTES"))
		case "/cgi-bin/kf/send_msg":
			_ = json.NewDecoder(r.Body).Decode(&kfSend)
			_, _ = w.Write([]byte(`{"errcode":0,"msgid":"kf-sent"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	cfg := validConfig(t, 18648)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	cfg.KFName = "kf1"
	adapter := newPluginAdapter()
	rt, err := newWecomRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	rt.handleKFSync(context.Background(), wecomMessageXML{MsgType: "event", Event: "kf_msg_or_event", OpenKfID: "kf1", EventToken: "evt-token"})
	calls := adapter.Poll()
	if len(calls) != 2 {
		t.Fatalf("want 2 kf events, got %d", len(calls))
	}
	var first struct {
		Action string       `json:"action"`
		Event  EventPayload `json:"event"`
	}
	_ = json.Unmarshal(calls[0].Payload, &first)
	if first.Event.UserID != "ext1" || first.Event.Text != "kf hello" || first.Event.MessageType != "private" {
		t.Fatalf("bad kf event: %+v", first.Event)
	}
	if syncBody["cursor"] != "" || syncBody["token"] != "evt-token" || syncBody["open_kfid"] != "kf1" {
		t.Fatalf("bad sync body: %+v", syncBody)
	}
	if rt.kfCursor("kf1") != "cur2" {
		t.Fatalf("cursor not saved: %q", rt.kfCursor("kf1"))
	}
	// duplicate sync should not emit again
	rt.handleKFSync(context.Background(), wecomMessageXML{MsgType: "event", Event: "kf_msg_or_event", OpenKfID: "kf1", EventToken: "evt-token"})
	if calls := adapter.Poll(); len(calls) != 0 {
		t.Fatalf("duplicate kf messages emitted: %d", len(calls))
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	sent, err := rt.send(MessageTarget{Type: "private", UserID: "ext1"}, &Message{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "reply"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "kf-sent" || kfSend["open_kfid"] != "kf1" || kfSend["touser"] != "ext1" || kfSend["msgtype"] != "text" {
		t.Fatalf("bad kf send: %+v sent=%+v", kfSend, sent)
	}
	data, mime, err := rt.downloadMedia("IMG1")
	if err != nil || string(data) != "IMAGEBYTES" || mime != "image/png" {
		t.Fatalf("download media: %v %q %q", err, data, mime)
	}
}

func TestWecomVoiceVideoFileAndGroupSend(t *testing.T) {
	var uploadTypes []string
	var sends []map[string]any
	var appchat []map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			_, _ = w.Write([]byte(`{"errcode":0,"access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/media/upload":
			uploadTypes = append(uploadTypes, r.URL.Query().Get("type"))
			_, _ = w.Write([]byte(fmt.Sprintf(`{"errcode":0,"type":%q,"media_id":"M-%s"}`, r.URL.Query().Get("type"), r.URL.Query().Get("type"))))
		case "/cgi-bin/message/send":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			sends = append(sends, body)
			_, _ = w.Write([]byte(`{"errcode":0,"msgid":"mid"}`))
		case "/cgi-bin/appchat/send":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			appchat = append(appchat, body)
			_, _ = w.Write([]byte(`{"errcode":0,"msgid":"chat-mid"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	cfg := validConfig(t, 18648)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	adapter := newPluginAdapter()
	rt, err := newWecomRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	msg := &Message{Segments: []Segment{
		{Type: "voice", Attach: &Attachment{Data: []byte("amr"), Name: "v.amr"}},
		{Type: "video", Attach: &Attachment{Data: []byte("mp4"), Name: "v.mp4"}, Data: map[string]string{"title": "clip"}},
		{Type: "file", Attach: &Attachment{Data: []byte("pdf"), Name: "a.pdf"}},
	}}
	if _, err := rt.send(MessageTarget{Type: "private", UserID: "u1"}, msg); err != nil {
		t.Fatal(err)
	}
	if strings.Join(uploadTypes, ",") != "voice,video,file" {
		t.Fatalf("upload types = %v", uploadTypes)
	}
	if len(sends) != 3 || sends[0]["msgtype"] != "voice" || sends[1]["msgtype"] != "video" || sends[2]["msgtype"] != "file" {
		t.Fatalf("sends = %+v", sends)
	}
	if sends[1]["video"].(map[string]any)["media_id"] != "M-video" || sends[1]["video"].(map[string]any)["title"] != "clip" {
		t.Fatalf("bad video body: %+v", sends[1])
	}
	// group target uses appchat/send
	sent, err := rt.send(MessageTarget{Type: "group", GroupID: "chat1"}, &Message{Segments: []Segment{{Type: "text", Data: map[string]string{"text": "group hi"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if sent.MessageID != "chat-mid" || len(appchat) != 1 || appchat[0]["chatid"] != "chat1" || appchat[0]["msgtype"] != "text" {
		t.Fatalf("bad appchat send: %+v sent=%+v", appchat, sent)
	}
	_ = base64.StdEncoding
}
