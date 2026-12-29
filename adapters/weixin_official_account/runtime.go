package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxWebhookBody  = 1 << 20
	maxAPIResponse  = 1 << 20
	maxMediaBytes   = 10 << 20
	textChunkBytes  = 2000
	officialTimeout = 20 * time.Second
	dedupTTL        = 2 * time.Minute
	defaultTokenTTL = 7200
)

type sendRequest struct {
	BotID   string          `json:"bot_id"`
	Target  MessageTarget   `json:"target"`
	Message json.RawMessage `json:"message"`
}

type apiRequest struct {
	BotID  string          `json:"bot_id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

type officialRuntime struct {
	cfg     InstanceConfig
	adapter *pluginAdapter
	key     []byte

	mu       sync.Mutex
	online   bool
	started  bool
	server   *http.Server
	listener net.Listener

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time

	dedupMu sync.Mutex
	seen    map[string]time.Time
}

func newOfficialRuntime(cfg InstanceConfig, adapter *pluginAdapter) (*officialRuntime, error) {
	key, err := decodeAESKey(cfg.EncodingAESKey.String())
	if err != nil {
		return nil, fmt.Errorf("weixin_official_account: %s: encoding_aes_key: %w", cfg.Name, err)
	}
	return &officialRuntime{
		cfg:     cfg,
		adapter: adapter,
		key:     key,
		seen:    map[string]time.Time{},
	}, nil
}

func (r *officialRuntime) httpClient() *http.Client {
	return &http.Client{Timeout: officialTimeout}
}

func (r *officialRuntime) apiBase() string {
	return normalizeAPIBase(r.cfg.APIBaseURL.String())
}

func (r *officialRuntime) logf(level, format string, args ...any) {
	msg := fmt.Sprintf("weixin_official_account [%s]", r.cfg.Name)
	if level != "" {
		msg += " " + level
	}
	msg += ": " + fmt.Sprintf(format, args...)
	r.adapter.emitLog(msg)
}

func (r *officialRuntime) isOnline() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.online
}

func (r *officialRuntime) start() error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return fmt.Errorf("weixin_official_account: instance %s already started", r.cfg.Name)
	}
	addr := net.JoinHostPort(r.cfg.callbackHost(), strconv.Itoa(r.cfg.port()))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		r.mu.Unlock()
		return fmt.Errorf("weixin_official_account: listen %s: %w", addr, err)
	}
	mux := http.NewServeMux()
	mux.Handle(r.cfg.webhookPath(), r)
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	r.listener = ln
	r.server = srv
	r.started = true
	r.online = true
	r.mu.Unlock()

	r.adapter.emitBotConnected(r.cfg.Name.String(), r.cfg.Name.String())
	r.logf("info", "webhook listening on %s%s", addr, r.cfg.webhookPath())
	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.logf("error", "webhook server stopped: %v", err)
		}
		r.mu.Lock()
		wasOnline := r.online
		r.online = false
		r.mu.Unlock()
		if wasOnline {
			r.adapter.emitBotDisconnected(r.cfg.Name.String(), "webhook server stopped")
		}
	}()
	return nil
}

func (r *officialRuntime) stop(reason string) {
	r.mu.Lock()
	wasOnline := r.online
	r.online = false
	r.started = false
	srv := r.server
	r.server = nil
	r.mu.Unlock()

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		_ = srv.Close()
	}
	if wasOnline {
		r.adapter.emitBotDisconnected(r.cfg.Name.String(), reason)
	}
}

// ServeHTTP handles WeChat official account callback verification and events.
func (r *officialRuntime) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch req.Method {
	case http.MethodGet:
		r.handleVerify(w, req)
	case http.MethodPost:
		r.handleCallback(w, req)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (r *officialRuntime) handleVerify(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	sig := strings.TrimSpace(q.Get("signature"))
	ts := strings.TrimSpace(q.Get("timestamp"))
	nonce := strings.TrimSpace(q.Get("nonce"))
	echo := q.Get("echostr")
	if sig == "" || ts == "" || nonce == "" {
		http.Error(w, "missing parameters", http.StatusBadRequest)
		return
	}
	if !verifyOfficialSignature(r.cfg.Token.String(), ts, nonce, sig) {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, echo)
}

func (r *officialRuntime) handleCallback(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	sig := strings.TrimSpace(q.Get("msg_signature"))
	ts := strings.TrimSpace(q.Get("timestamp"))
	nonce := strings.TrimSpace(q.Get("nonce"))
	if sig == "" || ts == "" || nonce == "" {
		http.Error(w, "missing parameters", http.StatusBadRequest)
		return
	}
	body, err := readLimit(req.Body, maxWebhookBody)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var env officialEnvelopeXML
	if err := xml.Unmarshal(body, &env); err != nil || strings.TrimSpace(env.Encrypt) == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	plain, err := decryptOfficialEnvelope(env.Encrypt, r.cfg.Token.String(), ts, nonce, sig, r.cfg.AppID.String(), r.key)
	if err != nil {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	var msg officialMessageXML
	if err := xml.Unmarshal(plain, &msg); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !r.isDuplicate(msg) {
		if ev := convertOfficialMessage(r.cfg, msg, time.Now()); ev != nil {
			r.adapter.emitEvent(*ev)
		}
	}
	replyType := r.cfg.PassiveReplyType.String()
	if replyType == "" && strings.TrimSpace(r.cfg.PassiveReplyText.String()) != "" {
		replyType = "text"
	}
	if replyType != "" && msg.FromUserName != "" {
		now := time.Now().Unix()
		reply := PassiveReply{
			ToUser:     msg.FromUserName,
			FromUser:   msg.ToUserName,
			CreateTime: now,
			MsgType:    replyType,
		}
		switch replyType {
		case "text":
			reply.Content = r.cfg.PassiveReplyText.String()
		case "image":
			reply.MediaID = r.cfg.PassiveReplyMediaID.String()
		case "news":
			reply.Articles = []NewsArticle{{
				Title:       r.cfg.PassiveReplyTitle.String(),
				Description: r.cfg.PassiveReplyDesc.String(),
				PicURL:      r.cfg.PassiveReplyPicURL.String(),
				URL:         r.cfg.PassiveReplyURL.String(),
			}}
		}
		if reply.FromUser == "" {
			reply.FromUser = r.cfg.AppID.String()
		}
		plainReply, err := buildOfficialPassiveReplyXML(reply)
		if err != nil {
			r.logf("warn", "build passive reply failed: %v", err)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, "success")
			return
		}
		if r.cfg.passiveReplyEncrypt() {
			ts := strconv.FormatInt(now, 10)
			nonce := randomNonce(8)
			envelope, err := encryptOfficialPassiveReply(plainReply, r.cfg.Token.String(), r.cfg.AppID.String(), ts, nonce, r.key)
			if err != nil {
				r.logf("warn", "encrypt passive reply failed: %v", err)
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = io.WriteString(w, "success")
				return
			}
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			_, _ = io.WriteString(w, envelope)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write(plainReply)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "success")
}

func (r *officialRuntime) isDuplicate(msg officialMessageXML) bool {
	key := strings.TrimSpace(msg.MsgID)
	if key == "" {
		h := sha1.Sum([]byte(msg.FromUserName + "|" + msg.CreateTime + "|" + msg.MsgType + "|" + msg.Content))
		key = hex.EncodeToString(h[:])
	}
	now := time.Now()
	r.dedupMu.Lock()
	defer r.dedupMu.Unlock()
	if len(r.seen) > 2048 {
		for k, t := range r.seen {
			if now.Sub(t) > dedupTTL {
				delete(r.seen, k)
			}
		}
	}
	if t, ok := r.seen[key]; ok && now.Sub(t) <= dedupTTL {
		return true
	}
	r.seen[key] = now
	return false
}

func readLimit(rc io.ReadCloser, limit int64) ([]byte, error) {
	if rc == nil {
		return nil, errors.New("nil body")
	}
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("body too large")
	}
	return data, nil
}

// ---- outbound ----

func parseOutgoingMessage(raw json.RawMessage) (*Message, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("weixin_official_account: message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("weixin_official_account: bad message: %w", err)
		}
		return &Message{
			Segments: []Segment{{Type: "text", Data: map[string]string{"text": s}}},
			Raw:      s,
		}, nil
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("weixin_official_account: bad message: %w", err)
	}
	if len(m.Segments) == 0 {
		var alt struct {
			Text    string `json:"text"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(raw, &alt)
		t := alt.Text
		if t == "" {
			t = alt.Content
		}
		if t != "" {
			m.Segments = []Segment{{Type: "text", Data: map[string]string{"text": t}}}
			m.Raw = t
		}
	}
	return &m, nil
}

type officialAPIResp struct {
	Errcode   int    `json:"errcode"`
	Errmsg    string `json:"errmsg"`
	MsgID     string `json:"msgid"`
	MediaID   string `json:"media_id"`
	Type      string `json:"type"`
	CreatedAt int64  `json:"created_at"`
}

type officialTokenResp struct {
	Errcode     int    `json:"errcode"`
	Errmsg      string `json:"errmsg"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

func (r *officialRuntime) getAccessToken() (string, error) {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	if r.accessToken != "" && time.Now().Before(r.tokenExpiry) {
		return r.accessToken, nil
	}
	q := url.Values{}
	q.Set("grant_type", "client_credential")
	q.Set("appid", r.cfg.AppID.String())
	q.Set("secret", r.cfg.AppSecret.String())
	endpoint := r.apiBase() + "token?" + q.Encode()
	var resp officialTokenResp
	if err := r.doJSON(http.MethodGet, endpoint, nil, &resp); err != nil {
		return "", err
	}
	if resp.Errcode != 0 {
		return "", fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", resp.Errcode, resp.Errmsg)
	}
	if resp.AccessToken == "" {
		return "", errors.New("weixin_official_account api error: empty access_token")
	}
	ttl := resp.ExpiresIn
	if ttl <= 0 {
		ttl = defaultTokenTTL
	}
	margin := 300
	if ttl <= 600 {
		margin = ttl / 10
	}
	r.accessToken = resp.AccessToken
	r.tokenExpiry = time.Now().Add(time.Duration(ttl-margin) * time.Second)
	return r.accessToken, nil
}

func (r *officialRuntime) doJSON(method, endpoint string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, endpoint, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("weixin_official_account api request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return fmt.Errorf("weixin_official_account api read failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("weixin_official_account api HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("weixin_official_account api bad response: %w", err)
		}
	}
	return nil
}

func splitTextChunks(text string, maxBytes int) []string {
	if text == "" {
		return nil
	}
	if len(text) <= maxBytes {
		return []string{text}
	}
	var out []string
	var b strings.Builder
	for _, rn := range text {
		sz := len(string(rn))
		if b.Len() > 0 && b.Len()+sz > maxBytes {
			out = append(out, b.String())
			b.Reset()
		}
		b.WriteRune(rn)
	}
	if b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

func (r *officialRuntime) sendText(userID, text string) (string, error) {
	token, err := r.getAccessToken()
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("access_token", token)
	endpoint := r.apiBase() + "message/custom/send?" + q.Encode()
	lastID := ""
	for _, chunk := range splitTextChunks(text, textChunkBytes) {
		payload := map[string]any{
			"touser":  userID,
			"msgtype": "text",
			"text":    map[string]string{"content": chunk},
		}
		var resp officialAPIResp
		if err := r.doJSON(http.MethodPost, endpoint, payload, &resp); err != nil {
			return "", err
		}
		if resp.Errcode != 0 {
			return "", fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", resp.Errcode, resp.Errmsg)
		}
		if resp.MsgID != "" {
			lastID = resp.MsgID
		} else {
			lastID = fmt.Sprintf("wxoa-%d", time.Now().UnixNano())
		}
	}
	return lastID, nil
}

func (r *officialRuntime) uploadMedia(mediaType, filename string, data []byte) (string, error) {
	token, err := r.getAccessToken()
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("media", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("access_token", token)
	q.Set("type", mediaType)
	endpoint := r.apiBase() + "media/upload?" + q.Encode()
	req, err := http.NewRequest(http.MethodPost, endpoint, &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("weixin_official_account api request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return "", fmt.Errorf("weixin_official_account api read failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("weixin_official_account api HTTP %d", resp.StatusCode)
	}
	var out officialAPIResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("weixin_official_account api bad response: %w", err)
	}
	if out.Errcode != 0 {
		return "", fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", out.Errcode, out.Errmsg)
	}
	if out.MediaID == "" {
		return "", errors.New("weixin_official_account api error: missing media_id")
	}
	return out.MediaID, nil
}

func (r *officialRuntime) sendMediaMessage(userID, msgType, mediaID, title, description string) (string, error) {
	token, err := r.getAccessToken()
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("access_token", token)
	endpoint := r.apiBase() + "message/custom/send?" + q.Encode()
	payload := map[string]any{
		"touser":  userID,
		"msgtype": msgType,
	}
	body := map[string]any{"media_id": mediaID}
	if msgType == "video" {
		if title != "" {
			body["title"] = title
		}
		if description != "" {
			body["description"] = description
		}
	}
	payload[msgType] = body
	var resp officialAPIResp
	if err := r.doJSON(http.MethodPost, endpoint, payload, &resp); err != nil {
		return "", err
	}
	if resp.Errcode != 0 {
		return "", fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", resp.Errcode, resp.Errmsg)
	}
	if resp.MsgID != "" {
		return resp.MsgID, nil
	}
	return fmt.Sprintf("wxoa-%d", time.Now().UnixNano()), nil
}

// downloadMedia fetches temporary media via media/get with a bounded body.
func (r *officialRuntime) downloadMedia(mediaID string) ([]byte, string, error) {
	mediaID = strings.TrimSpace(mediaID)
	if mediaID == "" {
		return nil, "", errors.New("weixin_official_account: media_id is required")
	}
	token, err := r.getAccessToken()
	if err != nil {
		return nil, "", err
	}
	q := url.Values{}
	q.Set("access_token", token)
	q.Set("media_id", mediaID)
	endpoint := r.apiBase() + "media/get?" + q.Encode()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("weixin_official_account api request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("weixin_official_account api HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("weixin_official_account media read failed: %w", err)
	}
	if int64(len(raw)) > maxMediaBytes {
		return nil, "", errors.New("weixin_official_account: media too large")
	}
	ct := resp.Header.Get("Content-Type")
	lowerCT := strings.ToLower(ct)
	trimmed := bytes.TrimSpace(raw)
	if strings.Contains(lowerCT, "json") || strings.Contains(lowerCT, "text/plain") || bytes.HasPrefix(trimmed, []byte("{")) {
		var respErr officialAPIResp
		if err := json.Unmarshal(trimmed, &respErr); err == nil && (respErr.Errcode != 0 || respErr.Errmsg != "") {
			return nil, "", fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", respErr.Errcode, respErr.Errmsg)
		}
		if bytes.HasPrefix(trimmed, []byte("{")) {
			return nil, "", errors.New("weixin_official_account api error: unexpected JSON media response")
		}
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	return raw, ct, nil
}

func (r *officialRuntime) sendImage(userID, mediaID string) (string, error) {
	token, err := r.getAccessToken()
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("access_token", token)
	endpoint := r.apiBase() + "message/custom/send?" + q.Encode()
	payload := map[string]any{
		"touser":  userID,
		"msgtype": "image",
		"image":   map[string]string{"media_id": mediaID},
	}
	var resp officialAPIResp
	if err := r.doJSON(http.MethodPost, endpoint, payload, &resp); err != nil {
		return "", err
	}
	if resp.Errcode != 0 {
		return "", fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", resp.Errcode, resp.Errmsg)
	}
	if resp.MsgID != "" {
		return resp.MsgID, nil
	}
	return fmt.Sprintf("wxoa-%d", time.Now().UnixNano()), nil
}

func resolveSegmentMedia(seg Segment) ([]byte, string, error) {
	var data []byte
	name := ""
	ref := ""
	if seg.Attach != nil {
		if len(seg.Attach.Data) > 0 {
			data = append([]byte(nil), seg.Attach.Data...)
		}
		name = strings.TrimSpace(seg.Attach.Name)
		if seg.Attach.URL != "" {
			ref = strings.TrimSpace(seg.Attach.URL)
		}
	}
	if len(data) == 0 && seg.Data != nil {
		ref = firstNonEmptyStr(ref, seg.Data["url"], seg.Data["file"])
		if name == "" {
			name = seg.Data["name"]
		}
	}
	if len(data) > 0 {
		if len(data) > maxMediaBytes {
			return nil, "", errors.New("media too large")
		}
		if name == "" {
			name = "media.bin"
		}
		return data, name, nil
	}
	if ref == "" {
		return nil, "", errors.New("image segment has no data or http(s) url")
	}
	u, err := url.Parse(ref)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", errors.New("image segment has no data or http(s) url")
	}
	resp, err := (&http.Client{Timeout: officialTimeout}).Get(ref)
	if err != nil {
		return nil, "", fmt.Errorf("fetch image: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("fetch image: HTTP %d", resp.StatusCode)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read image: %w", err)
	}
	if len(data) > maxMediaBytes {
		return nil, "", errors.New("image too large")
	}
	if name == "" {
		name = "image"
	}
	return data, name, nil
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (r *officialRuntime) send(target MessageTarget, m *Message) (*SentMessage, error) {
	if !r.isOnline() {
		return nil, fmt.Errorf("weixin_official_account: instance %s is not running", r.cfg.Name)
	}
	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	if targetType == "group" {
		return nil, errors.New("weixin_official_account: official account messages do not support group targets")
	}
	if targetType != "" && targetType != "private" {
		return nil, fmt.Errorf("weixin_official_account: unsupported target type %q", target.Type)
	}
	userID := strings.TrimSpace(target.UserID)
	if userID == "" {
		return nil, errors.New("weixin_official_account: target.user_id is required")
	}
	lastID := ""
	var textBuf strings.Builder
	flushText := func() error {
		if textBuf.Len() == 0 {
			return nil
		}
		id, err := r.sendText(userID, textBuf.String())
		if err != nil {
			return err
		}
		lastID = id
		textBuf.Reset()
		return nil
	}
	for _, seg := range m.Segments {
		switch seg.Type {
		case "text":
			textBuf.WriteString(seg.Data["text"])
		case "at":
			mention := firstNonEmptyStr(seg.Data["name"], seg.Data["qq"], seg.Data["user_id"])
			if mention != "" {
				textBuf.WriteString("@" + mention + " ")
			}
		case "reply":
			// Not supported by the official account customer-service API.
		case "image", "voice", "video", "file":
			if err := flushText(); err != nil {
				return nil, err
			}
			data, filename, err := resolveSegmentMedia(seg)
			if err != nil {
				return nil, fmt.Errorf("weixin_official_account: %s: %w", seg.Type, err)
			}
			uploadType := seg.Type
			if uploadType == "video" {
				uploadType = "video"
			}
			mediaID, err := r.uploadMedia(uploadType, filename, data)
			if err != nil {
				return nil, err
			}
			var id string
			if seg.Type == "image" {
				id, err = r.sendImage(userID, mediaID)
			} else {
				id, err = r.sendMediaMessage(userID, seg.Type, mediaID, seg.Data["title"], seg.Data["description"])
			}
			if err != nil {
				return nil, err
			}
			lastID = id
		default:
			return nil, fmt.Errorf("weixin_official_account: unsupported segment type %q", seg.Type)
		}
	}
	if err := flushText(); err != nil {
		return nil, err
	}
	if lastID == "" {
		return nil, errors.New("weixin_official_account: message has no sendable segments")
	}
	return &SentMessage{MessageID: lastID}, nil
}

// ---- plugin adapter ----

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*officialRuntime
	started   bool
	stopped   bool
}

func newPluginAdapter() *pluginAdapter {
	return &pluginAdapter{queue: newEmitQueue()}
}

func (a *pluginAdapter) emitLog(msg string) {
	a.queue.push("adapter.emit", map[string]any{"action": "log", "msg": msg})
}

func (a *pluginAdapter) emitBotConnected(botID, nickname string) {
	a.queue.push("adapter.emit", map[string]any{
		"action":   "bot_connected",
		"bot_id":   botID,
		"nickname": nickname,
	})
}

func (a *pluginAdapter) emitBotDisconnected(botID, reason string) {
	a.queue.push("adapter.emit", map[string]any{
		"action": "bot_disconnected",
		"bot_id": botID,
		"reason": reason,
	})
}

func (a *pluginAdapter) emitEvent(ev EventPayload) {
	a.queue.push("adapter.emit", map[string]any{
		"action": "event",
		"event":  ev,
	})
}

func (a *pluginAdapter) Start(payload []byte) error {
	instances, err := parseConfigPayload(string(payload))
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.started && !a.stopped {
		a.mu.Unlock()
		return errors.New("weixin_official_account: adapter already started")
	}
	a.mu.Unlock()

	built := make([]*officialRuntime, 0, len(instances))
	for _, cfg := range instances {
		rt, err := newOfficialRuntime(cfg, a)
		if err != nil {
			return err
		}
		built = append(built, rt)
	}
	a.queue.clear()
	startedRts := make([]*officialRuntime, 0, len(built))
	for _, rt := range built {
		if err := rt.start(); err != nil {
			for _, s := range startedRts {
				s.stop("start failed")
			}
			a.queue.clear()
			return err
		}
		startedRts = append(startedRts, rt)
	}
	a.mu.Lock()
	a.instances = built
	a.started = true
	a.stopped = false
	a.mu.Unlock()
	return nil
}

func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	a.stopped = true
	a.started = false
	rts := append([]*officialRuntime(nil), a.instances...)
	a.mu.Unlock()

	a.queue.clear()
	for _, rt := range rts {
		rt.stop(reason)
	}
	calls := a.queue.drain()
	a.queue.clear()
	return calls
}

func (a *pluginAdapter) Poll() []HostCall {
	return a.queue.drain()
}

func (a *pluginAdapter) Instances() []InstanceInfo {
	a.mu.Lock()
	rts := append([]*officialRuntime(nil), a.instances...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(rts))
	for _, rt := range rts {
		out = append(out, InstanceInfo{
			Name:     rt.cfg.Name.String(),
			BotID:    rt.cfg.Name.String(),
			Nickname: rt.cfg.Name.String(),
			Protocol: "weixin_official_account",
			Online:   rt.isOnline(),
		})
	}
	return out
}

func (a *pluginAdapter) runtimeForBot(botID string) (*officialRuntime, error) {
	a.mu.Lock()
	rts := append([]*officialRuntime(nil), a.instances...)
	a.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if botID != "" {
		for _, rt := range rts {
			if rt.cfg.Name.String() == botID {
				return rt, nil
			}
		}
	}
	if len(rts) == 1 {
		return rts[0], nil
	}
	if len(rts) == 0 {
		return nil, errors.New("weixin_official_account: adapter not started")
	}
	if botID == "" {
		return nil, errors.New("weixin_official_account: bot_id is required")
	}
	return nil, fmt.Errorf("weixin_official_account: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("weixin_official_account: bad send payload: %w", err)
	}
	m, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, err
	}
	if m == nil || len(m.Segments) == 0 {
		return nil, errors.New("weixin_official_account: message is required")
	}
	rt, err := a.runtimeForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	return rt.send(req.Target, m)
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("weixin_official_account: bad api payload: %w", err)
	}
	rt, err := a.runtimeForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "get_status":
		return map[string]any{
			"ok":               true,
			"name":             rt.cfg.Name.String(),
			"bot_id":           rt.cfg.Name.String(),
			"protocol":         "weixin_official_account",
			"mode":             "webhook+active",
			"online":           rt.isOnline(),
			"app_id":           rt.cfg.AppID.String(),
			"port":             rt.cfg.port(),
			"webhook_path":     rt.cfg.webhookPath(),
			"active_send_mode": true,
		}, nil
	case "get_login_info":
		return map[string]any{
			"ok":       true,
			"user_id":  rt.cfg.AppID.String(),
			"nickname": rt.cfg.Name.String(),
			"bot_id":   rt.cfg.Name.String(),
			"online":   rt.isOnline(),
			"app_id":   rt.cfg.AppID.String(),
		}, nil
	case "download_media", "get_media":
		params := map[string]any{}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		mediaID := strings.TrimSpace(anyToString(params["media_id"]))
		data, mime, err := rt.downloadMedia(mediaID)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":          true,
			"media_id":    mediaID,
			"size":        len(data),
			"mime":        mime,
			"data_base64": base64.StdEncoding.EncodeToString(data),
		}, nil
	case "send_template":
		return rt.sendTemplateMessage(req.Params)
	case "menu_create", "create_menu":
		return rt.menuAPI(http.MethodPost, "menu/create", req.Params)
	case "menu_get", "get_menu":
		return rt.menuAPI(http.MethodGet, "menu/get", nil)
	case "menu_delete", "delete_menu":
		return rt.menuAPI(http.MethodGet, "menu/delete", nil)
	default:
		return nil, fmt.Errorf("weixin_official_account: unsupported api action %q", req.Action)
	}
}

func anyToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatInt(int64(x), 10)
	default:
		return ""
	}
}

func (r *officialRuntime) sendTemplateMessage(raw json.RawMessage) (any, error) {
	params := map[string]any{}
	if len(raw) > 0 && strings.TrimSpace(string(raw)) != "null" {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, fmt.Errorf("weixin_official_account: bad template params: %w", err)
		}
	}
	touser := strings.TrimSpace(anyToString(params["touser"]))
	templateID := strings.TrimSpace(anyToString(params["template_id"]))
	if touser == "" || templateID == "" {
		return nil, errors.New("weixin_official_account: touser and template_id are required")
	}
	payload := map[string]any{
		"touser":      touser,
		"template_id": templateID,
	}
	if v := strings.TrimSpace(anyToString(params["url"])); v != "" {
		payload["url"] = v
	}
	if v := strings.TrimSpace(anyToString(params["client_msg_id"])); v != "" {
		payload["client_msg_id"] = v
	}
	if data, ok := params["data"].(map[string]any); ok && len(data) > 0 {
		payload["data"] = data
	}
	if mp, ok := params["miniprogram"].(map[string]any); ok && len(mp) > 0 {
		payload["miniprogram"] = mp
	}
	token, err := r.getAccessToken()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("access_token", token)
	endpoint := r.apiBase() + "message/template/send?" + q.Encode()
	var resp officialAPIResp
	if err := r.doJSON(http.MethodPost, endpoint, payload, &resp); err != nil {
		return nil, err
	}
	if resp.Errcode != 0 {
		return nil, fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", resp.Errcode, resp.Errmsg)
	}
	return map[string]any{"ok": true, "msgid": resp.MsgID}, nil
}

func (r *officialRuntime) menuAPI(method, endpoint string, raw json.RawMessage) (any, error) {
	token, err := r.getAccessToken()
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("access_token", token)
	urlStr := r.apiBase() + endpoint + "?" + q.Encode()
	var body any
	if method == http.MethodPost {
		params := map[string]any{}
		if len(raw) > 0 && strings.TrimSpace(string(raw)) != "null" {
			if err := json.Unmarshal(raw, &params); err != nil {
				return nil, fmt.Errorf("weixin_official_account: bad menu params: %w", err)
			}
		}
		if b, ok := params["button"]; ok {
			body = map[string]any{"button": b}
		} else if len(params) > 0 {
			body = params
		}
		if body == nil {
			return nil, errors.New("weixin_official_account: menu button is required")
		}
	}
	var resp map[string]any
	if err := r.doJSON(method, urlStr, body, &resp); err != nil {
		return nil, err
	}
	if ec, ok := resp["errcode"]; ok {
		if f, ok := ec.(float64); ok && f != 0 {
			return nil, fmt.Errorf("weixin_official_account api error: errcode=%d errmsg=%s", int(f), anyToString(resp["errmsg"]))
		}
	}
	return resp, nil
}
