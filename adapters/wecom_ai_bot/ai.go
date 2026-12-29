package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxWebhookBody    = 1 << 20
	maxAPIResponse    = 1 << 20
	maxMediaBytes     = 10 << 20
	maxWSMessage      = 1 << 20
	markdownChunkSize = 4096
	aiHTTPTimeout     = 20 * time.Second
	pendingTTL        = 10 * time.Minute
	dedupTTL          = 2 * time.Minute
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

type pendingReply struct {
	ReqID    string
	StreamID string
	Expires  time.Time
}

var reqSeq atomic.Int64

type aiRuntime struct {
	cfg     InstanceConfig
	adapter *pluginAdapter
	key     []byte
	client  *http.Client

	mu       sync.Mutex
	online   bool
	started  bool
	cancel   context.CancelFunc
	done     chan struct{}
	conn     *websocket.Conn
	server   *http.Server
	listener net.Listener

	writeMu sync.Mutex

	waiterMu sync.Mutex
	waiters  map[string]chan map[string]any

	pendingMu sync.Mutex
	pending   map[string]pendingReply

	dedupMu sync.Mutex
	seen    map[string]time.Time
}

func newAIRuntime(cfg InstanceConfig, adapter *pluginAdapter) (*aiRuntime, error) {
	r := &aiRuntime{
		cfg:     cfg,
		adapter: adapter,
		client:  &http.Client{Timeout: aiHTTPTimeout},
		waiters: map[string]chan map[string]any{},
		pending: map[string]pendingReply{},
		seen:    map[string]time.Time{},
	}
	if cfg.ConnectionMode.String() == "webhook" {
		key, err := decodeAESKey(cfg.EncodingAESKey.String())
		if err != nil {
			return nil, fmt.Errorf("wecom_ai_bot: %s: encoding_aes_key: %w", cfg.Name, err)
		}
		r.key = key
	}
	return r, nil
}

func (r *aiRuntime) logf(level, format string, args ...any) {
	msg := fmt.Sprintf("wecom_ai_bot [%s]", r.cfg.Name)
	if level != "" {
		msg += " " + level
	}
	msg += ": " + fmt.Sprintf(format, args...)
	r.adapter.emitLog(msg)
}

func (r *aiRuntime) isOnline() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.online
}

func (r *aiRuntime) currentConn() *websocket.Conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conn
}

func (r *aiRuntime) markOnline() {
	r.mu.Lock()
	was := r.online
	r.online = true
	r.mu.Unlock()
	if !was {
		nick := r.cfg.BotName.String()
		if nick == "" {
			nick = r.cfg.Name.String()
		}
		r.adapter.emitBotConnected(r.cfg.Name.String(), nick)
		r.logf("info", "bot online")
	}
}

func (r *aiRuntime) markOffline(reason string) {
	r.mu.Lock()
	if !r.online {
		r.mu.Unlock()
		return
	}
	r.online = false
	r.mu.Unlock()
	r.adapter.emitBotDisconnected(r.cfg.Name.String(), reason)
}

func (r *aiRuntime) start() error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return fmt.Errorf("wecom_ai_bot: instance %s already started", r.cfg.Name)
	}
	r.started = true
	r.mu.Unlock()

	if r.cfg.ConnectionMode.String() == "long_connection" {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		r.mu.Lock()
		r.cancel = cancel
		r.done = done
		r.mu.Unlock()
		go r.runLongConnection(ctx, done)
		return nil
	}
	if err := r.startWebhook(); err != nil {
		r.mu.Lock()
		r.started = false
		r.mu.Unlock()
		return err
	}
	return nil
}

func (r *aiRuntime) startWebhook() error {
	addr := net.JoinHostPort(r.cfg.callbackHost(), strconv.Itoa(r.cfg.port()))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("wecom_ai_bot: listen %s: %w", addr, err)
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
	r.mu.Lock()
	r.listener = ln
	r.server = srv
	r.online = true
	r.mu.Unlock()
	nick := r.cfg.BotName.String()
	if nick == "" {
		nick = r.cfg.Name.String()
	}
	r.adapter.emitBotConnected(r.cfg.Name.String(), nick)
	r.logf("info", "webhook listening on %s%s", addr, r.cfg.webhookPath())
	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.logf("error", "webhook server stopped: %v", err)
		}
		r.markOffline("webhook server stopped")
	}()
	return nil
}

func (r *aiRuntime) stop(reason string) {
	r.mu.Lock()
	wasOnline := r.online
	r.online = false
	r.started = false
	cancel := r.cancel
	r.cancel = nil
	conn := r.conn
	r.conn = nil
	srv := r.server
	r.server = nil
	done := r.done
	r.done = nil
	r.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	if srv != nil {
		ctx, timeoutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(ctx)
		timeoutCancel()
		_ = srv.Close()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			r.logf("warn", "stop timed out waiting for connection loop")
		}
	}
	if wasOnline {
		r.adapter.emitBotDisconnected(r.cfg.Name.String(), reason)
	}
}

// ---- long connection ----

func (r *aiRuntime) runLongConnection(ctx context.Context, done chan struct{}) {
	defer close(done)
	baseInterval := time.Duration(r.cfg.reconnectInterval()) * time.Second
	if baseInterval <= 0 {
		baseInterval = 3 * time.Second
	}
	backoff := baseInterval
	for {
		if ctx.Err() != nil {
			return
		}
		connected, err := r.runWSOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.logf("error", "long connection error: %v", err)
		}
		r.markOffline("connection closed")
		if !r.cfg.reconnectEnabled() {
			return
		}
		if connected {
			backoff = baseInterval
		}
		r.logf("info", "reconnect scheduled after %s", backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

func (r *aiRuntime) runWSOnce(ctx context.Context) (bool, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, r.cfg.WSURL.String(), nil)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return false, fmt.Errorf("dial failed: %w", err)
	}
	defer conn.Close()
	conn.SetReadLimit(maxWSMessage)

	r.mu.Lock()
	r.conn = conn
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		if r.conn == conn {
			r.conn = nil
		}
		r.mu.Unlock()
	}()

	reqID := newReqID()
	sub := map[string]any{
		"cmd":     "aibot_subscribe",
		"headers": map[string]any{"req_id": reqID},
		"body":    map[string]any{"bot_id": r.cfg.WSBotID.String(), "secret": r.cfg.WSSecret.String()},
	}
	if err := r.writeJSON(conn, sub); err != nil {
		return false, errors.New("subscribe send failed")
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := conn.ReadMessage()
	if err != nil {
		return false, fmt.Errorf("subscribe response failed: %w", err)
	}
	_ = conn.SetReadDeadline(time.Time{})
	frame, err := decodeFrame(data)
	if err != nil {
		return false, errors.New("subscribe response is not JSON")
	}
	if ec := getInt64(frame, "errcode"); ec != 0 {
		return false, fmt.Errorf("subscribe failed: errcode=%d errmsg=%s", ec, getStr(frame, "errmsg"))
	}

	r.markOnline()
	hbCtx, hbCancel := context.WithCancel(ctx)
	defer hbCancel()
	go r.heartbeatLoop(hbCtx, conn)

	for {
		if ctx.Err() != nil {
			return true, nil
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return true, nil
			}
			return true, fmt.Errorf("read failed: %w", err)
		}
		frame, err := decodeFrame(data)
		if err != nil {
			continue
		}
		r.handleWSFrame(frame)
	}
}

func decodeFrame(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var frame map[string]any
	if err := dec.Decode(&frame); err != nil {
		return nil, err
	}
	return frame, nil
}

func (r *aiRuntime) writeJSON(conn *websocket.Conn, payload any) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return conn.WriteJSON(payload)
}

func (r *aiRuntime) handleWSFrame(frame map[string]any) {
	headers := asMap(frame["headers"])
	reqID := getStr(headers, "req_id")
	if reqID != "" && r.deliverResponse(reqID, frame) {
		return
	}
	cmd := getStr(frame, "cmd")
	switch cmd {
	case "aibot_msg_callback", "aibot_event_callback":
		body := asMap(frame["body"])
		r.handleInboundFrame(body, reqID)
	default:
		if ec := getInt64(frame, "errcode"); ec != 0 {
			r.logf("warn", "server response errcode=%d errmsg=%s", ec, getStr(frame, "errmsg"))
		}
	}
}

func (r *aiRuntime) deliverResponse(reqID string, frame map[string]any) bool {
	r.waiterMu.Lock()
	ch, ok := r.waiters[reqID]
	r.waiterMu.Unlock()
	if !ok {
		return false
	}
	select {
	case ch <- frame:
	default:
	}
	return true
}

const (
	busyErrcode       = 6000
	maxBusyRetries    = 3
	busyRetryBaseWait = 100 * time.Millisecond
)

var busyRetryWait = busyRetryBaseWait

func (r *aiRuntime) sendCommandWithID(conn *websocket.Conn, reqID, cmd string, body any, timeout time.Duration) (map[string]any, error) {
	if conn == nil {
		return nil, errors.New("websocket is not connected")
	}
	payload := map[string]any{
		"cmd":     cmd,
		"headers": map[string]any{"req_id": reqID},
	}
	if body != nil {
		payload["body"] = body
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var lastErr error
	for attempt := 0; attempt <= maxBusyRetries; attempt++ {
		ch := make(chan map[string]any, 1)
		r.waiterMu.Lock()
		r.waiters[reqID] = ch
		r.waiterMu.Unlock()
		if err := r.writeJSON(conn, payload); err != nil {
			r.removeWaiter(reqID, ch)
			return nil, fmt.Errorf("send %s failed", cmd)
		}
		select {
		case resp := <-ch:
			r.removeWaiter(reqID, ch)
			if resp == nil {
				return nil, fmt.Errorf("%s: empty response", cmd)
			}
			ec := getInt64(resp, "errcode")
			if ec == 0 {
				return resp, nil
			}
			lastErr = fmt.Errorf("%s failed: errcode=%d errmsg=%s", cmd, ec, getStr(resp, "errmsg"))
			if ec != busyErrcode || attempt == maxBusyRetries {
				return nil, lastErr
			}
			wait := busyRetryWait
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-deadline.C:
				timer.Stop()
				return nil, fmt.Errorf("%s: response timeout", cmd)
			}
			continue
		case <-deadline.C:
			r.removeWaiter(reqID, ch)
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, fmt.Errorf("%s: response timeout", cmd)
		}
	}
	return nil, lastErr
}

func (r *aiRuntime) removeWaiter(reqID string, ch chan map[string]any) {
	r.waiterMu.Lock()
	if cur, ok := r.waiters[reqID]; ok && cur == ch {
		delete(r.waiters, reqID)
	}
	r.waiterMu.Unlock()
}

func (r *aiRuntime) heartbeatLoop(ctx context.Context, conn *websocket.Conn) {
	interval := time.Duration(r.cfg.heartbeatInterval()) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := r.sendCommandWithID(conn, newReqID(), "ping", nil, 10*time.Second); err != nil {
				if ctx.Err() == nil {
					r.logf("warn", "heartbeat failed: %v", err)
					_ = conn.Close()
				}
				return
			}
		}
	}
}

func pendingKey(messageType, userID, groupID string) string {
	if strings.EqualFold(messageType, "group") && strings.TrimSpace(groupID) != "" {
		return "g:" + strings.TrimSpace(groupID)
	}
	return "u:" + strings.TrimSpace(userID)
}

func (r *aiRuntime) handleInboundFrame(body map[string]any, reqID string) {
	ev := convertAIEvent(body, r.cfg.Name.String(), r.cfg.BotName.String(), time.Now())
	if ev == nil {
		return
	}
	if r.cfg.DownloadInboundMedia {
		r.attachInboundMedia(ev)
	}
	if reqID != "" {
		streamID := pendingKey(ev.MessageType, ev.UserID, ev.GroupID) + "_" + randAlnum(10)
		r.storePending(pendingKey(ev.MessageType, ev.UserID, ev.GroupID), reqID, streamID)
	}
	r.adapter.emitEvent(*ev)
}

func (r *aiRuntime) storePending(key, reqID, streamID string) {
	now := time.Now()
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	for k, p := range r.pending {
		if now.After(p.Expires) {
			delete(r.pending, k)
		}
	}
	if len(r.pending) > 1024 {
		r.pending = map[string]pendingReply{}
	}
	r.pending[key] = pendingReply{ReqID: reqID, StreamID: streamID, Expires: now.Add(pendingTTL)}
}

func (r *aiRuntime) takePending(key string) (pendingReply, bool) {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	p, ok := r.pending[key]
	if !ok {
		return pendingReply{}, false
	}
	if time.Now().After(p.Expires) {
		delete(r.pending, key)
		return pendingReply{}, false
	}
	delete(r.pending, key)
	return p, true
}

func (r *aiRuntime) pendingCount() int {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	return len(r.pending)
}

func newReqID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("req-%d-%d", time.Now().UnixNano(), reqSeq.Add(1))
}

func randAlnum(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	out := make([]byte, n)
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		s := fmt.Sprintf("%d", time.Now().UnixNano())
		for i := range out {
			out[i] = s[(i+len(s))%len(s)]
		}
		return string(out)
	}
	for i := range out {
		out[i] = letters[int(buf[i])%len(letters)]
	}
	return string(out)
}

// ---- webhook callback mode ----

func (r *aiRuntime) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	switch req.Method {
	case http.MethodGet:
		r.handleWebhookVerify(w, req)
	case http.MethodPost:
		r.handleWebhookCallback(w, req)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (r *aiRuntime) handleWebhookVerify(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	sig := strings.TrimSpace(q.Get("msg_signature"))
	ts := strings.TrimSpace(q.Get("timestamp"))
	nonce := strings.TrimSpace(q.Get("nonce"))
	echo := q.Get("echostr")
	if sig == "" || ts == "" || nonce == "" || echo == "" {
		http.Error(w, "missing parameters", http.StatusBadRequest)
		return
	}
	plain, err := decryptAIEnvelope(echo, r.cfg.Token.String(), ts, nonce, sig, r.key)
	if err != nil {
		http.Error(w, "verify fail", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(plain)
}

func (r *aiRuntime) handleWebhookCallback(w http.ResponseWriter, req *http.Request) {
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
	env, err := decodeFrame(body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	enc := getStr(env, "encrypt", "Encrypt")
	if enc == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	plain, err := decryptAIEnvelope(enc, r.cfg.Token.String(), ts, nonce, sig, r.key)
	if err != nil {
		http.Error(w, "decrypt fail", http.StatusForbidden)
		return
	}
	payload, err := decodeFrame(plain)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !r.isDuplicate(payload) {
		r.handleInboundFrame(payload, "")
	}
	if replyText := strings.TrimSpace(r.cfg.PassiveReplyText.String()); replyText != "" {
		if r.writeWebhookPassiveReply(w, payload, replyText) {
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "success")
}

func (r *aiRuntime) isDuplicate(body map[string]any) bool {
	key := strings.TrimSpace(getStr(body, "msgid"))
	if key == "" {
		b, _ := json.Marshal(body)
		h := sha1.Sum(b)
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
		return nil, errors.New("wecom_ai_bot: message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("wecom_ai_bot: bad message: %w", err)
		}
		return &Message{
			Segments: []Segment{{Type: "text", Data: map[string]string{"text": s}}},
			Raw:      s,
		}, nil
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("wecom_ai_bot: bad message: %w", err)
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

func extractOutbound(m *Message) (string, []Segment, error) {
	var text strings.Builder
	var images []Segment
	for _, seg := range m.Segments {
		switch seg.Type {
		case "text":
			text.WriteString(seg.Data["text"])
		case "at":
			mention := firstNonEmptyStr(seg.Data["name"], seg.Data["qq"], seg.Data["user_id"])
			if mention != "" {
				text.WriteString("@" + mention + " ")
			}
		case "reply":
			// Not supported by the AI Bot outbound protocol.
		case "image", "voice", "file", "video":
			images = append(images, seg)
		default:
			return "", nil, fmt.Errorf("wecom_ai_bot: unsupported segment type %q", seg.Type)
		}
	}
	out := text.String()
	if out == "" && len(images) == 0 {
		return "", nil, errors.New("wecom_ai_bot: message has no sendable segments")
	}
	return out, images, nil
}

func firstNonEmptyStr(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func splitUTF8Chunks(text string, maxBytes int) []string {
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
			name = "image"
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
	resp, err := (&http.Client{Timeout: aiHTTPTimeout}).Get(ref)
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

func (r *aiRuntime) respondViaWS(p pendingReply, text string, images []Segment) error {
	conn := r.currentConn()
	if conn == nil {
		return errors.New("websocket is not connected")
	}
	stream := map[string]any{
		"id":     p.StreamID,
		"finish": true,
	}
	if text != "" {
		stream["content"] = text
	}
	if len(images) > 0 {
		items := make([]any, 0, len(images))
		for _, seg := range images {
			if seg.Type != "image" {
				return fmt.Errorf("wecom_ai_bot: %s is not supported by long-connection stream replies", seg.Type)
			}
			data, _, err := resolveSegmentMedia(seg)
			if err != nil {
				return fmt.Errorf("wecom_ai_bot: image: %w", err)
			}
			sum := md5.Sum(data)
			items = append(items, map[string]any{
				"msgtype": "image",
				"image": map[string]any{
					"base64": base64.StdEncoding.EncodeToString(data),
					"md5":    hex.EncodeToString(sum[:]),
				},
			})
		}
		stream["msg_item"] = items
	}
	body := map[string]any{
		"msgtype": "stream",
		"stream":  stream,
	}
	_, err := r.sendCommandWithID(conn, p.ReqID, "aibot_respond_msg", body, 10*time.Second)
	return err
}

func (r *aiRuntime) webhookPost(payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, r.cfg.MsgPushWebhookURL.String(), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("wecom_ai_bot webhook request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("wecom_ai_bot webhook HTTP %d", resp.StatusCode)
	}
	if len(bytes.TrimSpace(respBody)) > 0 {
		var result map[string]any
		if err := json.Unmarshal(respBody, &result); err == nil {
			if ec := getInt64(result, "errcode"); ec != 0 {
				return fmt.Errorf("wecom_ai_bot webhook error: errcode=%d errmsg=%s", ec, getStr(result, "errmsg"))
			}
		}
	}
	return nil
}

func (r *aiRuntime) sendViaWebhook(text string, images []Segment) error {
	if strings.TrimSpace(r.cfg.MsgPushWebhookURL.String()) == "" {
		return errors.New("wecom_ai_bot: msg_push_webhook_url is not configured")
	}
	for _, chunk := range splitUTF8Chunks(text, markdownChunkSize) {
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		if err := r.webhookPost(map[string]any{
			"msgtype":     "markdown_v2",
			"markdown_v2": map[string]any{"content": chunk},
		}); err != nil {
			return err
		}
	}
	for _, seg := range images {
		data, filename, err := resolveSegmentMedia(seg)
		if err != nil {
			return fmt.Errorf("wecom_ai_bot: %s: %w", seg.Type, err)
		}
		sum := md5.Sum(data)
		switch seg.Type {
		case "image":
			if err := r.webhookPost(map[string]any{
				"msgtype": "image",
				"image": map[string]any{
					"base64": base64.StdEncoding.EncodeToString(data),
					"md5":    hex.EncodeToString(sum[:]),
				},
			}); err != nil {
				return err
			}
		case "voice":
			if err := r.webhookPost(map[string]any{
				"msgtype": "voice",
				"voice": map[string]any{
					"base64": base64.StdEncoding.EncodeToString(data),
					"md5":    hex.EncodeToString(sum[:]),
				},
			}); err != nil {
				return err
			}
		case "file", "video":
			mediaID, err := r.webhookUploadMedia(seg.Type, filename, data)
			if err != nil {
				return err
			}
			body := map[string]any{"media_id": mediaID}
			if seg.Type == "video" {
				if title := strings.TrimSpace(seg.Data["title"]); title != "" {
					body["title"] = title
				}
				if desc := strings.TrimSpace(seg.Data["description"]); desc != "" {
					body["description"] = desc
				}
			}
			if err := r.webhookPost(map[string]any{
				"msgtype": seg.Type,
				seg.Type:  body,
			}); err != nil {
				return err
			}
		default:
			return fmt.Errorf("wecom_ai_bot: unsupported media segment %q", seg.Type)
		}
	}
	return nil
}

func (r *aiRuntime) send(target MessageTarget, m *Message) (*SentMessage, error) {
	text, images, err := extractOutbound(m)
	if err != nil {
		return nil, err
	}
	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	if targetType == "" {
		if strings.TrimSpace(target.GroupID) != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	if targetType != "private" && targetType != "group" {
		return nil, fmt.Errorf("wecom_ai_bot: unsupported target type %q", target.Type)
	}
	key := pendingKey(targetType, target.UserID, target.GroupID)
	var lastErr error
	if !r.cfg.OnlyUseWebhookURL {
		if p, ok := r.takePending(key); ok {
			if err := r.respondViaWS(p, text, images); err == nil {
				return &SentMessage{MessageID: p.StreamID}, nil
			} else {
				lastErr = err
				r.logf("warn", "long-connection reply failed, falling back: %v", err)
			}
		}
	}
	if strings.TrimSpace(r.cfg.MsgPushWebhookURL.String()) != "" {
		if err := r.sendViaWebhook(text, images); err != nil {
			return nil, err
		}
		return &SentMessage{MessageID: fmt.Sprintf("wecomai-%d", time.Now().UnixNano())}, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	if !r.isOnline() {
		return nil, fmt.Errorf("wecom_ai_bot: instance %s is not online", r.cfg.Name)
	}
	return nil, errors.New("wecom_ai_bot: no pending callback context for target and msg_push_webhook_url is not configured")
}

// ---- plugin adapter ----

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*aiRuntime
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
		return errors.New("wecom_ai_bot: adapter already started")
	}
	a.mu.Unlock()

	built := make([]*aiRuntime, 0, len(instances))
	for _, cfg := range instances {
		rt, err := newAIRuntime(cfg, a)
		if err != nil {
			return err
		}
		built = append(built, rt)
	}
	a.queue.clear()
	startedRts := make([]*aiRuntime, 0, len(built))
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
	rts := append([]*aiRuntime(nil), a.instances...)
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
	rts := append([]*aiRuntime(nil), a.instances...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(rts))
	for _, rt := range rts {
		nick := rt.cfg.BotName.String()
		if nick == "" {
			nick = rt.cfg.Name.String()
		}
		out = append(out, InstanceInfo{
			Name:     rt.cfg.Name.String(),
			BotID:    rt.cfg.Name.String(),
			Nickname: nick,
			Protocol: "wecom_ai_bot",
			Online:   rt.isOnline(),
		})
	}
	return out
}

func (a *pluginAdapter) runtimeForBot(botID string) (*aiRuntime, error) {
	a.mu.Lock()
	rts := append([]*aiRuntime(nil), a.instances...)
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
		return nil, errors.New("wecom_ai_bot: adapter not started")
	}
	if botID == "" {
		return nil, errors.New("wecom_ai_bot: bot_id is required")
	}
	return nil, fmt.Errorf("wecom_ai_bot: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("wecom_ai_bot: bad send payload: %w", err)
	}
	m, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, err
	}
	if m == nil || len(m.Segments) == 0 {
		return nil, errors.New("wecom_ai_bot: message is required")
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
		return nil, fmt.Errorf("wecom_ai_bot: bad api payload: %w", err)
	}
	rt, err := a.runtimeForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "get_status":
		status := map[string]any{
			"ok":              true,
			"name":            rt.cfg.Name.String(),
			"bot_id":          rt.cfg.Name.String(),
			"protocol":        "wecom_ai_bot",
			"mode":            rt.cfg.ConnectionMode.String(),
			"online":          rt.isOnline(),
			"pending_count":   rt.pendingCount(),
			"webhook_url_set": strings.TrimSpace(rt.cfg.MsgPushWebhookURL.String()) != "",
		}
		if rt.cfg.ConnectionMode.String() == "webhook" {
			status["port"] = rt.cfg.port()
			status["webhook_path"] = rt.cfg.webhookPath()
		}
		return status, nil
	case "get_login_info":
		nick := rt.cfg.BotName.String()
		if nick == "" {
			nick = rt.cfg.Name.String()
		}
		return map[string]any{
			"ok":       true,
			"user_id":  rt.cfg.Name.String(),
			"nickname": nick,
			"bot_id":   rt.cfg.Name.String(),
			"online":   rt.isOnline(),
			"mode":     rt.cfg.ConnectionMode.String(),
		}, nil
	default:
		return nil, fmt.Errorf("wecom_ai_bot: unsupported api action %q", req.Action)
	}
}
