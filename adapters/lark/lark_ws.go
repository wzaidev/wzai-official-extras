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

var larkWSReconnectDelay = 5 * time.Second

type larkWSConn struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func (c *larkWSConn) writeJSON(v any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return errors.New("websocket is not connected")
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.conn.WriteJSON(v)
}

func (c *larkWSConn) close() {
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (in *larkInstance) closeWS() {
	if in.ws != nil {
		in.ws.close()
	}
}

func (c *larkClient) getWSEndpoint(ctx context.Context) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"AppID":     c.cfg.AppID,
		"AppSecret": c.cfg.AppSecret,
	})
	apiURL := c.cfg.domainURL() + larkWSEndpointPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("%s: build ws endpoint request: %w", adapterName, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s: ws endpoint request failed: %w", adapterName, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("%s: read ws endpoint response: %w", adapterName, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("%s: ws endpoint HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		URL  string `json:"url"`
		Data struct {
			URL  string `json:"URL"`
			Url  string `json:"url"`
			URL2 string `json:"endpoint"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%s: decode ws endpoint: %w", adapterName, err)
	}
	if out.Code != 0 {
		return "", fmt.Errorf("%s: ws endpoint error code %d: %s", adapterName, out.Code, out.Msg)
	}
	endpoint := firstNonEmpty(out.Data.URL, out.Data.Url, out.Data.URL2, out.URL)
	if endpoint == "" {
		return "", fmt.Errorf("%s: ws endpoint returned no URL", adapterName)
	}
	return endpoint, nil
}

func (in *larkInstance) wsLoop(a *pluginAdapter, ctxDone <-chan struct{}) {
	defer in.wg.Done()
	baseDelay := larkWSReconnectDelay
	if baseDelay <= 0 {
		baseDelay = 5 * time.Second
	}
	delay := baseDelay
	for {
		if ctxDoneClosed(ctxDone) {
			return
		}
		started := time.Now()
		connected, err := in.wsConnectOnce(a, ctxDone)
		if ctxDoneClosed(ctxDone) {
			return
		}
		if err != nil {
			a.emitLog(fmt.Sprintf("lark[%s]: long connection: %v", in.cfg.Name, err))
		}
		if connected && time.Since(started) > 5*time.Minute {
			delay = baseDelay
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctxDone:
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > 60*time.Second {
			delay = 60 * time.Second
		}
	}
}

func (in *larkInstance) wsConnectOnce(a *pluginAdapter, ctxDone <-chan struct{}) (bool, error) {
	ctx, cancel := contextWithCancel(ctxDone)
	defer cancel()
	endpoint, err := in.client.getWSEndpoint(ctx)
	if err != nil {
		return false, err
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	conn, _, err := websocket.DefaultDialer.DialContext(dialCtx, endpoint, nil)
	cancelDial()
	if err != nil {
		return false, fmt.Errorf("ws connect failed: %w", err)
	}
	conn.SetReadLimit(4 << 20)
	ws := &larkWSConn{conn: conn}
	in.ws = ws
	defer func() {
		ws.close()
		in.ws = nil
	}()
	connected := true
	go func() {
		<-ctx.Done()
		ws.close()
	}()
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			if ctxDoneClosed(ctxDone) {
				return connected, nil
			}
			return connected, fmt.Errorf("ws read failed: %w", err)
		}
		in.handleWSFrame(a, ws, raw)
	}
}

func (in *larkInstance) handleWSFrame(a *pluginAdapter, ws *larkWSConn, raw []byte) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}
	var frame map[string]any
	if err := json.Unmarshal(trimmed, &frame); err != nil || frame == nil {
		return
	}
	typ := strings.ToLower(strVal(frame, "type"))
	if typ == "ping" {
		_ = ws.writeJSON(map[string]any{"type": "pong", "timestamp": time.Now().Unix()})
		return
	}
	if typ == "pong" {
		return
	}
	if _, ok := frame["header"]; ok {
		in.processEventPayload(a, frame, strVal(frame, "event_id"))
		return
	}
	if sub := asMap(frame["data"]); sub != nil {
		if _, ok := sub["header"]; ok {
			in.processEventPayload(a, sub, strVal(frame, "event_id"))
			return
		}
	}
	if evType := strVal(frame, "event_type"); evType != "" {
		payload := map[string]any{
			"header": map[string]any{
				"event_type": evType,
				"event_id":   firstNonEmpty(strVal(frame, "event_id"), strVal(frame, "id")),
			},
			"event": frame["event"],
		}
		in.processEventPayload(a, payload, strVal(frame, "event_id"))
		return
	}
	if _, ok := frame["schema"]; ok {
		in.processEventPayload(a, frame, strVal(frame, "event_id"))
	}
}
