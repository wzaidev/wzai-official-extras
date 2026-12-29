package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type satoriClient struct {
	cfg        InstanceConfig
	httpClient *http.Client

	onEvent        func(EventPayload)
	onConnected    func(botID, nickname string)
	onDisconnected func(botID, reason string)
	onLog          func(msg string)

	mu              sync.Mutex
	conn            *websocket.Conn
	writeMu         sync.Mutex
	online          bool
	seq             int64
	logins          []satoriLogin
	activeBots      []string
	privateChannels map[string]string // botID+"\x00"+userID -> channelID

	infoMu      sync.Mutex
	guildCache  map[string]satoriCacheEntry
	memberCache map[string]satoriCacheEntry

	stopOnce sync.Once
	done     chan struct{}
}

func newSatoriClient(cfg InstanceConfig) *satoriClient {
	return &satoriClient{
		cfg:             cfg,
		httpClient:      &http.Client{Timeout: 20 * time.Second},
		privateChannels: map[string]string{},
		guildCache:      map[string]satoriCacheEntry{},
		memberCache:     map[string]satoriCacheEntry{},
		done:            make(chan struct{}),
	}
}

func (c *satoriClient) log(msg string) {
	if c.onLog != nil {
		c.onLog(msg)
	}
}

func (c *satoriClient) stop() {
	c.stopOnce.Do(func() {
		close(c.done)
		c.mu.Lock()
		conn := c.conn
		c.conn = nil
		c.online = false
		c.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
	})
}

func (c *satoriClient) stopped() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *satoriClient) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-c.done:
		return false
	case <-t.C:
		return true
	}
}

func (c *satoriClient) IsOnline() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online
}

func (c *satoriClient) ActiveBots() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.activeBots...)
}

func (c *satoriClient) Logins() []satoriLogin {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]satoriLogin(nil), c.logins...)
}

func (c *satoriClient) FirstLogin() satoriLogin {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.logins) > 0 {
		return c.logins[0]
	}
	return satoriLogin{Platform: "satori", User: satoriUser{ID: c.cfg.Name, Name: c.cfg.Name}}
}

func (c *satoriClient) LoginForBot(botID string) satoriLogin {
	c.mu.Lock()
	defer c.mu.Unlock()
	if botID != "" {
		for _, l := range c.logins {
			if l.userID() == botID {
				return l
			}
		}
	}
	if len(c.logins) > 0 {
		return c.logins[0]
	}
	return satoriLogin{Platform: "satori", User: satoriUser{ID: c.cfg.Name, Name: c.cfg.Name}}
}

func (c *satoriClient) setPrivateChannel(botID, userID, channelID string) {
	if userID == "" || channelID == "" {
		return
	}
	c.mu.Lock()
	c.privateChannels[botID+"\x00"+userID] = channelID
	c.mu.Unlock()
}

func (c *satoriClient) privateChannel(botID, userID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v := c.privateChannels[botID+"\x00"+userID]; v != "" {
		return v
	}
	for k, v := range c.privateChannels {
		if strings.HasSuffix(k, "\x00"+userID) {
			return v
		}
	}
	return ""
}

func (c *satoriClient) run() {
	auto := true
	if c.cfg.AutoReconnect != nil {
		auto = *c.cfg.AutoReconnect
	}
	base := time.Duration(c.cfg.ReconnectDelay) * time.Second
	if base <= 0 {
		base = 5 * time.Second
	}
	retry := 0
	for !c.stopped() {
		hadLogin, err := c.runWS()
		if c.stopped() {
			return
		}
		if hadLogin {
			retry = 0
		}
		if err != nil {
			c.log("satori: websocket closed: " + err.Error())
		}
		if !auto {
			return
		}
		retry++
		if retry > 10 {
			c.log("satori: max reconnect attempts reached")
			return
		}
		delay := base << uint(retry-1)
		if delay > 60*time.Second {
			delay = 60 * time.Second
		}
		if !c.sleep(delay) {
			return
		}
	}
}

func (c *satoriClient) runWS() (bool, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-c.done:
			cancel()
		case <-ctx.Done():
		}
	}()

	header := http.Header{}
	if c.cfg.Token != "" {
		header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, c.cfg.Endpoint, header)
	if err != nil {
		return false, fmt.Errorf("dial %s: %w", c.cfg.Endpoint, err)
	}
	c.mu.Lock()
	c.conn = ws
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.conn == ws {
			c.conn = nil
		}
		c.mu.Unlock()
		_ = ws.Close()
	}()

	// IDENTIFY (op 3).
	identifyBody := map[string]any{"token": c.cfg.Token}
	c.mu.Lock()
	seq := c.seq
	c.mu.Unlock()
	if seq > 0 {
		identifyBody["sn"] = seq
	}
	if err := c.writeJSON(ws, map[string]any{"op": 3, "body": identifyBody}); err != nil {
		return false, err
	}

	hbCtx, hbCancel := context.WithCancel(ctx)
	defer hbCancel()
	go c.heartbeatLoop(hbCtx, ws)

	hadReady := false
	for {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			c.handleDisconnect(err.Error())
			return hadReady, err
		}
		var env struct {
			Op   int             `json:"op"`
			Body json.RawMessage `json:"body"`
			SN   *int64          `json:"sn"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		if env.SN != nil && *env.SN > 0 {
			c.setSeq(*env.SN)
		}
		switch env.Op {
		case 4: // READY
			hadReady = true
			var ready struct {
				Logins []satoriLogin `json:"logins"`
				SN     int64         `json:"sn"`
			}
			_ = json.Unmarshal(env.Body, &ready)
			if ready.SN > 0 {
				c.setSeq(ready.SN)
			}
			if len(ready.Logins) == 0 {
				ready.Logins = []satoriLogin{{Platform: "satori", User: satoriUser{ID: c.cfg.Name, Name: c.cfg.Name}}}
			}
			c.onReady(ready.Logins)
		case 0: // EVENT
			var ev satoriEventData
			if json.Unmarshal(env.Body, &ev) != nil {
				continue
			}
			if ev.SN > 0 {
				c.setSeq(ev.SN)
			}
			c.handleEvent(ev)
		case 1: // PING from server -> PONG
			_ = c.writeJSON(ws, map[string]any{"op": 2, "body": map[string]any{}})
		case 2: // PONG
		case 5: // META
			var meta struct {
				SN int64 `json:"sn"`
			}
			_ = json.Unmarshal(env.Body, &meta)
			if meta.SN > 0 {
				c.setSeq(meta.SN)
			}
		}
	}
}

func (c *satoriClient) onReady(logins []satoriLogin) {
	c.mu.Lock()
	c.logins = logins
	c.online = true
	seen := map[string]bool{}
	var bots []string
	for _, l := range logins {
		id := l.userID()
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		bots = append(bots, id)
	}
	c.activeBots = bots
	c.mu.Unlock()
	if c.onConnected != nil {
		for _, l := range logins {
			id := l.userID()
			if id == "" {
				continue
			}
			c.onConnected(id, l.nickname())
		}
	}
}

func (c *satoriClient) handleDisconnect(reason string) {
	c.mu.Lock()
	c.online = false
	bots := append([]string(nil), c.activeBots...)
	c.activeBots = nil
	c.mu.Unlock()
	if c.stopped() {
		return
	}
	if c.onDisconnected != nil {
		for _, id := range bots {
			c.onDisconnected(id, reason)
		}
	}
}

func (c *satoriClient) handleEvent(ev satoriEventData) {
	defaultLogin := c.FirstLogin()
	payload := convertSatoriEvent(ev, defaultLogin, time.Now().Unix())
	if payload == nil {
		return
	}
	if payload.MessageType == "private" && ev.Channel != nil && ev.Channel.ID != "" && payload.UserID != "" {
		c.setPrivateChannel(payload.BotID, payload.UserID, ev.Channel.ID)
	}
	if c.onEvent != nil {
		c.onEvent(*payload)
	}
}

func (c *satoriClient) setSeq(seq int64) {
	c.mu.Lock()
	if seq > c.seq {
		c.seq = seq
	}
	c.mu.Unlock()
}

func (c *satoriClient) heartbeatLoop(ctx context.Context, ws *websocket.Conn) {
	interval := time.Duration(c.cfg.HeartbeatInterval) * time.Second
	if interval <= 0 {
		interval = 10 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		case <-t.C:
			if err := c.writeJSON(ws, map[string]any{"op": 1, "body": map[string]any{}}); err != nil {
				_ = ws.Close()
				return
			}
		}
	}
}

func (c *satoriClient) writeJSON(ws *websocket.Conn, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return ws.WriteMessage(websocket.TextMessage, raw)
}

func (c *satoriClient) postAPI(path string, payload any, botID string, out any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(c.cfg.APIBaseURL, "/") + "/" + strings.TrimLeft(path, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	login := c.LoginForBot(botID)
	if login.Platform != "" {
		req.Header.Set("satori-platform", login.Platform)
	}
	if login.userID() != "" {
		req.Header.Set("satori-user-id", login.userID())
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("satori: POST %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil, nil
	}
	var env struct {
		Code    *int            `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("satori: decode %s response: %w", path, err)
	}
	if env.Code != nil && *env.Code != 0 {
		return nil, fmt.Errorf("satori: %s failed code=%d message=%s", path, *env.Code, env.Message)
	}
	resultRaw := json.RawMessage(body)
	if len(env.Data) > 0 && string(env.Data) != "null" {
		resultRaw = env.Data
	}
	if out != nil {
		if err := json.Unmarshal(resultRaw, out); err != nil {
			return nil, fmt.Errorf("satori: decode %s data: %w", path, err)
		}
	}
	return resultRaw, nil
}

func (c *satoriClient) sendMessage(targetType, channelID string, content string, botID string) (*SentMessage, error) {
	return c.sendMessageWithResources(targetType, channelID, content, nil, botID)
}

func (c *satoriClient) sendMessageWithResources(targetType, channelID string, content string, resources []map[string]any, botID string) (*SentMessage, error) {
	if strings.TrimSpace(channelID) == "" {
		return nil, errors.New("satori: channel_id is required")
	}
	if content == "" {
		return nil, errors.New("satori: message content is empty")
	}
	var result struct {
		ID        string `json:"id"`
		MessageID string `json:"message_id"`
	}
	body := map[string]any{
		"channel_id": channelID,
		"content":    content,
	}
	if len(resources) > 0 {
		body["resources"] = resources
	}
	if _, err := c.postAPI("/message.create", body, botID, &result); err != nil {
		return nil, err
	}
	id := result.ID
	if id == "" {
		id = result.MessageID
	}
	if id == "" {
		id = fmt.Sprintf("satori-%d", time.Now().UnixNano())
	}
	return &SentMessage{MessageID: id}, nil
}

func (c *satoriClient) deleteMessage(messageID, botID string) error {
	if strings.TrimSpace(messageID) == "" {
		return errors.New("satori: delete_msg requires message_id")
	}
	_, err := c.postAPI("/message.delete", map[string]any{"message_id": messageID}, botID, nil)
	return err
}
