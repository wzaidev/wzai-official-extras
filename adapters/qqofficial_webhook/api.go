package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Endpoints are variables so tests can point them at local httptest servers.
var (
	qqTokenURL          = "https://bots.qq.com/app/getAppAccessToken"
	qqAPIBaseURL        = "https://api.sgroup.qq.com"
	qqSandboxAPIBaseURL = "https://sandbox.api.sgroup.qq.com"
	qqHTTPTimeout       = 30 * time.Second
	qqMaxResponseBytes  = int64(2 << 20)
)

type qqClient struct {
	cfg  InstanceConfig
	http *http.Client

	tokenMu  sync.Mutex
	token    string
	tokenExp time.Time

	seq atomic.Int64

	scenesMu sync.RWMutex
	scenes   map[string]string

	profileMu    sync.Mutex
	profileCache map[string]qqProfileCacheEntry
}

func newQQClient(cfg InstanceConfig) *qqClient {
	return &qqClient{
		cfg:          cfg,
		http:         &http.Client{Timeout: qqHTTPTimeout},
		scenes:       map[string]string{},
		profileCache: map[string]qqProfileCacheEntry{},
	}
}

func (c *qqClient) baseURL() string {
	if c.cfg.Sandbox {
		return strings.TrimRight(qqSandboxAPIBaseURL, "/")
	}
	return strings.TrimRight(qqAPIBaseURL, "/")
}

func (c *qqClient) setScene(sessionID, scene string) {
	if sessionID == "" || scene == "" {
		return
	}
	c.scenesMu.Lock()
	c.scenes[sessionID] = scene
	c.scenesMu.Unlock()
}

func (c *qqClient) sceneForGroup(groupID string) string {
	c.scenesMu.RLock()
	scene := c.scenes[groupID]
	c.scenesMu.RUnlock()
	// QQ group_openid values are opaque hex-like strings; guild channel IDs are
	// numeric. This fallback only applies to proactive sends for unknown chats.
	if scene == "" {
		if isNumeric(groupID) {
			return "channel"
		}
		return "group"
	}
	return scene
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (c *qqClient) invalidateToken() {
	c.tokenMu.Lock()
	c.token = ""
	c.tokenExp = time.Time{}
	c.tokenMu.Unlock()
}

func (c *qqClient) getToken(ctx context.Context, force bool) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if !force && c.token != "" && time.Now().Add(60*time.Second).Before(c.tokenExp) {
		return c.token, nil
	}
	body, _ := json.Marshal(map[string]string{
		"appId":        c.cfg.AppID,
		"clientSecret": c.cfg.AppSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qqTokenURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("%s: build token request: %w", adapterName, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s: token request failed: %w", adapterName, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, qqMaxResponseBytes))
	if err != nil {
		return "", fmt.Errorf("%s: read token response: %w", adapterName, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%s: token endpoint HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
	}
	var out struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
		Message     string          `json:"message"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%s: decode token response: %w", adapterName, err)
	}
	if out.AccessToken == "" {
		if out.Message != "" {
			return "", fmt.Errorf("%s: token endpoint error: %s", adapterName, out.Message)
		}
		return "", fmt.Errorf("%s: token endpoint returned no access_token", adapterName)
	}
	expires := parseFlexibleInt(out.ExpiresIn, 7200)
	if expires <= 0 {
		expires = 7200
	}
	c.token = out.AccessToken
	c.tokenExp = time.Now().Add(time.Duration(expires) * time.Second)
	return c.token, nil
}

func parseFlexibleInt(raw json.RawMessage, fallback int64) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return fallback
	}
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			if v, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64); err == nil {
				return v
			}
		}
		return fallback
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		return v
	}
	return fallback
}

func truncateBody(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

func (c *qqClient) doAPI(ctx context.Context, method, apiPath string, body any, out any) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("%s: encode request: %w", adapterName, err)
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.getToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+apiPath, reader)
		if err != nil {
			return nil, fmt.Errorf("%s: build request: %w", adapterName, err)
		}
		req.Header.Set("Authorization", "QQBot "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s: request failed: %w", adapterName, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, qqMaxResponseBytes))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%s: read response: %w", adapterName, readErr)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.invalidateToken()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("%s: API %s %s failed: HTTP %d: %s", adapterName, method, apiPath, resp.StatusCode, truncateBody(raw))
		}
		if out != nil && len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return nil, fmt.Errorf("%s: decode response: %w", adapterName, err)
			}
		}
		return raw, nil
	}
	return nil, fmt.Errorf("%s: request failed after token refresh", adapterName)
}

func (c *qqClient) getGatewayURL(ctx context.Context) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	if _, err := c.doAPI(ctx, http.MethodGet, "/gateway", nil, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", fmt.Errorf("%s: gateway endpoint returned no url", adapterName)
	}
	return out.URL, nil
}

func (c *qqClient) getMe(ctx context.Context) (id, username string, err error) {
	var out struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	if _, err := c.doAPI(ctx, http.MethodGet, "/users/@me", nil, &out); err != nil {
		return "", "", err
	}
	return out.ID, out.Username, nil
}

func (c *qqClient) nextSeq() int {
	n := c.seq.Add(1)
	if n > 10000 {
		c.seq.Store(0)
		n = 1
	}
	return int(n)
}

func (c *qqClient) sendMessage(ctx context.Context, target SendTarget, msg *OutgoingMessage) (*SentMessage, error) {
	if msg == nil || len(msg.Segments) == 0 {
		return nil, errors.New(adapterName + ": message is required")
	}
	text, replyID, media := collectQQOutgoing(msg.Segments)
	if strings.TrimSpace(text) == "" && len(media) == 0 {
		return nil, errors.New(adapterName + ": message has no text or supported media")
	}
	targetType := target.Type
	if targetType == "" {
		if target.GroupID != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	if targetType == "group" || targetType == "channel" || targetType == "guild" {
		groupID := firstNonEmpty(target.GroupID, target.UserID)
		if groupID == "" {
			return nil, errors.New(adapterName + ": group target requires group_id")
		}
		scene := c.sceneForGroup(groupID)
		if targetType == "channel" || targetType == "guild" || scene == "channel" {
			return c.sendChannelMessage(ctx, groupID, text, replyID, media)
		}
		return c.sendGroupOrC2C(ctx, "group", groupID, text, replyID, media)
	}
	userID := firstNonEmpty(target.UserID, target.GroupID)
	if userID == "" {
		return nil, errors.New(adapterName + ": private target requires user_id")
	}
	return c.sendGroupOrC2C(ctx, "user", userID, text, replyID, media)
}

func (c *qqClient) sendGroupOrC2C(ctx context.Context, scene, targetID, text, replyID string, media []qqOutMedia) (*SentMessage, error) {
	apiPath := "/v2/users/" + url.PathEscape(targetID) + "/messages"
	uploadScene := "user"
	if scene == "group" {
		apiPath = "/v2/groups/" + url.PathEscape(targetID) + "/messages"
		uploadScene = "group"
	}
	if len(media) == 0 {
		body := map[string]any{
			"msg_type": 0,
			"content":  text,
			"msg_seq":  c.nextSeq(),
		}
		if replyID != "" {
			body["msg_id"] = replyID
		}
		var out struct {
			ID string `json:"id"`
		}
		if _, err := c.doAPI(ctx, http.MethodPost, apiPath, body, &out); err != nil {
			return nil, err
		}
		return &SentMessage{MessageID: out.ID}, nil
	}
	lastID := ""
	for i, m := range media {
		info := m.preInfo
		if info == "" {
			var err error
			info, err = c.uploadMediaRef(ctx, uploadScene, targetID, m)
			if err != nil {
				return nil, err
			}
		}
		body := map[string]any{
			"msg_type": 7,
			"media":    map[string]any{"file_info": info},
			"msg_seq":  c.nextSeq(),
		}
		if i == 0 && replyID != "" {
			body["msg_id"] = replyID
		}
		if i == 0 && strings.TrimSpace(text) != "" {
			body["content"] = text
		}
		var out struct {
			ID string `json:"id"`
		}
		if _, err := c.doAPI(ctx, http.MethodPost, apiPath, body, &out); err != nil {
			return nil, err
		}
		lastID = out.ID
	}
	return &SentMessage{MessageID: lastID}, nil
}

func (c *qqClient) sendChannelMessage(ctx context.Context, channelID, text, replyID string, media []qqOutMedia) (*SentMessage, error) {
	apiPath := "/channels/" + url.PathEscape(channelID) + "/messages"
	lastID := ""
	textSent := false
	sendChannelBody := func(body map[string]any) error {
		var out struct {
			ID string `json:"id"`
		}
		if _, err := c.doAPI(ctx, http.MethodPost, apiPath, body, &out); err != nil {
			return err
		}
		lastID = out.ID
		return nil
	}
	if len(media) == 0 {
		body := map[string]any{}
		if strings.TrimSpace(text) != "" {
			body["content"] = text
		}
		if replyID != "" {
			body["msg_id"] = replyID
		}
		if len(body) == 0 {
			return nil, errors.New(adapterName + ": message is empty")
		}
		if err := sendChannelBody(body); err != nil {
			return nil, err
		}
		return &SentMessage{MessageID: lastID}, nil
	}
	for _, m := range media {
		if m.kind != "image" {
			return nil, errors.New(adapterName + ": guild channel messages only support image media")
		}
		imageRef := m.preInfo
		if imageRef == "" {
			if m.url != "" && m.file == "" && m.base64 == "" {
				imageRef = m.url
			} else {
				raw, _, err := c.resolveMediaBytes(ctx, m)
				if err != nil {
					return nil, err
				}
				name := m.name
				if name == "" {
					name = mediaNameFromURL(m.url)
				}
				id, err := c.uploadChannelFile(ctx, channelID, name, raw)
				if err != nil {
					return nil, err
				}
				imageRef = id
			}
		}
		body := map[string]any{"image": imageRef}
		if !textSent && strings.TrimSpace(text) != "" {
			body["content"] = text
			textSent = true
		}
		if replyID != "" && lastID == "" {
			body["msg_id"] = replyID
		}
		if err := sendChannelBody(body); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(text) != "" && !textSent {
		body := map[string]any{"content": text}
		if replyID != "" {
			body["msg_id"] = replyID
		}
		if err := sendChannelBody(body); err != nil {
			return nil, err
		}
	}
	if lastID == "" {
		return &SentMessage{}, nil
	}
	return &SentMessage{MessageID: lastID}, nil
}
