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
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Endpoints are variables so tests can point them at local httptest servers.
var (
	dingtalkOpenURL     = "https://api.dingtalk.com/v1.0/gateway/connections/open"
	dingtalkAPIBase     = "https://api.dingtalk.com"
	dingtalkOAuthURL    = "https://api.dingtalk.com/v1.0/oauth2/accessToken"
	dingtalkHTTPTimeout = 30 * time.Second

	dingtalkBotTopic   = "/v1.0/im/bot/messages/get"
	dingtalkCardTopic  = "/v1.0/card/instances/callback"
	dingtalkEventTopic = "/v1.0/event/callback"
)

type SentMessage struct {
	MessageID string `json:"message_id,omitempty"`
}

type dingtalkClient struct {
	cfg  InstanceConfig
	http *http.Client

	tokenMu  sync.Mutex
	token    string
	tokenExp time.Time

	staffMu     sync.Mutex
	staffByUser map[string]string
}

func newDingtalkClient(cfg InstanceConfig) *dingtalkClient {
	return &dingtalkClient{
		cfg:         cfg,
		http:        &http.Client{Timeout: dingtalkHTTPTimeout},
		staffByUser: map[string]string{},
	}
}

func (c *dingtalkClient) rememberStaff(userID, staffID string) {
	userID = strings.TrimSpace(userID)
	staffID = strings.TrimSpace(staffID)
	if userID == "" || staffID == "" {
		return
	}
	c.staffMu.Lock()
	c.staffByUser[userID] = staffID
	c.staffMu.Unlock()
}

func (c *dingtalkClient) resolveStaff(userID string) string {
	c.staffMu.Lock()
	staff := c.staffByUser[strings.TrimSpace(userID)]
	c.staffMu.Unlock()
	if staff != "" {
		return staff
	}
	return strings.TrimSpace(userID)
}

func (c *dingtalkClient) invalidateToken() {
	c.tokenMu.Lock()
	c.token = ""
	c.tokenExp = time.Time{}
	c.tokenMu.Unlock()
}

func (c *dingtalkClient) getToken(ctx context.Context, force bool) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if !force && c.token != "" && time.Now().Add(60*time.Second).Before(c.tokenExp) {
		return c.token, nil
	}
	body, _ := json.Marshal(map[string]string{
		"appKey":    c.cfg.ClientID,
		"appSecret": c.cfg.ClientSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dingtalkOAuthURL, bytes.NewReader(body))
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
		AccessToken string          `json:"accessToken"`
		ExpireIn    json.RawMessage `json:"expireIn"`
		Data        struct {
			AccessToken string          `json:"accessToken"`
			ExpireIn    json.RawMessage `json:"expireIn"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%s: decode token response: %w", adapterName, err)
	}
	token := out.AccessToken
	expires := parseFlexibleInt(out.ExpireIn, 7200)
	if token == "" {
		token = out.Data.AccessToken
		expires = parseFlexibleInt(out.Data.ExpireIn, 7200)
	}
	if token == "" {
		return "", fmt.Errorf("%s: token endpoint returned no accessToken", adapterName)
	}
	if expires <= 0 {
		expires = 7200
	}
	c.token = token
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

func (c *dingtalkClient) doAPI(ctx context.Context, method, apiPath string, body any, out any) ([]byte, error) {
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
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(dingtalkAPIBase, "/")+apiPath, reader)
		if err != nil {
			return nil, fmt.Errorf("%s: build request: %w", adapterName, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-acs-dingtalk-access-token", token)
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
		if out != nil && len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return nil, fmt.Errorf("%s: decode response: %w", adapterName, err)
			}
		}
		return raw, nil
	}
	return nil, fmt.Errorf("%s: request failed after token refresh", adapterName)
}

// openStream registers the Stream-mode connection subscriptions and returns
// the websocket endpoint + ticket.
func (c *dingtalkClient) openStream(ctx context.Context) (endpoint, ticket string, err error) {
	subscriptions := []map[string]string{
		{"topic": dingtalkBotTopic, "type": "CALLBACK"},
		{"topic": dingtalkCardTopic, "type": "CALLBACK"},
	}
	if c.cfg.eventsEnabled() {
		subscriptions = append(subscriptions, map[string]string{"topic": dingtalkEventTopic, "type": "EVENT"})
	}
	body := map[string]any{
		"clientId":      c.cfg.ClientID,
		"clientSecret":  c.cfg.ClientSecret,
		"subscriptions": subscriptions,
		"ua":            "wzai-dingtalk-adapter/" + version,
	}
	payload, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dingtalkOpenURL, bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("%s: build open request: %w", adapterName, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("%s: open connection failed: %w", adapterName, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", "", fmt.Errorf("%s: read open response: %w", adapterName, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("%s: open connection HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
	}
	var out struct {
		Endpoint string `json:"endpoint"`
		Ticket   string `json:"ticket"`
		Data     struct {
			Endpoint string `json:"endpoint"`
			Ticket   string `json:"ticket"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", fmt.Errorf("%s: decode open response: %w", adapterName, err)
	}
	endpoint = out.Endpoint
	ticket = out.Ticket
	if endpoint == "" {
		endpoint = out.Data.Endpoint
		ticket = out.Data.Ticket
	}
	if endpoint == "" {
		return "", "", fmt.Errorf("%s: open connection returned no endpoint", adapterName)
	}
	return endpoint, ticket, nil
}

func appendTicket(endpoint, ticket string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	if ticket != "" {
		q := u.Query()
		q.Set("ticket", ticket)
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func (c *dingtalkClient) sendMessage(ctx context.Context, target SendTarget, msg *OutgoingMessage) (*SentMessage, error) {
	if msg == nil || len(msg.Segments) == 0 {
		return nil, errors.New("dingtalk: message is required")
	}
	out := collectDingtalkOutgoing(msg.Segments)
	text := out.text
	if text == "" && len(out.images) == 0 && len(out.media) == 0 {
		return nil, errors.New("dingtalk: message has no text or supported media")
	}
	if out.quoteID != "" && text != "" {
		if c.cfg.Markdown {
			text = "> 引用 #" + out.quoteID + "\n" + text
		} else {
			text = "[引用 #" + out.quoteID + "] " + text
		}
	}
	targetType := target.Type
	if targetType == "" {
		if target.GroupID != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	var last *SentMessage
	sendOne := func(msgKey string, msgParam map[string]any) error {
		paramJSON, err := json.Marshal(msgParam)
		if err != nil {
			return err
		}
		robotCode := c.cfg.robotCode()
		var apiPath string
		var body map[string]any
		if targetType == "group" || targetType == "channel" {
			groupID := firstNonEmpty(target.GroupID, target.UserID)
			if groupID == "" {
				return errors.New("dingtalk: group target requires group_id")
			}
			apiPath = "/v1.0/robot/groupMessages/send"
			body = map[string]any{
				"msgKey":             msgKey,
				"msgParam":           string(paramJSON),
				"openConversationId": groupID,
				"robotCode":          robotCode,
			}
		} else {
			userID := firstNonEmpty(target.UserID, target.GroupID)
			if userID == "" {
				return errors.New("dingtalk: private target requires user_id")
			}
			staffID := c.resolveStaff(userID)
			apiPath = "/v1.0/robot/oToMessages/batchSend"
			body = map[string]any{
				"robotCode": robotCode,
				"userIds":   []string{staffID},
				"msgKey":    msgKey,
				"msgParam":  string(paramJSON),
			}
		}
		var out struct {
			ProcessQueryKey string `json:"processQueryKey"`
			Data            struct {
				ProcessQueryKey string `json:"processQueryKey"`
			} `json:"data"`
			InvalidStaffIDList []string `json:"invalidStaffIdList"`
		}
		if _, err := c.doAPI(ctx, http.MethodPost, apiPath, body, &out); err != nil {
			return err
		}
		id := firstNonEmpty(out.ProcessQueryKey, out.Data.ProcessQueryKey)
		last = &SentMessage{MessageID: id}
		return nil
	}
	if text != "" {
		if c.cfg.Markdown {
			param := map[string]any{"title": "wzai", "text": text}
			if len(out.atUsers) > 0 {
				param["atUsers"] = out.atUsers
			}
			if err := sendOne("sampleMarkdown", param); err != nil {
				return nil, err
			}
		} else {
			param := map[string]any{"content": text}
			if len(out.atUsers) > 0 {
				param["atUsers"] = out.atUsers
			}
			if err := sendOne("sampleText", param); err != nil {
				return nil, err
			}
		}
	}
	for _, imageURL := range out.images {
		if err := sendOne("sampleImageMsg", map[string]any{"photoURL": imageURL}); err != nil {
			return nil, err
		}
	}
	for _, m := range out.media {
		raw, mime, err := c.resolveMediaBytes(ctx, m)
		if err != nil {
			return nil, err
		}
		name := strings.TrimSpace(m.name)
		if name == "" {
			if u, err := url.Parse(m.url); err == nil {
				name = path.Base(u.Path)
			}
		}
		if name == "" || name == "." || name == "/" {
			name = "media.bin"
		}
		if mime == "" {
			mime = m.mime
		}
		res, err := c.uploadRobotMedia(ctx, raw, name, mime)
		if err != nil {
			return nil, err
		}
		downloadCode := res.DownloadCode
		mediaID := res.MediaID
		switch m.kind {
		case "image":
			if res.URL != "" {
				if err := sendOne("sampleImageMsg", map[string]any{"photoURL": res.URL}); err != nil {
					return nil, err
				}
				continue
			}
			param := map[string]any{"fileName": firstNonEmpty(res.FileName, name), "fileType": "image"}
			if downloadCode != "" {
				param["downloadCode"] = downloadCode
			}
			if mediaID != "" {
				param["mediaId"] = mediaID
			}
			if err := sendOne("sampleFile", param); err != nil {
				return nil, err
			}
		case "file":
			ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
			if ext == "" {
				ext = "stream"
			}
			param := map[string]any{"fileName": firstNonEmpty(res.FileName, name), "fileType": ext}
			if downloadCode != "" {
				param["downloadCode"] = downloadCode
			}
			if mediaID != "" {
				param["mediaId"] = mediaID
			}
			if err := sendOne("sampleFile", param); err != nil {
				return nil, err
			}
		case "record":
			param := map[string]any{"fileName": firstNonEmpty(res.FileName, name), "fileType": strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")}
			if downloadCode != "" {
				param["downloadCode"] = downloadCode
			}
			if mediaID != "" {
				param["mediaId"] = mediaID
			}
			if err := sendOne("sampleAudio", param); err != nil {
				return nil, err
			}
		case "video":
			param := map[string]any{"fileName": firstNonEmpty(res.FileName, name), "videoType": strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")}
			if downloadCode != "" {
				param["downloadCode"] = downloadCode
			}
			if mediaID != "" {
				param["mediaId"] = mediaID
			}
			if err := sendOne("sampleVideo", param); err != nil {
				return nil, err
			}
		}
	}
	if last == nil {
		last = &SentMessage{}
	}
	return last, nil
}
