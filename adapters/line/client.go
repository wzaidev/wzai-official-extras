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
	"strconv"
	"strings"
	"sync"
	"time"
)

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
		if len(runes) > 5000 {
			text = string(runes[:5000])
		}
		out = append(out, map[string]any{"type": "text", "text": text})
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
