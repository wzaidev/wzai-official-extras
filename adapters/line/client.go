package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type lineProfileEntry struct {
	profile   map[string]any
	expiresAt int64
}

type lineReplyToken struct {
	token     string
	expiresAt int64
}

type lineClient struct {
	cfg        InstanceConfig
	httpClient *http.Client

	onEvent func(EventPayload)
	onLog   func(msg string)

	mu          sync.Mutex
	online      bool
	destination string
	replyTokens map[string]lineReplyToken
	dedup       map[string]int64
	profileMu   sync.Mutex
	profiles    map[string]lineProfileEntry

	ln   net.Listener
	srv  *http.Server
	done chan struct{}

	stopOnce sync.Once
}

func newLineClient(cfg InstanceConfig) *lineClient {
	return &lineClient{
		cfg:         cfg,
		httpClient:  &http.Client{Timeout: 20 * time.Second},
		replyTokens: map[string]lineReplyToken{},
		dedup:       map[string]int64{},
		profiles:    map[string]lineProfileEntry{},
		done:        make(chan struct{}),
	}
}

func (c *lineClient) log(msg string) {
	if c.onLog != nil {
		c.onLog(msg)
	}
}

func (c *lineClient) startListener() error {
	addr := net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("line: listen %s: %w", addr, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(c.cfg.Path, c.handleWebhook)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	c.ln = ln
	c.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	c.mu.Lock()
	c.online = true
	c.mu.Unlock()
	return nil
}

func (c *lineClient) serve() {
	if c.srv == nil || c.ln == nil {
		return
	}
	err := c.srv.Serve(c.ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		select {
		case <-c.done:
		default:
			c.log("line: webhook server error: " + err.Error())
		}
	}
}

func (c *lineClient) stop() {
	c.stopOnce.Do(func() {
		close(c.done)
		c.mu.Lock()
		c.online = false
		srv := c.srv
		c.mu.Unlock()
		if srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		}
	})
}

func (c *lineClient) IsOnline() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online
}

func (c *lineClient) URL() string {
	return fmt.Sprintf("http://%s:%d%s", c.cfg.Host, c.cfg.Port, c.cfg.Path)
}

func verifyLineSignature(secret string, body []byte, signature string) bool {
	if strings.TrimSpace(secret) == "" || strings.TrimSpace(signature) == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(strings.TrimSpace(signature)))
}

func (c *lineClient) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !verifyLineSignature(c.cfg.ChannelSecret, body, r.Header.Get("X-Line-Signature")) {
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	payload, err := parseLineWebhook(body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	now := time.Now().Unix()
	c.mu.Lock()
	if payload.Destination != "" {
		c.destination = payload.Destination
	}
	c.mu.Unlock()
	for _, ev := range payload.Events {
		if ev.WebhookEventID != "" && c.isDuplicate(ev.WebhookEventID, now) {
			continue
		}
		apiEv := convertLineEvent(ev, c.cfg.Name, now)
		if apiEv == nil {
			continue
		}
		if apiEv.UserID != "" && c.cfg.APIBaseURL != "" {
			if nick := c.profileNickname(apiEv.UserID); nick != "" {
				apiEv.Sender.Nickname = nick
			}
		}
		if c.cfg.DownloadMedia && ev.Message != nil && ev.Message.ID != "" {
			c.attachDownloadedMedia(apiEv, ev.Message)
		}
		if ev.ReplyToken != "" && ev.ReplyToken != "0000000000000000000000000000000000000000000000000000000000000000" {
			target := apiEv.GroupID
			if apiEv.MessageType != "group" {
				target = apiEv.UserID
			}
			c.storeReplyToken(c.cfg.Name, target, ev.ReplyToken, now+60)
		}
		if c.onEvent != nil {
			c.onEvent(*apiEv)
		}
	}
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (c *lineClient) isDuplicate(eventID string, now int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, ts := range c.dedup {
		if now-ts > 1800 {
			delete(c.dedup, id)
		}
	}
	if _, ok := c.dedup[eventID]; ok {
		return true
	}
	c.dedup[eventID] = now
	return false
}

func replyKey(botID, target string) string {
	return botID + "\x00" + target
}

func (c *lineClient) storeReplyToken(botID, target, token string, expiresAt int64) {
	if target == "" {
		return
	}
	c.mu.Lock()
	c.replyTokens[replyKey(botID, target)] = lineReplyToken{token: token, expiresAt: expiresAt}
	c.mu.Unlock()
}

func (c *lineClient) consumeReplyToken(botID, target string, now int64) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := replyKey(botID, target)
	rt, ok := c.replyTokens[k]
	if !ok {
		return ""
	}
	delete(c.replyTokens, k)
	if rt.expiresAt > 0 && rt.expiresAt < now {
		return ""
	}
	return rt.token
}

func buildLineMessages(m *Message) []map[string]any {
	var out []map[string]any
	var textBuf strings.Builder
	flushText := func() {
		if textBuf.Len() == 0 {
			return
		}
		text := strings.TrimSpace(textBuf.String())
		textBuf.Reset()
		if text == "" {
			return
		}
		runes := []rune(text)
		for len(runes) > 5000 {
			out = append(out, map[string]any{"type": "text", "text": string(runes[:5000])})
			runes = runes[5000:]
		}
		if len(runes) > 0 {
			out = append(out, map[string]any{"type": "text", "text": string(runes)})
		}
	}
	for _, s := range m.Segments {
		switch s.Type {
		case "text":
			textBuf.WriteString(s.Data["text"])
		case "at":
			name := strings.TrimSpace(s.Data["name"])
			if name == "" {
				name = strings.TrimSpace(s.Data["qq"])
			}
			if name == "" {
				name = strings.TrimSpace(s.Data["user_id"])
			}
			if name != "" {
				textBuf.WriteString("@" + name)
			}
		case "image":
			flushText()
			src := SegmentFile(s)
			if strings.HasPrefix(src, "https://") {
				out = append(out, map[string]any{
					"type":               "image",
					"originalContentUrl": src,
					"previewImageUrl":    src,
				})
			} else {
				textBuf.WriteString("[image]")
				flushText()
			}
		case "reply":
			// LINE replies use replyToken / quote; outbound reply segments have
			// no portable representation in text messages.
		default:
			if s.Type != "" {
				textBuf.WriteString("[" + s.Type + "]")
			}
		}
	}
	flushText()
	return out
}

func (c *lineClient) postJSON(ctx context.Context, path string, payload any) (int, []byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	endpoint := strings.TrimRight(c.cfg.APIBaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.ChannelToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, nil
}

func (c *lineClient) replyOrPush(ctx context.Context, replyToken, targetID string, batch []map[string]any) error {
	if replyToken != "" {
		status, body, err := c.postJSON(ctx, "/v2/bot/message/reply", map[string]any{
			"replyToken": replyToken,
			"messages":   batch,
		})
		if err == nil && status < 400 {
			return nil
		}
		c.log("line: reply failed, falling back to push: " + fmt.Sprintf("status=%d body=%s err=%v", status, strings.TrimSpace(string(body)), err))
	}
	if strings.TrimSpace(targetID) == "" {
		return errors.New("line: missing target id for push")
	}
	status, body, err := c.postJSON(ctx, "/v2/bot/message/push", map[string]any{
		"to":       targetID,
		"messages": batch,
	})
	if err != nil {
		return fmt.Errorf("line: push failed: %w", err)
	}
	if status >= 400 {
		return fmt.Errorf("line: push HTTP %d: %s", status, strings.TrimSpace(string(body)))
	}
	return nil
}

func (c *lineClient) sendMessages(botID, targetID string, replyToken string, messages []map[string]any) (*SentMessage, error) {
	if len(messages) == 0 {
		return nil, errors.New("line: message content is empty")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now().Unix()
	if replyToken == "" {
		replyToken = c.consumeReplyToken(botID, targetID, now)
	}
	lastID := ""
	for start := 0; start < len(messages); start += 5 {
		end := start + 5
		if end > len(messages) {
			end = len(messages)
		}
		batch := messages[start:end]
		rt := ""
		if start == 0 {
			rt = replyToken
		}
		if err := c.replyOrPush(ctx, rt, targetID, batch); err != nil {
			return nil, err
		}
		lastID = fmt.Sprintf("line-%d-%d", time.Now().UnixNano(), start)
	}
	return &SentMessage{MessageID: lastID}, nil
}

func (c *lineClient) getProfile(userID string) (map[string]any, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("line: user_id is required")
	}
	now := time.Now().Unix()
	c.profileMu.Lock()
	if entry, ok := c.profiles[userID]; ok && entry.expiresAt > now {
		if entry.profile != nil {
			out := make(map[string]any, len(entry.profile))
			for k, v := range entry.profile {
				out[k] = v
			}
			c.profileMu.Unlock()
			return out, nil
		}
		c.profileMu.Unlock()
		return nil, errors.New("line: profile unavailable")
	}
	c.profileMu.Unlock()
	base := strings.TrimRight(c.cfg.APIBaseURL, "/")
	if base == "" {
		return nil, errors.New("line: api_base_url is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	endpoint := base + "/v2/bot/profile/" + url.PathEscape(userID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.ChannelToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("line: GET /v2/bot/profile HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var info struct {
		UserID        string `json:"userId"`
		DisplayName   string `json:"displayName"`
		PictureURL    string `json:"pictureUrl"`
		StatusMessage string `json:"statusMessage"`
		Language      string `json:"language"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, err
	}
	if info.UserID == "" {
		info.UserID = userID
	}
	profile := map[string]any{
		"user_id":        info.UserID,
		"nickname":       info.DisplayName,
		"display_name":   info.DisplayName,
		"picture_url":    info.PictureURL,
		"status_message": info.StatusMessage,
		"language":       info.Language,
	}
	ttl := int64(c.cfg.ProfileCacheTTL)
	if ttl <= 0 {
		ttl = 300
	}
	c.profileMu.Lock()
	c.profiles[userID] = lineProfileEntry{profile: profile, expiresAt: now + ttl}
	c.profileMu.Unlock()
	return profile, nil
}

func (c *lineClient) profileNickname(userID string) string {
	profile, err := c.getProfile(userID)
	if err != nil {
		return ""
	}
	if nick, _ := profile["nickname"].(string); nick != "" {
		return nick
	}
	return ""
}

func (c *lineClient) getMessageContent(messageID string) ([]byte, string, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return nil, "", errors.New("line: message_id is required")
	}
	base := strings.TrimRight(c.cfg.DataAPIBaseURL, "/")
	if base == "" {
		base = strings.TrimRight(c.cfg.APIBaseURL, "/")
	}
	if base == "" {
		base = "https://api-data.line.me"
	}
	maxBytes := c.cfg.MaxMediaBytes
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	endpoint := base + "/v2/bot/message/" + url.PathEscape(messageID) + "/content"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.ChannelToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, "", fmt.Errorf("line: GET message content HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("line: message content exceeds max_media_bytes %d", maxBytes)
	}
	mime := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	return data, mime, nil
}

func (c *lineClient) persistMedia(messageID, mime string, data []byte) (string, error) {
	dir := strings.TrimSpace(c.cfg.MediaDir)
	if dir == "" {
		return "", nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("line: create media_dir: %w", err)
	}
	safeID := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}, messageID)
	if safeID == "" {
		safeID = "media"
	}
	ext := ".bin"
	switch strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0])) {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/gif":
		ext = ".gif"
	case "video/mp4":
		ext = ".mp4"
	case "audio/mpeg", "audio/mp4":
		ext = ".m4a"
	case "application/pdf":
		ext = ".pdf"
	case "text/plain":
		ext = ".txt"
	}
	finalPath := filepath.Join(dir, safeID+ext)
	tmp, err := os.CreateTemp(dir, safeID+"-*.tmp")
	if err != nil {
		return "", fmt.Errorf("line: create temp media: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", err
	}
	if err := os.Rename(tmpName, finalPath); err != nil {
		cleanup()
		return "", err
	}
	return finalPath, nil
}

func (c *lineClient) attachDownloadedMedia(apiEv *EventPayload, msg *lineMessage) {
	kind := strings.ToLower(strings.TrimSpace(msg.Type))
	switch kind {
	case "image", "video", "audio", "file":
	default:
		return
	}
	data, mime, err := c.getMessageContent(msg.ID)
	if err != nil {
		c.log("line: download message content failed: " + err.Error())
		return
	}
	att := &Attachment{
		ID:   msg.ID,
		Data: data,
		Mime: mime,
		Size: int64(len(data)),
		Name: msg.FileName,
	}
	if att.Name == "" {
		att.Name = msg.ID
	}
	if saved, err := c.persistMedia(msg.ID, mime, data); err != nil {
		c.log("line: persist media failed: " + err.Error())
	} else if saved != "" {
		att.File = saved
	}
	seg := Segment{
		Type:   kind,
		Data:   map[string]string{"provider": "line", "message_id": msg.ID},
		Attach: att,
	}
	if att.File != "" {
		seg.Data["file"] = att.File
	}
	if apiEv.Message == nil {
		apiEv.Message = &Message{Segments: []Segment{seg}}
		return
	}
	segments := apiEv.Message.Segments
	replaced := false
	for i, s := range segments {
		if s.Type == "text" && strings.EqualFold(strings.TrimSpace(s.Data["text"]), "["+kind+"]") {
			segments[i] = seg
			replaced = true
			break
		}
	}
	if !replaced {
		segments = append(segments, seg)
	}
	apiEv.Message.Segments = segments
}

func (c *lineClient) getLoginInfo() (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(c.cfg.APIBaseURL, "/") + "/v2/bot/info"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.ChannelToken)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("line: GET /v2/bot/info HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var info struct {
		UserID      string `json:"userId"`
		DisplayName string `json:"displayName"`
		PictureURL  string `json:"pictureUrl"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, err
	}
	return map[string]any{
		"user_id":     info.UserID,
		"nickname":    info.DisplayName,
		"picture_url": info.PictureURL,
	}, nil
}
