package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	larkHTTPTimeout    = 30 * time.Second
	larkMaxImageBytes  = int64(10 << 20)
	larkMaxFileBytes   = int64(30 << 20)
	larkWSEndpointPath = "/callback/ws/endpoint"
)

type SentMessage struct {
	MessageID string `json:"message_id,omitempty"`
}

type larkClient struct {
	cfg  InstanceConfig
	http *http.Client

	tokenMu  sync.Mutex
	token    string
	tokenExp time.Time

	chatsMu      sync.Mutex
	privateChats map[string]string

	userMu    sync.Mutex
	userCache map[string]larkUserCacheEntry
}

func newLarkClient(cfg InstanceConfig) *larkClient {
	return &larkClient{
		cfg:          cfg,
		http:         &http.Client{Timeout: larkHTTPTimeout},
		privateChats: map[string]string{},
		userCache:    map[string]larkUserCacheEntry{},
	}
}

func (c *larkClient) rememberPrivateChat(openID, chatID string) {
	openID = strings.TrimSpace(openID)
	chatID = strings.TrimSpace(chatID)
	if openID == "" || chatID == "" {
		return
	}
	c.chatsMu.Lock()
	c.privateChats[openID] = chatID
	c.chatsMu.Unlock()
}

func (c *larkClient) privateChat(openID string) string {
	c.chatsMu.Lock()
	chat := c.privateChats[strings.TrimSpace(openID)]
	c.chatsMu.Unlock()
	return chat
}

func (c *larkClient) invalidateToken() {
	c.tokenMu.Lock()
	c.token = ""
	c.tokenExp = time.Time{}
	c.tokenMu.Unlock()
}

func (c *larkClient) getToken(ctx context.Context, force bool) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if !force && c.token != "" && time.Now().Add(60*time.Second).Before(c.tokenExp) {
		return c.token, nil
	}
	body, _ := json.Marshal(map[string]string{
		"app_id":     c.cfg.AppID,
		"app_secret": c.cfg.AppSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.domainURL()+"/open-apis/auth/v3/tenant_access_token/internal", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("%s: build token request: %w", adapterName, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s: token request failed: %w", adapterName, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("%s: read token response: %w", adapterName, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%s: token endpoint HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
	}
	var out struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int64  `json:"expire"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%s: decode token response: %w", adapterName, err)
	}
	if out.Code != 0 {
		return "", fmt.Errorf("%s: token endpoint error code %d: %s", adapterName, out.Code, out.Msg)
	}
	if out.TenantAccessToken == "" {
		return "", fmt.Errorf("%s: token endpoint returned no tenant_access_token", adapterName)
	}
	expire := out.Expire
	if expire <= 0 {
		expire = 7200
	}
	ttl := time.Duration(expire) * time.Second
	if expire > 120 {
		ttl -= 60 * time.Second
	}
	c.token = out.TenantAccessToken
	c.tokenExp = time.Now().Add(ttl)
	return c.token, nil
}

func truncateBody(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

func (c *larkClient) doAPI(ctx context.Context, method, apiPath string, body any, out any) ([]byte, error) {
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
		req, err := http.NewRequestWithContext(ctx, method, c.cfg.domainURL()+apiPath, reader)
		if err != nil {
			return nil, fmt.Errorf("%s: build request: %w", adapterName, err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s: request failed: %w", adapterName, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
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
		var status struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			_ = json.Unmarshal(raw, &status)
			if status.Code != 0 {
				return nil, fmt.Errorf("%s: API %s %s error code %d: %s", adapterName, method, apiPath, status.Code, status.Msg)
			}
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

func (c *larkClient) getBotInfo(ctx context.Context) (name, openID string, err error) {
	var out struct {
		Bot struct {
			AppName string `json:"app_name"`
			OpenID  string `json:"open_id"`
			AppID   string `json:"app_id"`
		} `json:"bot"`
	}
	if _, err := c.doAPI(ctx, http.MethodGet, "/open-apis/bot/v3/info", nil, &out); err != nil {
		return "", "", err
	}
	return out.Bot.AppName, out.Bot.OpenID, nil
}

func newUUID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err == nil {
		return hex.EncodeToString(buf)
	}
	return fmt.Sprintf("%x", time.Now().UnixNano())
}

func normalizeReceiveID(id string) string {
	id = strings.TrimSpace(id)
	if idx := strings.LastIndex(id, "%"); idx >= 0 && idx+1 < len(id) {
		return id[idx+1:]
	}
	return id
}

func (c *larkClient) sendContent(ctx context.Context, msgType, content, replyID, receiveIDType, receiveID, fallbackChatID string) (string, error) {
	uuid := newUUID()
	var out struct {
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	if replyID != "" {
		apiPath := "/open-apis/im/v1/messages/" + url.PathEscape(replyID) + "/reply"
		body := map[string]any{
			"content":  content,
			"msg_type": msgType,
			"uuid":     uuid,
		}
		if _, err := c.doAPI(ctx, http.MethodPost, apiPath, body, &out); err != nil {
			return "", err
		}
		return out.Data.MessageID, nil
	}
	sendCreate := func(idType, id string) (string, error) {
		apiPath := "/open-apis/im/v1/messages?receive_id_type=" + url.QueryEscape(idType)
		body := map[string]any{
			"receive_id": id,
			"content":    content,
			"msg_type":   msgType,
			"uuid":       uuid,
		}
		var resp struct {
			Data struct {
				MessageID string `json:"message_id"`
			} `json:"data"`
		}
		if _, err := c.doAPI(ctx, http.MethodPost, apiPath, body, &resp); err != nil {
			return "", err
		}
		return resp.Data.MessageID, nil
	}
	id, err := sendCreate(receiveIDType, receiveID)
	if err != nil && receiveIDType == "open_id" && fallbackChatID != "" && fallbackChatID != receiveID {
		return sendCreate("chat_id", fallbackChatID)
	}
	return id, err
}

func (c *larkClient) downloadImage(ctx context.Context, imageURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: build image download: %w", adapterName, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: image download failed: %w", adapterName, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s: image download HTTP %d", adapterName, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, larkMaxImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read image: %w", adapterName, err)
	}
	if int64(len(raw)) > larkMaxImageBytes {
		return nil, fmt.Errorf("%s: image exceeds %d bytes", adapterName, larkMaxImageBytes)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%s: image is empty", adapterName)
	}
	return raw, nil
}

func (c *larkClient) uploadImage(ctx context.Context, data []byte) (string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("image_type", "message"); err != nil {
		return "", err
	}
	fw, err := mw.CreateFormFile("image", "image.png")
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.getToken(ctx, attempt > 0)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.domainURL()+"/open-apis/im/v1/images", bytes.NewReader(buf.Bytes()))
		if err != nil {
			return "", fmt.Errorf("%s: build image upload: %w", adapterName, err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := c.http.Do(req)
		if err != nil {
			return "", fmt.Errorf("%s: image upload failed: %w", adapterName, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if readErr != nil {
			return "", fmt.Errorf("%s: read image upload response: %w", adapterName, readErr)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.invalidateToken()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("%s: image upload HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
		}
		var out struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				ImageKey string `json:"image_key"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", fmt.Errorf("%s: decode image upload response: %w", adapterName, err)
		}
		if out.Code != 0 {
			return "", fmt.Errorf("%s: image upload error code %d: %s", adapterName, out.Code, out.Msg)
		}
		if out.Data.ImageKey == "" {
			return "", fmt.Errorf("%s: image upload returned no image_key", adapterName)
		}
		return out.Data.ImageKey, nil
	}
	return "", fmt.Errorf("%s: image upload failed after token refresh", adapterName)
}

func (c *larkClient) sendMessage(ctx context.Context, target SendTarget, msg *OutgoingMessage) (*SentMessage, error) {
	if msg == nil || len(msg.Segments) == 0 {
		return nil, errors.New("lark: message is required")
	}
	text, replyID, images, files := collectLarkOutgoing(msg.Segments)
	if text == "" && len(images) == 0 && len(files) == 0 {
		return nil, errors.New("lark: message has no text or supported media")
	}
	targetType := target.Type
	if targetType == "" {
		if target.GroupID != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	receiveIDType := "open_id"
	receiveID := normalizeReceiveID(target.UserID)
	fallbackChatID := c.privateChat(receiveID)
	if targetType == "group" || targetType == "chat" || targetType == "channel" {
		receiveIDType = "chat_id"
		receiveID = normalizeReceiveID(firstNonEmpty(target.GroupID, target.UserID))
		fallbackChatID = ""
	}
	if receiveID == "" {
		return nil, errors.New("lark: target id is required")
	}

	lastID := ""
	if text != "" {
		content, _ := json.Marshal(map[string]string{"text": text})
		id, err := c.sendContent(ctx, "text", string(content), replyID, receiveIDType, receiveID, fallbackChatID)
		if err != nil {
			return nil, err
		}
		lastID = id
	}
	for _, img := range images {
		key := img.key
		if key == "" {
			var data []byte
			var err error
			if img.base64 != "" || img.file != "" || (img.url != "" && !strings.HasPrefix(img.url, "http://") && !strings.HasPrefix(img.url, "https://")) {
				data, _, err = c.resolveMediaBytes(ctx, img.base64, img.file, img.url, img.mime, larkMaxImageBytes)
			} else {
				data, err = c.downloadImage(ctx, img.url)
			}
			if err != nil {
				return nil, err
			}
			key, err = c.uploadImage(ctx, data)
			if err != nil {
				return nil, err
			}
		}
		content, _ := json.Marshal(map[string]string{"image_key": key})
		id, err := c.sendContent(ctx, "image", string(content), replyID, receiveIDType, receiveID, fallbackChatID)
		if err != nil {
			return nil, err
		}
		lastID = id
	}
	for _, f := range files {
		key := f.key
		name := strings.TrimSpace(f.name)
		if name == "" {
			name = firstNonEmpty(larkFileNameFromURL(f.url), "file.bin")
		}
		if key == "" {
			data, _, err := c.resolveMediaBytes(ctx, f.base64, f.file, f.url, f.mime, larkMaxFileBytes)
			if err != nil {
				return nil, err
			}
			key, err = c.uploadFile(ctx, data, name, larkFileTypeFor(name, f.kind))
			if err != nil {
				return nil, err
			}
		}
		content, _ := json.Marshal(map[string]string{"file_key": key})
		id, err := c.sendContent(ctx, f.kind, string(content), replyID, receiveIDType, receiveID, fallbackChatID)
		if err != nil {
			return nil, err
		}
		lastID = id
	}
	return &SentMessage{MessageID: lastID}, nil
}
