package main

import (
	"bytes"
	"compress/zlib"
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
	"time"

	"github.com/gorilla/websocket"
)

type kookClient struct {
	cfg        InstanceConfig
	httpClient *http.Client

	onEvent        func(EventPayload)
	onConnected    func(botID, nickname string)
	onDisconnected func(botID, reason string)
	onLog          func(msg string)

	mu        sync.Mutex
	ws        *websocket.Conn
	writeMu   sync.Mutex
	online    bool
	botID     string
	nickname  string
	username  string
	sessionID string
	lastSN    int64

	roleMu    sync.Mutex
	roleCache map[string]kookRoleCacheEntry

	stopOnce sync.Once
	done     chan struct{}
}

func newKookClient(cfg InstanceConfig) *kookClient {
	return &kookClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 15 * time.Second},
		roleCache:  map[string]kookRoleCacheEntry{},
		done:       make(chan struct{}),
	}
}

func (c *kookClient) log(msg string) {
	if c.onLog != nil {
		c.onLog(msg)
	}
}

func (c *kookClient) stop() {
	c.stopOnce.Do(func() {
		close(c.done)
		c.mu.Lock()
		ws := c.ws
		c.ws = nil
		c.online = false
		c.mu.Unlock()
		if ws != nil {
			_ = ws.Close()
		}
	})
}

func (c *kookClient) stopped() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *kookClient) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-c.done:
		return false
	case <-t.C:
		return true
	}
}

func (c *kookClient) run() {
	base := time.Duration(c.cfg.ReconnectDelay) * time.Second
	maxDelay := time.Duration(c.cfg.MaxReconnectDelay) * time.Second
	if base <= 0 {
		base = time.Second
	}
	if maxDelay < base {
		maxDelay = base
	}
	delay := base
	for !c.stopped() {
		botID, err := c.fetchAndSetBotInfo()
		if err != nil {
			c.log("kook: get bot info failed: " + err.Error())
			if !c.sleep(delay) {
				return
			}
			delay = nextBackoff(delay, maxDelay)
			continue
		}
		c.log("kook: logged in as " + botID)
		if c.onConnected != nil {
			c.onConnected(botID, c.Nickname())
		}
		err = c.runGateway()
		if err == nil {
			err = errors.New("gateway closed")
		}
		c.markOffline()
		if c.stopped() {
			return
		}
		if c.onDisconnected != nil {
			c.onDisconnected(botID, err.Error())
		}
		if c.stopped() {
			return
		}
		c.log("kook: gateway disconnected: " + err.Error())
		if !c.sleep(delay) {
			return
		}
		delay = nextBackoff(delay, maxDelay)
	}
}

func nextBackoff(cur, max time.Duration) time.Duration {
	next := cur * 2
	if next > max {
		return max
	}
	if next <= 0 {
		return time.Second
	}
	return next
}

func (c *kookClient) markOffline() {
	c.mu.Lock()
	c.online = false
	if c.ws != nil {
		_ = c.ws.Close()
		c.ws = nil
	}
	c.mu.Unlock()
}

func (c *kookClient) Nickname() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nickname
}

func (c *kookClient) BotID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.botID
}

func (c *kookClient) Username() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.username
}

func (c *kookClient) IsOnline() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online
}

func (c *kookClient) fetchAndSetBotInfo() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(c.cfg.APIBaseURL, "/") + "/api/v3/user/me"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET /user/me HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Nickname string `json:"nickname"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("decode /user/me: %w", err)
	}
	if out.Code != 0 {
		return "", fmt.Errorf("GET /user/me code=%d message=%s", out.Code, out.Message)
	}
	if out.Data.ID == "" {
		return "", errors.New("GET /user/me returned empty id")
	}
	c.mu.Lock()
	c.botID = out.Data.ID
	c.username = out.Data.Username
	c.nickname = out.Data.Nickname
	c.mu.Unlock()
	return out.Data.ID, nil
}

func (c *kookClient) fetchGatewayURL(ctx context.Context, resume bool, sn int64, sessionID string) (string, error) {
	if c.cfg.GatewayURL != "" {
		return c.cfg.GatewayURL, nil
	}
	endpoint, err := url.Parse(strings.TrimRight(c.cfg.APIBaseURL, "/") + "/api/v3/gateway/index")
	if err != nil {
		return "", err
	}
	q := endpoint.Query()
	q.Set("compress", "0")
	if resume {
		q.Set("resume", "1")
		q.Set("sn", strconv.FormatInt(sn, 10))
		if sessionID != "" {
			q.Set("session_id", sessionID)
		}
	}
	endpoint.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET /gateway/index HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("decode /gateway/index: %w", err)
	}
	if out.Code != 0 {
		return "", fmt.Errorf("GET /gateway/index code=%d message=%s", out.Code, out.Message)
	}
	if out.Data.URL == "" {
		return "", errors.New("gateway url is empty")
	}
	return out.Data.URL, nil
}

func (c *kookClient) runGateway() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-c.done:
			cancel()
		case <-ctx.Done():
		}
	}()

	sessionID, lastSN := c.sessionState()
	gatewayURL, err := c.fetchGatewayURL(ctx, sessionID != "" || lastSN > 0, lastSN, sessionID)
	if err != nil {
		return err
	}
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, gatewayURL, nil)
	if err != nil {
		return fmt.Errorf("gateway dial: %w", err)
	}
	c.mu.Lock()
	c.ws = ws
	c.online = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.ws == ws {
			c.ws = nil
		}
		c.online = false
		c.mu.Unlock()
		_ = ws.Close()
	}()

	// Heartbeat goroutine.
	hbCtx, hbCancel := context.WithCancel(ctx)
	defer hbCancel()
	go c.heartbeatLoop(hbCtx, ws)

	for {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			return err
		}
		if len(raw) > 0 && raw[0] != '{' && raw[0] != '[' {
			if dec, derr := zlib.NewReader(bytes.NewReader(raw)); derr == nil {
				decompressed, rerr := io.ReadAll(io.LimitReader(dec, 4<<20))
				_ = dec.Close()
				if rerr == nil {
					raw = decompressed
				}
			}
		}
		signal, data, sn, err := parseKookEnvelope(raw)
		if err != nil {
			continue
		}
		switch signal {
		case 0: // MESSAGE
			if sn != nil {
				c.setSessionState("", *sn)
			}
			var msg kookMessageData
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			ev := convertKookMessage(msg, c.BotID(), time.Now().Unix())
			if ev != nil && c.onEvent != nil {
				c.onEvent(*ev)
			}
		case 1: // HELLO
			var hello struct {
				Code      int    `json:"code"`
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(data, &hello)
			if hello.Code != 0 {
				return fmt.Errorf("kook hello code=%d", hello.Code)
			}
			c.setSessionState(hello.SessionID, c.SN())
		case 2: // PING from server (not expected but answer)
			c.writeJSON(map[string]any{"s": 3, "sn": c.SN()})
		case 3: // PONG
			// heartbeat health handled by successful writes
		case 4: // RESUME_ACK
			var ack struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(data, &ack)
			if ack.SessionID != "" {
				c.setSessionState(ack.SessionID, c.SN())
			}
		case 5: // RECONNECT
			c.setSessionState("", 0)
			return errors.New("kook requested reconnect")
		}
	}
}

func (c *kookClient) heartbeatLoop(ctx context.Context, ws *websocket.Conn) {
	interval := time.Duration(c.cfg.HeartbeatInterval) * time.Second
	if interval <= 0 {
		interval = 30 * time.Second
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
			if err := c.writeJSON(map[string]any{"s": 2, "sn": c.SN()}); err != nil {
				_ = ws.Close()
				return
			}
		}
	}
}

func (c *kookClient) writeJSON(v any) error {
	c.mu.Lock()
	ws := c.ws
	c.mu.Unlock()
	if ws == nil {
		return errors.New("kook: websocket not connected")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return ws.WriteMessage(websocket.TextMessage, raw)
}

func (c *kookClient) sessionState() (string, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID, c.lastSN
}

func (c *kookClient) setSessionState(sessionID string, sn int64) {
	c.mu.Lock()
	if sessionID != "" {
		c.sessionID = sessionID
	}
	c.lastSN = sn
	c.mu.Unlock()
}

func (c *kookClient) SN() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSN
}
