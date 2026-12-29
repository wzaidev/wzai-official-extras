package main

import (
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

func TestPassiveReplyXMLTypes(t *testing.T) {
	textXML, err := buildOfficialPassiveReplyXML(PassiveReply{
		ToUser: "u1", FromUser: "gh_1", CreateTime: 1700000000, MsgType: "text", Content: "hi ]]> there",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(textXML), "<Content><![CDATA[hi ]]]]><![CDATA[> there]]></Content>") {
		t.Fatalf("bad text reply xml: %s", textXML)
	}
	imgXML, err := buildOfficialPassiveReplyXML(PassiveReply{
		ToUser: "u1", FromUser: "gh_1", CreateTime: 1700000000, MsgType: "image", MediaID: "mid1",
	})
	if err != nil || !strings.Contains(string(imgXML), "<Image><MediaId><![CDATA[mid1]]></MediaId></Image>") {
		t.Fatalf("bad image reply: %v %s", err, imgXML)
	}
	newsXML, err := buildOfficialPassiveReplyXML(PassiveReply{
		ToUser: "u1", FromUser: "gh_1", CreateTime: 1700000000, MsgType: "news",
		Articles: []NewsArticle{{Title: "T", Description: "D", PicURL: "https://p", URL: "https://u"}},
	})
	if err != nil || !strings.Contains(string(newsXML), "<ArticleCount>1</ArticleCount>") || !strings.Contains(string(newsXML), "<Title><![CDATA[T]]></Title>") {
		t.Fatalf("bad news reply: %v %s", err, newsXML)
	}
	if _, err := buildOfficialPassiveReplyXML(PassiveReply{ToUser: "u", FromUser: "f", MsgType: "voice"}); err == nil {
		t.Fatal("unsupported passive type should fail")
	}
}

func TestCallbackEncryptedPassiveReply(t *testing.T) {
	cfg := validOfficialConfig(t, 18650)
	cfg.PassiveReplyText = "auto reply"
	adapter := newPluginAdapter()
	rt, err := newOfficialRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rt)
	defer srv.Close()

	key, _ := decodeAESKey(cfg.EncodingAESKey.String())
	ts, nonce := "1700000000", "n1"
	inner := `<xml><ToUserName><![CDATA[gh_1]]></ToUserName><FromUserName><![CDATA[o1]]></FromUserName><CreateTime>1700000001</CreateTime><MsgType><![CDATA[text]]></MsgType><Content><![CDATA[hello]]></Content><MsgId>m1</MsgId></xml>`
	enc, sig, err := encryptOfficialEnvelope([]byte(inner), cfg.Token.String(), ts, nonce, cfg.AppID.String(), key)
	if err != nil {
		t.Fatal(err)
	}
	outer := fmt.Sprintf(`<xml><ToUserName><![CDATA[gh_1]]></ToUserName><Encrypt><![CDATA[%s]]></Encrypt></xml>`, enc)
	q := url.Values{"msg_signature": {sig}, "timestamp": {ts}, "nonce": {nonce}}
	resp, err := http.Post(srv.URL+"/?"+q.Encode(), "application/xml", strings.NewReader(outer))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "xml") {
		t.Fatalf("status=%d ct=%s body=%s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	var env officialPassiveEnvelopeXML
	if err := xml.Unmarshal(body, &env); err != nil {
		t.Fatalf("bad envelope xml: %v %s", err, body)
	}
	if env.Encrypt == "" || env.MsgSignature == "" || env.TimeStamp == "" || env.Nonce == "" {
		t.Fatalf("incomplete envelope: %+v", env)
	}
	plainReply, err := decryptOfficialEnvelope(env.Encrypt, cfg.Token.String(), env.TimeStamp, env.Nonce, env.MsgSignature, cfg.AppID.String(), key)
	if err != nil {
		t.Fatalf("decrypt reply: %v", err)
	}
	if !strings.Contains(string(plainReply), "<Content><![CDATA[auto reply]]></Content>") || !strings.Contains(string(plainReply), "<ToUserName><![CDATA[o1]]></ToUserName>") {
		t.Fatalf("bad plaintext reply: %s", plainReply)
	}
}

func TestDownloadMediaAndTemplateMenuAPI(t *testing.T) {
	var templateBody map[string]any
	var menuBody map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/token" && r.URL.Query().Get("access_token") != "ACCESS" {
			t.Errorf("missing token on %s", r.URL.Path)
		}
		switch r.URL.Path {
		case "/cgi-bin/token":
			_, _ = w.Write([]byte(`{"access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/media/get":
			if r.URL.Query().Get("media_id") != "MID" {
				t.Errorf("media_id=%q", r.URL.Query().Get("media_id"))
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGDATA"))
		case "/cgi-bin/message/template/send":
			_ = json.NewDecoder(r.Body).Decode(&templateBody)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok","msgid":"12345"}`))
		case "/cgi-bin/menu/create":
			_ = json.NewDecoder(r.Body).Decode(&menuBody)
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		case "/cgi-bin/menu/get":
			_, _ = w.Write([]byte(`{"menu":{"button":[{"name":"A"}]}}`))
		case "/cgi-bin/menu/delete":
			_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	cfg := validOfficialConfig(t, 18650)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	adapter := newPluginAdapter()
	rt, err := newOfficialRuntime(cfg, adapter)
	if err != nil {
		t.Fatal(err)
	}
	res, mime, err := rt.downloadMedia("MID")
	if err != nil || string(res) != "PNGDATA" || mime != "image/png" {
		t.Fatalf("downloadMedia: %v %q %q", err, res, mime)
	}
	apiRes, err := adapter.API([]byte(`{"bot_id":"wxoa-main","action":"download_media","params":{"media_id":"MID"}}`))
	if err == nil {
		t.Fatalf("adapter not started should error, got %v", apiRes)
	}
	// Place runtime in adapter directly for API actions.
	adapter.instances = []*officialRuntime{rt}
	apiRes, err = adapter.API([]byte(`{"bot_id":"wxoa-main","action":"download_media","params":{"media_id":"MID"}}`))
	if err != nil {
		t.Fatal(err)
	}
	m := apiRes.(map[string]any)
	if m["size"] != 7 || m["mime"] != "image/png" || m["data_base64"] != base64.StdEncoding.EncodeToString([]byte("PNGDATA")) {
		t.Fatalf("bad download result: %+v", m)
	}
	tplRes, err := adapter.API([]byte(`{"bot_id":"wxoa-main","action":"send_template","params":{"touser":"o1","template_id":"T1","url":"https://x","data":{"first":{"value":"hi"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if tplRes.(map[string]any)["ok"] != true {
		t.Fatalf("bad template result: %+v", tplRes)
	}
	if templateBody["touser"] != "o1" || templateBody["template_id"] != "T1" || templateBody["data"] == nil {
		t.Fatalf("bad template body: %+v", templateBody)
	}
	menuRes, err := adapter.API([]byte(`{"bot_id":"wxoa-main","action":"menu_create","params":{"button":[{"name":"A"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if menuBody["button"] == nil || menuRes == nil {
		t.Fatalf("bad menu body/result: %+v %+v", menuBody, menuRes)
	}
	if _, err := adapter.API([]byte(`{"bot_id":"wxoa-main","action":"menu_get"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.API([]byte(`{"bot_id":"wxoa-main","action":"menu_delete"}`)); err != nil {
		t.Fatal(err)
	}
}

func TestOutboundVoiceFileSegment(t *testing.T) {
	var types []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/token":
			_, _ = w.Write([]byte(`{"access_token":"ACCESS","expires_in":7200}`))
		case "/cgi-bin/media/upload":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("multipart: %v", err)
			}
			if r.URL.Query().Get("type") == "voice" {
				_, _ = w.Write([]byte(`{"errcode":0,"type":"voice","media_id":"VM1"}`))
			} else {
				_, _ = w.Write([]byte(`{"errcode":0,"type":"file","media_id":"FM1"}`))
			}
		case "/cgi-bin/message/custom/send":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			types = append(types, fmt.Sprint(body["msgtype"]))
			_, _ = w.Write([]byte(`{"errcode":0,"msgid":"ok"}`))
		}
	}))
	defer api.Close()
	cfg := validOfficialConfig(t, 18650)
	cfg.APIBaseURL = Str(api.URL + "/cgi-bin/")
	rt, err := newOfficialRuntime(cfg, newPluginAdapter())
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.online = true
	rt.mu.Unlock()
	msg := &Message{Segments: []Segment{
		{Type: "voice", Attach: &Attachment{Data: []byte("amr"), Name: "a.amr"}},
		{Type: "file", Attach: &Attachment{Data: []byte("doc"), Name: "a.txt"}},
	}}
	if _, err := rt.send(MessageTarget{Type: "private", UserID: "o1"}, msg); err != nil {
		t.Fatal(err)
	}
	if len(types) != 2 || types[0] != "voice" || types[1] != "file" {
		t.Fatalf("sent types = %v", types)
	}
	_ = time.Now()
}
