package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxAPIResponse = 8 << 20
	maxMediaBytes  = 20 << 20
	dedupTTL       = 2 * time.Minute
	sessionTimeout = -14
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

type weixinRuntime struct {
	cfg     InstanceConfig
	adapter *pluginAdapter
	client  *http.Client

	mu      sync.Mutex
	online  bool
	started bool
	cancel  context.CancelFunc
	done    chan struct{}

	syncMu  sync.Mutex
	syncBuf string

	ctxMu    sync.Mutex
	contexts map[string]string

	dedupMu sync.Mutex
	seen    map[string]time.Time

	loginMu sync.Mutex
	login   loginFlowState

	ticketMu      sync.Mutex
	typingTickets map[string]string
}

func newWeixinRuntime(cfg InstanceConfig, adapter *pluginAdapter) *weixinRuntime {
	contexts := map[string]string{}
	for k, v := range cfg.ContextTokens {
		contexts[k] = v
	}
	syncBuf := cfg.SyncBuf.String()
	if path := strings.TrimSpace(cfg.StateFile.String()); path != "" {
		if st, err := loadPersistedState(path); err == nil {
			if strings.TrimSpace(st.SyncBuf) != "" {
				syncBuf = st.SyncBuf
			}
			for k, v := range st.ContextTokens {
				contexts[k] = v
			}
		}
	}
	return &weixinRuntime{
		cfg:           cfg,
		adapter:       adapter,
		syncBuf:       syncBuf,
		contexts:      contexts,
		seen:          map[string]time.Time{},
		typingTickets: map[string]string{},
	}
}

func (r *weixinRuntime) logf(level, format string, args ...any) {
	msg := fmt.Sprintf("weixin_oc [%s]", r.cfg.Name)
	if level != "" {
		msg += " " + level
	}
	msg += ": " + fmt.Sprintf(format, args...)
	r.adapter.emitLog(msg)
}

func (r *weixinRuntime) httpClient() *http.Client {
	if r.client != nil {
		return r.client
	}
	return &http.Client{}
}

func (r *weixinRuntime) isOnline() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.online
}

func (r *weixinRuntime) start() error {
	r.mu.Lock()
	if r.started {
		r.mu.Unlock()
		return fmt.Errorf("weixin_oc: instance %s already started", r.cfg.Name)
	}
	r.started = true
	r.online = true
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.cancel = cancel
	r.done = done
	r.mu.Unlock()

	nick := r.cfg.AccountID.String()
	if nick == "" {
		nick = r.cfg.Name.String()
	}
	if strings.TrimSpace(r.cfg.StateFile.String()) != "" {
		r.persistState()
	}
	r.adapter.emitBotConnected(r.cfg.Name.String(), nick)
	r.logf("info", "polling started")
	go r.runLoop(ctx, done)
	return nil
}

func (r *weixinRuntime) stop(reason string) {
	r.mu.Lock()
	wasOnline := r.online
	r.online = false
	r.started = false
	cancel := r.cancel
	r.cancel = nil
	done := r.done
	r.done = nil
	r.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			r.logf("warn", "stop timed out waiting for poll loop")
		}
	}
	if wasOnline {
		r.adapter.emitBotDisconnected(r.cfg.Name.String(), reason)
	}
}

func (r *weixinRuntime) markOffline(reason string) {
	r.mu.Lock()
	if !r.online {
		r.mu.Unlock()
		return
	}
	r.online = false
	r.mu.Unlock()
	r.adapter.emitBotDisconnected(r.cfg.Name.String(), reason)
}

func (r *weixinRuntime) runLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	initial := time.Duration(r.cfg.reconnectSeconds()) * time.Second
	if initial <= 0 {
		initial = 3 * time.Second
	}
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := r.pollOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			backoff = time.Second
			continue
		}
		r.logf("error", "%v", err)
		if !r.cfg.reconnectEnabled() {
			r.markOffline("poll loop stopped")
			return
		}
		if backoff > initial && initial >= time.Second {
			backoff = initial
		}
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

func (r *weixinRuntime) currentSyncBuf() string {
	r.syncMu.Lock()
	defer r.syncMu.Unlock()
	return r.syncBuf
}

func (r *weixinRuntime) setSyncBuf(v string) {
	r.syncMu.Lock()
	changed := r.syncBuf != v
	r.syncBuf = v
	r.syncMu.Unlock()
	if changed {
		r.persistState()
	}
}

func (r *weixinRuntime) setContextToken(userID, token string) {
	userID = strings.TrimSpace(userID)
	token = strings.TrimSpace(token)
	if userID == "" || token == "" {
		return
	}
	r.ctxMu.Lock()
	changed := r.contexts[userID] != token
	r.contexts[userID] = token
	if !changed {
		// Still persist once when the state file does not exist yet.
	}
	r.ctxMu.Unlock()
	if changed {
		r.persistState()
	}
}

func (r *weixinRuntime) getContextToken(userID string) string {
	r.ctxMu.Lock()
	defer r.ctxMu.Unlock()
	return r.contexts[userID]
}

func (r *weixinRuntime) clearContextTokens() {
	r.ctxMu.Lock()
	had := len(r.contexts) > 0
	r.contexts = map[string]string{}
	r.ctxMu.Unlock()
	if had {
		r.persistState()
	}
}

func (r *weixinRuntime) contextTokenCount() int {
	r.ctxMu.Lock()
	defer r.ctxMu.Unlock()
	return len(r.contexts)
}

func isSuccessPayload(payload map[string]any) bool {
	return getInt64(payload, "ret") == 0 && getInt64(payload, "errcode") == 0
}

func (r *weixinRuntime) requestJSON(ctx context.Context, method, endpoint string, params url.Values, payload any, tokenRequired bool, timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		timeout = time.Duration(r.cfg.apiTimeoutMS()) * time.Millisecond
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	endpointURL := strings.TrimRight(r.cfg.BaseURL.String(), "/") + "/" + strings.TrimLeft(endpoint, "/")
	if len(params) > 0 {
		endpointURL += "?" + params.Encode()
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, endpointURL, body)
	if err != nil {
		return nil, err
	}
	for k, v := range buildIlinkHeaders(r.cfg.Token.String(), tokenRequired) {
		req.Header.Set(k, v)
	}
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("weixin_oc: %s %s request failed: %w", method, endpoint, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return nil, fmt.Errorf("weixin_oc: %s %s read failed", method, endpoint)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("weixin_oc: %s %s failed: HTTP %d", method, endpoint, resp.StatusCode)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("weixin_oc: %s %s returned invalid JSON", method, endpoint)
	}
	return out, nil
}

func (r *weixinRuntime) pollOnce(ctx context.Context) error {
	payload := map[string]any{
		"base_info":       ilinkBaseInfo(),
		"get_updates_buf": r.currentSyncBuf(),
	}
	timeout := time.Duration(r.cfg.longPollMS())*time.Millisecond + 5*time.Second
	data, err := r.requestJSON(ctx, http.MethodPost, "ilink/bot/getupdates", nil, payload, true, timeout)
	if err != nil {
		return err
	}
	if !isSuccessPayload(data) {
		ret := getInt64(data, "ret")
		errcode := getInt64(data, "errcode")
		errmsg := getStr(data, "errmsg")
		if errcode == sessionTimeout {
			r.clearContextTokens()
			r.logf("warn", "session timed out (errcode=-14); context tokens cleared")
		}
		return fmt.Errorf("weixin_oc: getupdates error: ret=%d errcode=%d errmsg=%s", ret, errcode, errmsg)
	}
	if buf := strings.TrimSpace(getStr(data, "get_updates_buf")); buf != "" {
		r.setSyncBuf(buf)
	}
	msgs, _ := data["msgs"].([]any)
	for _, raw := range msgs {
		if ctx.Err() != nil {
			return nil
		}
		r.handleInbound(ctx, asMap(raw))
	}
	return nil
}

func (r *weixinRuntime) handleInbound(ctx context.Context, msg map[string]any) {
	fromUser := strings.TrimSpace(getStr(msg, "from_user_id"))
	if fromUser == "" {
		return
	}
	ctxToken := strings.TrimSpace(getStr(msg, "context_token"))
	if ctxToken != "" {
		r.setContextToken(fromUser, ctxToken)
		if gid := strings.TrimSpace(getStr(msg, "group_id", "chat_id", "room_id")); gid != "" {
			r.setContextToken(gid, ctxToken)
		}
	}
	if r.cfg.AccountID != "" && fromUser == r.cfg.AccountID.String() {
		return
	}
	mid := strings.TrimSpace(getStr(msg, "message_id", "msg_id"))
	if mid != "" {
		now := time.Now()
		r.dedupMu.Lock()
		if len(r.seen) > 2048 {
			for k, t := range r.seen {
				if now.Sub(t) > dedupTTL {
					delete(r.seen, k)
				}
			}
		}
		if t, ok := r.seen[mid]; ok && now.Sub(t) <= dedupTTL {
			r.dedupMu.Unlock()
			return
		}
		r.seen[mid] = now
		r.dedupMu.Unlock()
	}
	ev := convertWeixinOCEvent(r.cfg, msg, time.Now())
	if ev == nil {
		return
	}
	if r.cfg.DownloadInboundMedia {
		r.attachInboundMedia(ctx, ev)
	}
	r.adapter.emitEvent(*ev)
}

func fetchURLBytes(ref string) ([]byte, string, error) {
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Get(ref)
	if err != nil {
		return nil, "", fmt.Errorf("fetch media: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("fetch media: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read media: %w", err)
	}
	if len(data) > maxMediaBytes {
		return nil, "", errors.New("media too large")
	}
	name := "media"
	if u, err := url.Parse(ref); err == nil {
		if base := path.Base(u.Path); base != "" && base != "/" && base != "." {
			name = base
		}
	}
	return data, name, nil
}

// ---- outbound ----

func parseOutgoingMessage(raw json.RawMessage) (*Message, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("weixin_oc: message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("weixin_oc: bad message: %w", err)
		}
		return &Message{
			Segments: []Segment{{Type: "text", Data: map[string]string{"text": s}}},
			Raw:      s,
		}, nil
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("weixin_oc: bad message: %w", err)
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

func (r *weixinRuntime) prepareMediaItem(ctx context.Context, userID string, seg Segment, uploadType, itemType int) (map[string]any, error) {
	data, filename, err := resolveSegmentMedia(seg)
	if err != nil {
		return nil, fmt.Errorf("weixin_oc: media: %w", err)
	}
	if filename == "" || filename == "media.bin" || filename == "media" {
		switch itemType {
		case 2:
			filename = "image.png"
		case 5:
			filename = "video.mp4"
		default:
			filename = "file.bin"
		}
	}
	rawSize := len(data)
	rawMD5 := md5.Sum(data)
	fileKey := randomHex(16)
	aesKeyHex := randomHex(16)
	pad := 16 - (rawSize % 16)
	if pad == 0 {
		pad = 16
	}
	ciphertextSize := rawSize + pad
	payload := map[string]any{
		"filekey":       fileKey,
		"media_type":    uploadType,
		"to_user_id":    userID,
		"rawsize":       rawSize,
		"rawfilemd5":    hex.EncodeToString(rawMD5[:]),
		"filesize":      ciphertextSize,
		"no_need_thumb": true,
		"aeskey":        aesKeyHex,
		"base_info":     ilinkBaseInfo(),
	}
	apiTimeout := time.Duration(r.cfg.apiTimeoutMS()) * time.Millisecond
	resp, err := r.requestJSON(ctx, http.MethodPost, "ilink/bot/getuploadurl", nil, payload, true, apiTimeout)
	if err != nil {
		return nil, err
	}
	if !isSuccessPayload(resp) {
		return nil, fmt.Errorf("weixin_oc: getuploadurl error: ret=%d errcode=%d errmsg=%s", getInt64(resp, "ret"), getInt64(resp, "errcode"), getStr(resp, "errmsg"))
	}
	uploadParam := strings.TrimSpace(getStr(resp, "upload_param"))
	uploadFullURL := strings.TrimSpace(getStr(resp, "upload_full_url"))
	if uploadParam == "" && uploadFullURL == "" {
		return nil, errors.New("weixin_oc: getuploadurl returned no upload URL")
	}
	aesKeyRaw, err := hex.DecodeString(aesKeyHex)
	if err != nil {
		return nil, errors.New("weixin_oc: failed to derive media AES key")
	}
	encrypted, err := aesECBEncrypt(aesKeyRaw, data)
	if err != nil {
		return nil, fmt.Errorf("weixin_oc: encrypt media: %w", err)
	}
	uploadURL := uploadFullURL
	if uploadURL == "" {
		uploadURL = buildCDNUploadURL(r.cfg.CDNBaseURL.String(), uploadParam, fileKey)
	}
	uploadCtx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()
	uploadReq, err := http.NewRequestWithContext(uploadCtx, http.MethodPost, uploadURL, bytes.NewReader(encrypted))
	if err != nil {
		return nil, err
	}
	uploadReq.Header.Set("Content-Type", "application/octet-stream")
	uploadResp, err := r.httpClient().Do(uploadReq)
	if err != nil {
		return nil, fmt.Errorf("weixin_oc: upload media failed: %w", err)
	}
	defer uploadResp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(uploadResp.Body, 64<<10))
	if uploadResp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("weixin_oc: upload media failed: HTTP %d", uploadResp.StatusCode)
	}
	downloadParam := strings.TrimSpace(uploadResp.Header.Get("x-encrypted-param"))
	if downloadParam == "" {
		return nil, errors.New("weixin_oc: upload media failed: missing x-encrypted-param")
	}
	mediaPayload := map[string]any{
		"encrypt_query_param": downloadParam,
		"aes_key":             base64.StdEncoding.EncodeToString([]byte(aesKeyHex)),
		"encrypt_type":        1,
	}
	switch itemType {
	case 2:
		return map[string]any{
			"type": 2,
			"image_item": map[string]any{
				"media":    mediaPayload,
				"mid_size": ciphertextSize,
			},
		}, nil
	case 5:
		return map[string]any{
			"type": 5,
			"video_item": map[string]any{
				"media":      mediaPayload,
				"video_size": ciphertextSize,
			},
		}, nil
	default:
		return map[string]any{
			"type": 4,
			"file_item": map[string]any{
				"media":     mediaPayload,
				"file_name": filename,
				"len":       strconv.Itoa(rawSize),
			},
		}, nil
	}
}

func (r *weixinRuntime) sendItems(ctx context.Context, targetID string, items []any, ref map[string]any) (*SentMessage, error) {
	contextToken := r.getContextToken(targetID)
	if contextToken == "" {
		return nil, fmt.Errorf("weixin_oc: context token missing for %s; wait for an inbound message to refresh context_token", targetID)
	}
	msg := map[string]any{
		"from_user_id":  "",
		"to_user_id":    targetID,
		"client_id":     randomHex(16),
		"message_type":  2,
		"message_state": 2,
		"context_token": contextToken,
		"item_list":     items,
	}
	if len(ref) > 0 {
		msg["ref_msg"] = ref
	}
	payload := map[string]any{
		"base_info": ilinkBaseInfo(),
		"msg":       msg,
	}
	timeout := time.Duration(r.cfg.apiTimeoutMS()) * time.Millisecond
	resp, err := r.requestJSON(ctx, http.MethodPost, "ilink/bot/sendmessage", nil, payload, true, timeout)
	if err != nil {
		return nil, err
	}
	if !isSuccessPayload(resp) {
		return nil, fmt.Errorf("weixin_oc: sendmessage failed: ret=%d errcode=%d errmsg=%s", getInt64(resp, "ret"), getInt64(resp, "errcode"), getStr(resp, "errmsg"))
	}
	messageID := strings.TrimSpace(getStr(resp, "message_id", "msg_id"))
	if messageID == "" {
		return nil, errors.New("weixin_oc: sendmessage returned success without message_id")
	}
	return &SentMessage{MessageID: messageID}, nil
}

func (r *weixinRuntime) send(target MessageTarget, m *Message) (*SentMessage, error) {
	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	if targetType == "" {
		if strings.TrimSpace(target.GroupID) != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	if targetType != "group" && targetType != "private" {
		return nil, fmt.Errorf("weixin_oc: unsupported target type %q", target.Type)
	}
	targetID := strings.TrimSpace(target.UserID)
	if targetType == "group" {
		targetID = strings.TrimSpace(target.GroupID)
		if targetID == "" {
			return nil, errors.New("weixin_oc: target.group_id is required")
		}
	} else if targetID == "" {
		return nil, errors.New("weixin_oc: target.user_id is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	items := make([]any, 0, len(m.Segments))
	var ref map[string]any
	var textBuf strings.Builder
	flushText := func() {
		if textBuf.Len() > 0 {
			items = append(items, map[string]any{
				"type":      1,
				"text_item": map[string]any{"text": textBuf.String()},
			})
			textBuf.Reset()
		}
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
			// Quoted replies are sent best-effort as msg.ref_msg; the protocol
			// support depends on the iLink server version.
			refID := strings.TrimSpace(firstNonEmptyStr(seg.Data["id"], seg.Data["message_id"], seg.Data["seq"]))
			if refID != "" {
				ref = map[string]any{"message_id": refID}
				if text := strings.TrimSpace(seg.Data["text"]); text != "" {
					ref["message_item"] = map[string]any{
						"message_id": refID,
						"type":       1,
						"text_item":  map[string]any{"text": text},
					}
				}
			}
		case "image", "file", "video":
			flushText()
			uploadType, itemType := 1, 2
			if seg.Type == "video" {
				uploadType, itemType = 2, 5
			} else if seg.Type == "file" {
				uploadType, itemType = 3, 4
			}
			item, err := r.prepareMediaItem(ctx, targetID, seg, uploadType, itemType)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		default:
			return nil, fmt.Errorf("weixin_oc: unsupported segment type %q", seg.Type)
		}
	}
	flushText()
	if len(items) == 0 {
		return nil, errors.New("weixin_oc: message has no sendable segments")
	}
	return r.sendItems(ctx, targetID, items, ref)
}

// ---- plugin adapter ----

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*weixinRuntime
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
	cfgs, err := parseConfigPayload(string(payload))
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.started && !a.stopped {
		a.mu.Unlock()
		return errors.New("weixin_oc: adapter already started")
	}
	a.mu.Unlock()

	rts := make([]*weixinRuntime, 0, len(cfgs))
	for _, cfg := range cfgs {
		rts = append(rts, newWeixinRuntime(cfg, a))
	}
	a.queue.clear()
	startedRts := make([]*weixinRuntime, 0, len(rts))
	for _, rt := range rts {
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
	a.instances = rts
	a.started = true
	a.stopped = false
	a.mu.Unlock()
	return nil
}

func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	a.stopped = true
	a.started = false
	rts := append([]*weixinRuntime(nil), a.instances...)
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
	rts := append([]*weixinRuntime(nil), a.instances...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(rts))
	for _, rt := range rts {
		nick := rt.cfg.AccountID.String()
		if nick == "" {
			nick = rt.cfg.Name.String()
		}
		out = append(out, InstanceInfo{
			Name:     rt.cfg.Name.String(),
			BotID:    rt.cfg.Name.String(),
			Nickname: nick,
			Protocol: "weixin_oc",
			Online:   rt.isOnline(),
		})
	}
	return out
}

func (a *pluginAdapter) runtimeForBot(botID string) (*weixinRuntime, error) {
	a.mu.Lock()
	rts := append([]*weixinRuntime(nil), a.instances...)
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
		return nil, errors.New("weixin_oc: adapter not started")
	}
	if botID == "" {
		return nil, errors.New("weixin_oc: bot_id is required")
	}
	return nil, fmt.Errorf("weixin_oc: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("weixin_oc: bad send payload: %w", err)
	}
	m, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, err
	}
	if m == nil || len(m.Segments) == 0 {
		return nil, errors.New("weixin_oc: message is required")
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
		return nil, fmt.Errorf("weixin_oc: bad api payload: %w", err)
	}
	rt, err := a.runtimeForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "get_status", "get_stats":
		return map[string]any{
			"ok":                   true,
			"name":                 rt.cfg.Name.String(),
			"bot_id":               rt.cfg.Name.String(),
			"protocol":             "weixin_oc",
			"online":               rt.isOnline(),
			"base_url":             rt.cfg.BaseURL.String(),
			"account_id":           rt.cfg.AccountID.String(),
			"sync_buf_set":         rt.currentSyncBuf() != "",
			"context_token_count":  rt.contextTokenCount(),
			"api_timeout_ms":       rt.cfg.apiTimeoutMS(),
			"long_poll_timeout_ms": rt.cfg.longPollMS(),
			"state_file_set":       strings.TrimSpace(rt.cfg.StateFile.String()) != "",
			"login_state":          rt.loginSnapshot()["state"],
			"media_dir_set":        strings.TrimSpace(rt.cfg.MediaDir.String()) != "",
		}, nil
	case "login_qr_get", "get_bot_qrcode":
		return rt.fetchLoginQRCode(context.Background())
	case "login_qr_poll", "get_qrcode_status":
		params := map[string]any{}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		return rt.pollLoginQRCode(context.Background(), getStr(params, "qrcode"), getStr(params, "verify_code", "code"))
	case "login_state":
		return rt.loginSnapshot(), nil
	case "send_typing", "typing":
		params := map[string]any{}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		userID := strings.TrimSpace(firstNonEmptyStr(getStr(params, "user_id"), getStr(params, "to_user_id")))
		return rt.sendTyping(context.Background(), userID, parseTypingStatus(params["status"]))
	case "get_config":
		params := map[string]any{}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		return rt.getConfig(context.Background(), getStr(params, "user_id", "ilink_user_id"))
	case "download_media":
		params := map[string]any{}
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &params)
		}
		ref := strings.TrimSpace(getStr(params, "url"))
		if ref == "" {
			if enc := strings.TrimSpace(getStr(params, "encrypt_query_param")); enc != "" {
				ref = buildCDNDownloadURL(rt.cfg.CDNBaseURL.String(), enc)
			}
		}
		data, err := rt.downloadInboundMedia(context.Background(), getStr(params, "type"), ref, getStr(params, "aes_key", "aeskey"))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"ok":          true,
			"size":        len(data),
			"mime":        guessMediaMime(getStr(params, "type"), getStr(params, "name"), data),
			"data_base64": base64.StdEncoding.EncodeToString(data),
		}, nil
	case "get_login_info":
		userID := rt.cfg.AccountID.String()
		if userID == "" {
			userID = rt.cfg.Name.String()
		}
		return map[string]any{
			"ok":         true,
			"user_id":    userID,
			"nickname":   userID,
			"bot_id":     rt.cfg.Name.String(),
			"online":     rt.isOnline(),
			"account_id": rt.cfg.AccountID.String(),
		}, nil
	default:
		return nil, fmt.Errorf("weixin_oc: unsupported api action %q", req.Action)
	}
}
