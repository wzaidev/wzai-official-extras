package main

import (
	"bytes"
	"context"
	"crypto/sha1"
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
	wecomHTTPTimeo  = 20 * time.Second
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

type wecomRuntime struct {
	cfg     InstanceConfig
	adapter *pluginAdapter
	key     []byte

	mu       sync.Mutex
	online   bool
	agentID  string
	server   *http.Server
	listener net.Listener
	started  bool

	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time

	dedupMu sync.Mutex
	seen    map[string]time.Time

	kfMu      sync.Mutex
	kfCursors map[string]string
	kfTokens  map[string]string
}

func newWecomRuntime(cfg InstanceConfig, adapter *pluginAdapter) (*wecomRuntime, error) {
	key, err := decodeAESKey(cfg.EncodingAESKey.String())
	if err != nil {
		return nil, fmt.Errorf("wecom: %s: encoding_aes_key: %w", cfg.Name, err)
	}
	return &wecomRuntime{
		cfg:       cfg,
		adapter:   adapter,
		key:       key,
		agentID:   cfg.AgentID.String(),
		seen:      map[string]time.Time{},
		kfCursors: map[string]string{},
		kfTokens:  map[string]string{},
	}, nil
}

func (r *wecomRuntime) httpClient() *http.Client {
	return &http.Client{Timeout: wecomHTTPTimeo}
}

func (r *wecomRuntime) apiBase() string {
	return normalizeAPIBase(r.cfg.APIBaseURL.String())
}

func (r *wecomRuntime) logf(level, format string, args ...any) {
	msg := fmt.Sprintf("wecom [%s]", r.cfg.Name)
	if level != "" {
		msg += " " + level
	}
	msg += ": " + fmt.Sprintf(format, args...)
	r.adapter.emitLog(msg)
}

func (r *wecomRuntime) start() error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return fmt.Errorf("wecom: instance %s already started", r.cfg.Name)
	}
	addr := net.JoinHostPort(r.cfg.callbackHost(), strconv.Itoa(r.cfg.port()))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		r.mu.Unlock()
		return fmt.Errorf("wecom: listen %s: %w", addr, err)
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

func (r *wecomRuntime) stop(reason string) {
	r.mu.Lock()
	srv := r.server
	r.server = nil
	wasOnline := r.online
	r.online = false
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

func (r *wecomRuntime) isOnline() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.online
}

func (r *wecomRuntime) currentAgentID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.agentID
}

func (r *wecomRuntime) learnAgentID(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	r.mu.Lock()
	r.agentID = id
	r.mu.Unlock()
}

// ServeHTTP implements the WeCom callback endpoints.
func (r *wecomRuntime) ServeHTTP(w http.ResponseWriter, req *http.Request) {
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

func (r *wecomRuntime) handleVerify(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	sig := strings.TrimSpace(q.Get("msg_signature"))
	ts := strings.TrimSpace(q.Get("timestamp"))
	nonce := strings.TrimSpace(q.Get("nonce"))
	echo := q.Get("echostr")
	if sig == "" || ts == "" || nonce == "" || echo == "" {
		http.Error(w, "missing parameters", http.StatusBadRequest)
		return
	}
	plain, err := decryptWecomEnvelope(echo, r.cfg.Token.String(), ts, nonce, sig, r.cfg.CorpID.String(), r.key)
	if err != nil {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(plain)
}

func (r *wecomRuntime) handleCallback(w http.ResponseWriter, req *http.Request) {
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
	var env wecomEnvelopeXML
	if err := xml.Unmarshal(body, &env); err != nil || strings.TrimSpace(env.Encrypt) == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	plain, err := decryptWecomEnvelope(env.Encrypt, r.cfg.Token.String(), ts, nonce, sig, r.cfg.CorpID.String(), r.key)
	if err != nil {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	var msg wecomMessageXML
	if err := xml.Unmarshal(plain, &msg); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	r.learnAgentID(msg.AgentID)
	if msg.FromUserName != "" && r.cfg.BotUserID != "" && msg.FromUserName == r.cfg.BotUserID.String() {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "success")
		return
	}
	if isKFEventMessage(r.cfg, msg) {
		r.handleKFSync(req.Context(), msg)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "success")
		return
	}
	if r.isDuplicate(msg) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "success")
		return
	}
	ev := convertWecomMessage(r.cfg, msg, time.Now())
	if ev != nil {
		if r.cfg.DownloadInboundMedia {
			r.attachInboundMedia(ev)
		}
		r.adapter.emitEvent(*ev)
		if replyText := strings.TrimSpace(r.cfg.PassiveReplyText.String()); replyText != "" && msg.FromUserName != "" {
			if r.writePassiveReply(w, msg.FromUserName, replyText) {
				return
			}
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "success")
}

// writePassiveReply writes a synchronous passive XML reply (plain or encrypted)
// and reports whether the response was written.
func (r *wecomRuntime) writePassiveReply(w http.ResponseWriter, toUser, text string) bool {
	now := time.Now().Unix()
	fromUser := msgFromUserForReply(r.cfg, toUser)
	reply := passiveReply{
		ToUser:     toUser,
		FromUser:   fromUser,
		CreateTime: now,
		MsgType:    "text",
		Content:    text,
	}
	plain, err := buildWecomPassiveReplyXML(reply)
	if err != nil {
		r.logf("warn", "build passive reply failed: %v", err)
		return false
	}
	if r.cfg.passiveReplyEncrypt() {
		ts := strconv.FormatInt(now, 10)
		nonce := randomNonce(8)
		envelope, err := encryptWecomPassiveReply(plain, r.cfg.Token.String(), r.cfg.CorpID.String(), ts, nonce, r.key)
		if err != nil {
			r.logf("warn", "encrypt passive reply failed: %v", err)
			return false
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = io.WriteString(w, envelope)
		return true
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write(plain)
	return true
}

func msgFromUserForReply(cfg InstanceConfig, toUser string) string {
	if cfg.KFName != "" {
		return cfg.KFName.String()
	}
	if cfg.BotUserID != "" {
		return cfg.BotUserID.String()
	}
	return cfg.CorpID.String()
}

func (r *wecomRuntime) isDuplicate(msg wecomMessageXML) bool {
	key := strings.TrimSpace(msg.MsgID)
	if key == "" {
		h := sha1.Sum([]byte(msg.FromUserName + "|" + msg.CreateTime + "|" + msg.MsgType + "|" + msg.Content))
		key = hex.EncodeToString(h[:])
	}
	return r.isDuplicateKey(key)
}

func (r *wecomRuntime) isDuplicateKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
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

func convertWecomMessage(cfg InstanceConfig, msg wecomMessageXML, now time.Time) *EventPayload {
	from := strings.TrimSpace(msg.FromUserName)
	if from == "" {
		return nil
	}
	msgType := strings.ToLower(strings.TrimSpace(msg.MsgType))
	if msgType == "event" {
		return convertWecomEvent(cfg, msg, now)
	}
	segments := []Segment{}
	var text string
	switch msgType {
	case "text":
		text = msg.Content
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
	case "image":
		text = "[图片]"
		seg := Segment{Type: "image", Data: map[string]string{"id": msg.MediaID, "url": msg.PicURL}}
		if msg.PicURL != "" {
			seg.Attach = &Attachment{ID: msg.MediaID, URL: msg.PicURL}
		}
		segments = append(segments, seg)
	case "voice":
		if strings.TrimSpace(msg.Recognition) != "" {
			text = strings.TrimSpace(msg.Recognition)
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
		} else {
			text = "[语音]"
		}
		if msg.MediaID != "" {
			segments = append(segments, Segment{
				Type:   "voice",
				Data:   map[string]string{"media_id": msg.MediaID, "format": msg.Format},
				Attach: &Attachment{ID: msg.MediaID},
			})
		} else if len(segments) == 0 {
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
		}
	case "video":
		text = "[视频]"
		if msg.MediaID != "" {
			segments = append(segments, Segment{
				Type:   "video",
				Data:   map[string]string{"media_id": msg.MediaID, "thumb_media_id": msg.ThumbMediaID},
				Attach: &Attachment{ID: msg.MediaID},
			})
		} else {
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
		}
	case "file":
		text = "[文件]"
		if msg.FileName != "" {
			text += " " + msg.FileName
		}
		if msg.MediaID != "" {
			segments = append(segments, Segment{
				Type:   "file",
				Data:   map[string]string{"media_id": msg.MediaID, "name": msg.FileName},
				Attach: &Attachment{ID: msg.MediaID, Name: msg.FileName},
			})
		} else {
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
		}
	case "location":
		text = "[位置]"
		if msg.Label != "" {
			text += " " + msg.Label
		}
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text, "lat": msg.Latitude, "lng": msg.Longitude}})
	case "link":
		text = "[链接]"
		if msg.Title != "" {
			text += " " + msg.Title
		}
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text, "url": msg.URL}})
	default:
		if msgType == "" {
			msgType = "unknown"
		}
		text = "[" + msgType + "]"
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
	}
	messageID := strings.TrimSpace(msg.MsgID)
	if messageID == "" {
		messageID = strings.TrimSpace(msg.MsgDataID)
	}
	if messageID == "" {
		messageID = fmt.Sprintf("wecom-%s-%d", from, now.UnixNano())
	}
	ts := parseInt64Default(msg.CreateTime, now.Unix())
	return &EventPayload{
		Kind:        "message",
		Type:        "message.private",
		Adapter:     adapterName,
		BotID:       cfg.Name.String(),
		Time:        ts,
		MessageType: "private",
		UserID:      from,
		MessageID:   messageID,
		Text:        text,
		RawMessage:  text,
		Sender: SenderInfo{
			UserID:   from,
			Nickname: from,
		},
		Message: &Message{Segments: segments, Raw: text},
	}
}

func parseInt64Default(raw string, fallback int64) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func parseOutgoingMessage(raw json.RawMessage) (*Message, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("wecom: message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("wecom: bad message: %w", err)
		}
		return &Message{
			Segments: []Segment{{Type: "text", Data: map[string]string{"text": s}}},
			Raw:      s,
		}, nil
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("wecom: bad message: %w", err)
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

// ---- REST API ----

type wecomAPIResp struct {
	Errcode   int    `json:"errcode"`
	Errmsg    string `json:"errmsg"`
	MsgID     string `json:"msgid"`
	MediaID   string `json:"media_id"`
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
}

type wecomTokenResp struct {
	Errcode     int    `json:"errcode"`
	Errmsg      string `json:"errmsg"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

func (r *wecomRuntime) getAccessToken() (string, error) {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	if r.accessToken != "" && time.Now().Before(r.tokenExpiry) {
		return r.accessToken, nil
	}
	q := url.Values{}
	q.Set("corpid", r.cfg.CorpID.String())
	q.Set("corpsecret", r.cfg.Secret.String())
	endpoint := r.apiBase() + "gettoken?" + q.Encode()
	var resp wecomTokenResp
	if err := r.doJSON(http.MethodGet, endpoint, nil, &resp, nil); err != nil {
		return "", err
	}
	if resp.Errcode != 0 {
		return "", fmt.Errorf("wecom api error: errcode=%d errmsg=%s", resp.Errcode, resp.Errmsg)
	}
	if resp.AccessToken == "" {
		return "", errors.New("wecom api error: empty access_token")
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

func (r *wecomRuntime) doJSON(method, endpoint string, body any, out any, headers map[string]string) error {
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
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("wecom api request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return fmt.Errorf("wecom api read failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("wecom api HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("wecom api bad response: %w", err)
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

// sendAPIMessage sends one payload through message/send (self-built app),
// appchat/send (group chat) or kf/send_msg (WeChat customer service).
func (r *wecomRuntime) sendAPIMessage(userID, groupID string, agentID int64, msgType string, body map[string]any) (string, error) {
	token, err := r.getAccessToken()
	if err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("access_token", token)
	var endpoint string
	var payload map[string]any
	switch {
	case strings.TrimSpace(groupID) != "":
		endpoint = r.apiBase() + "appchat/send?" + q.Encode()
		payload = map[string]any{
			"chatid":  strings.TrimSpace(groupID),
			"msgtype": msgType,
			msgType:   body,
		}
	case strings.TrimSpace(r.cfg.KFName.String()) != "":
		endpoint = r.apiBase() + "kf/send_msg?" + q.Encode()
		payload = map[string]any{
			"touser":    userID,
			"open_kfid": r.cfg.KFName.String(),
			"msgtype":   msgType,
			msgType:     body,
		}
	default:
		endpoint = r.apiBase() + "message/send?" + q.Encode()
		payload = map[string]any{
			"touser":  userID,
			"msgtype": msgType,
			"agentid": agentID,
			msgType:   body,
			"safe":    0,
		}
	}
	var resp wecomAPIResp
	if err := r.doJSON(http.MethodPost, endpoint, payload, &resp, nil); err != nil {
		return "", err
	}
	if resp.Errcode != 0 {
		return "", fmt.Errorf("wecom api error: errcode=%d errmsg=%s", resp.Errcode, resp.Errmsg)
	}
	if resp.MsgID != "" {
		return resp.MsgID, nil
	}
	return fmt.Sprintf("wecom-%d", time.Now().UnixNano()), nil
}

func (r *wecomRuntime) sendTextTo(userID, groupID string, agentID int64, text string) (string, error) {
	lastID := ""
	chunkSize := textChunkBytes
	if strings.TrimSpace(groupID) != "" || strings.TrimSpace(r.cfg.KFName.String()) != "" {
		chunkSize = 2048
	}
	for _, chunk := range splitTextChunks(text, chunkSize) {
		id, err := r.sendAPIMessage(userID, groupID, agentID, "text", map[string]any{"content": chunk})
		if err != nil {
			return "", err
		}
		lastID = id
	}
	return lastID, nil
}

func (r *wecomRuntime) sendText(userID string, agentID int64, text string) (string, error) {
	return r.sendTextTo(userID, "", agentID, text)
}

func (r *wecomRuntime) uploadMedia(mediaType, filename string, data []byte) (string, error) {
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
		return "", fmt.Errorf("wecom api request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return "", fmt.Errorf("wecom api read failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("wecom api HTTP %d", resp.StatusCode)
	}
	var out wecomAPIResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("wecom api bad response: %w", err)
	}
	if out.Errcode != 0 {
		return "", fmt.Errorf("wecom api error: errcode=%d errmsg=%s", out.Errcode, out.Errmsg)
	}
	if out.MediaID == "" {
		return "", errors.New("wecom api error: missing media_id")
	}
	return out.MediaID, nil
}

func (r *wecomRuntime) sendImage(userID string, agentID int64, mediaID string) (string, error) {
	return r.sendAPIMessage(userID, "", agentID, "image", map[string]any{"media_id": mediaID})
}

func (r *wecomRuntime) sendMediaTo(userID, groupID string, agentID int64, seg Segment, data []byte, filename string) (string, error) {
	uploadType := seg.Type
	mediaID, err := r.uploadMedia(uploadType, filename, data)
	if err != nil {
		return "", err
	}
	body := map[string]any{"media_id": mediaID}
	if seg.Type == "video" {
		title := firstNonEmptyStr(seg.Data["title"], filename)
		desc := seg.Data["description"]
		if title != "" {
			body["title"] = title
		}
		if desc != "" {
			body["description"] = desc
		}
	}
	return r.sendAPIMessage(userID, groupID, agentID, seg.Type, body)
}

func resolveSegmentMedia(seg Segment) ([]byte, string, error) {
	var data []byte
	name := ""
	var ref string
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
	resp, err := (&http.Client{Timeout: wecomHTTPTimeo}).Get(ref)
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

func (r *wecomRuntime) send(target MessageTarget, m *Message) (*SentMessage, error) {
	if !r.isOnline() {
		return nil, fmt.Errorf("wecom: instance %s is not running", r.cfg.Name)
	}
	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	if targetType == "" {
		if strings.TrimSpace(target.GroupID) != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	if targetType != "group" && targetType != "private" {
		return nil, fmt.Errorf("wecom: unsupported target type %q", target.Type)
	}
	isKF := strings.TrimSpace(r.cfg.KFName.String()) != ""
	groupID := ""
	userID := strings.TrimSpace(target.UserID)
	if targetType == "group" {
		if isKF {
			return nil, errors.New("wecom: KF mode does not support group targets")
		}
		groupID = strings.TrimSpace(target.GroupID)
		if groupID == "" {
			return nil, errors.New("wecom: target.group_id is required")
		}
	} else if userID == "" {
		return nil, errors.New("wecom: target.user_id is required")
	}
	var agentID int64
	if groupID == "" && !isKF {
		agentIDRaw := strings.TrimSpace(r.currentAgentID())
		if agentIDRaw == "" {
			return nil, errors.New("wecom: agent_id is not configured and has not been learned from a callback yet")
		}
		parsed, err := strconv.ParseInt(agentIDRaw, 10, 64)
		if err != nil || parsed <= 0 {
			return nil, errors.New("wecom: agent_id is not a positive integer")
		}
		agentID = parsed
	}
	lastID := ""
	var textBuf strings.Builder
	flushText := func() error {
		if textBuf.Len() == 0 {
			return nil
		}
		id, err := r.sendTextTo(userID, groupID, agentID, textBuf.String())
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
			// Reply segments are not supported by the WeCom app text API.
		case "image", "voice", "video", "file":
			if err := flushText(); err != nil {
				return nil, err
			}
			data, filename, err := resolveSegmentMedia(seg)
			if err != nil {
				return nil, fmt.Errorf("wecom: %s: %w", seg.Type, err)
			}
			if seg.Type == "voice" && (filename == "" || filename == "media.bin") {
				filename = "voice.amr"
			}
			if seg.Type == "file" && (filename == "" || filename == "media.bin") {
				filename = firstNonEmptyStr(seg.Data["name"], "file.bin")
			}
			id, err := r.sendMediaTo(userID, groupID, agentID, seg, data, filename)
			if err != nil {
				return nil, err
			}
			lastID = id
		default:
			return nil, fmt.Errorf("wecom: unsupported segment type %q", seg.Type)
		}
	}
	if err := flushText(); err != nil {
		return nil, err
	}
	if lastID == "" {
		return nil, errors.New("wecom: message has no sendable segments")
	}
	return &SentMessage{MessageID: lastID}, nil
}

// ---- plugin adapter ----

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*wecomRuntime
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
		return errors.New("wecom: adapter already started")
	}
	a.mu.Unlock()

	built := make([]*wecomRuntime, 0, len(instances))
	for _, cfg := range instances {
		rt, err := newWecomRuntime(cfg, a)
		if err != nil {
			return err
		}
		built = append(built, rt)
	}
	a.queue.clear()
	startedRts := make([]*wecomRuntime, 0, len(built))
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
	rts := append([]*wecomRuntime(nil), a.instances...)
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
	rts := append([]*wecomRuntime(nil), a.instances...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(rts))
	for _, rt := range rts {
		info := InstanceInfo{
			Name:     rt.cfg.Name.String(),
			BotID:    rt.cfg.Name.String(),
			Nickname: rt.cfg.Name.String(),
			Protocol: "wecom",
			Online:   rt.isOnline(),
		}
		out = append(out, info)
	}
	return out
}

func (a *pluginAdapter) runtimeForBot(botID string) (*wecomRuntime, error) {
	a.mu.Lock()
	rts := append([]*wecomRuntime(nil), a.instances...)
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
		return nil, errors.New("wecom: adapter not started")
	}
	if botID == "" {
		return nil, errors.New("wecom: bot_id is required")
	}
	return nil, fmt.Errorf("wecom: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("wecom: bad send payload: %w", err)
	}
	m, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, err
	}
	if m == nil || len(m.Segments) == 0 {
		return nil, errors.New("wecom: message is required")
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
		return nil, fmt.Errorf("wecom: bad api payload: %w", err)
	}
	rt, err := a.runtimeForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "get_status":
		return map[string]any{
			"ok":           true,
			"name":         rt.cfg.Name.String(),
			"bot_id":       rt.cfg.Name.String(),
			"protocol":     "wecom",
			"mode":         "webhook",
			"online":       rt.isOnline(),
			"port":         rt.cfg.port(),
			"webhook_path": rt.cfg.webhookPath(),
			"agent_id":     rt.currentAgentID(),
			"kf_name":      rt.cfg.KFName.String(),
		}, nil
	case "get_login_info":
		return map[string]any{
			"ok":       true,
			"user_id":  rt.cfg.Name.String(),
			"nickname": rt.cfg.Name.String(),
			"bot_id":   rt.cfg.Name.String(),
			"online":   rt.isOnline(),
			"agent_id": rt.currentAgentID(),
			"kf_name":  rt.cfg.KFName.String(),
		}, nil
	case "download_media", "get_media":
		params := map[string]any{}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		mediaID := mapToStr(params, "media_id", "id")
		data, mime, err := rt.downloadMedia(mediaID)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":          true,
			"media_id":    mediaID,
			"size":        len(data),
			"mime":        mime,
			"data_base64": base64Of(data),
		}, nil
	default:
		return nil, fmt.Errorf("wecom: unsupported api action %q", req.Action)
	}
}
