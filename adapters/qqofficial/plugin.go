package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type SentMessage struct {
	MessageID string `json:"message_id,omitempty"`
}

type InstanceInfo struct {
	Name     string `json:"name,omitempty"`
	BotID    string `json:"bot_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Online   bool   `json:"online"`
}

type qqInstance struct {
	cfg    InstanceConfig
	botID  string
	client *qqClient

	mu       sync.Mutex
	online   bool
	nickname string
	selfID   string
	ws       *websocket.Conn
	writeMu  sync.Mutex
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

func newQQInstance(cfg InstanceConfig) *qqInstance {
	return &qqInstance{
		cfg:      cfg,
		botID:    cfg.botID(),
		client:   newQQClient(cfg),
		nickname: cfg.botID(),
	}
}

func (in *qqInstance) writeJSON(v any) error {
	in.writeMu.Lock()
	defer in.writeMu.Unlock()
	ws := in.ws
	if ws == nil {
		return errors.New("websocket is not connected")
	}
	_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return ws.WriteJSON(v)
}

func (in *qqInstance) closeWS() {
	in.writeMu.Lock()
	ws := in.ws
	in.ws = nil
	in.writeMu.Unlock()
	if ws != nil {
		_ = ws.Close()
	}
}

func (in *qqInstance) status() (online bool, nickname, selfID string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.online, in.nickname, in.selfID
}

func (in *qqInstance) setOnline(online bool, selfID, nickname string) {
	in.mu.Lock()
	in.online = online
	if selfID != "" {
		in.selfID = selfID
	}
	if nickname != "" {
		in.nickname = nickname
	}
	in.mu.Unlock()
}

type gatewayPayload struct {
	Op int             `json:"op"`
	S  int64           `json:"s"`
	T  string          `json:"t"`
	ID string          `json:"id"`
	D  json.RawMessage `json:"d"`
}

type gatewayHello struct {
	HeartbeatInterval int64 `json:"heartbeat_interval"`
}

type gatewayReady struct {
	Version int `json:"version"`
	User    struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Bot      bool   `json:"bot"`
	} `json:"user"`
}

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*qqInstance
	started   bool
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
	if a.started {
		a.mu.Unlock()
		return errors.New("qqofficial: adapter already started")
	}
	a.mu.Unlock()

	created := make([]*qqInstance, 0, len(instances))
	for _, cfg := range instances {
		created = append(created, newQQInstance(cfg))
	}
	a.queue.clear()
	a.mu.Lock()
	a.instances = created
	a.started = true
	a.mu.Unlock()
	for _, in := range created {
		ctx, cancel := context.WithCancel(context.Background())
		in.cancel = cancel
		in.wg.Add(1)
		go func(in *qqInstance, ctx context.Context) {
			defer in.wg.Done()
			in.run(a, ctx)
		}(in, ctx)
	}
	return nil
}

func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	instances := a.instances
	wasStarted := a.started
	a.started = false
	a.instances = nil
	a.mu.Unlock()
	if !wasStarted && len(instances) == 0 {
		return []HostCall{}
	}
	if strings.TrimSpace(reason) == "" {
		reason = "stopped"
	}
	// Drop stale events queued before stop; stop-generated disconnect events
	// are collected afterwards and returned in the stop response.
	a.queue.clear()
	for _, in := range instances {
		if in.cancel != nil {
			in.cancel()
		}
		in.closeWS()
	}
	for _, in := range instances {
		in.wg.Wait()
	}
	return a.queue.drain()
}

func (a *pluginAdapter) Poll() []HostCall {
	return a.queue.drain()
}

func (a *pluginAdapter) Instances() []InstanceInfo {
	a.mu.Lock()
	instances := append([]*qqInstance(nil), a.instances...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(instances))
	for _, in := range instances {
		online, nick, _ := in.status()
		out = append(out, InstanceInfo{
			Name:     in.cfg.Name,
			BotID:    in.botID,
			Nickname: nick,
			Protocol: adapterName,
			Online:   online,
		})
	}
	return out
}

func (a *pluginAdapter) instanceForBot(botID string) (*qqInstance, error) {
	a.mu.Lock()
	instances := append([]*qqInstance(nil), a.instances...)
	a.mu.Unlock()
	if len(instances) == 0 {
		return nil, errors.New("qqofficial: adapter not started")
	}
	botID = strings.TrimSpace(botID)
	if botID != "" {
		for _, in := range instances {
			if in.botID == botID {
				return in, nil
			}
		}
		return nil, fmt.Errorf("qqofficial: unknown bot_id %q", botID)
	}
	if len(instances) == 1 {
		return instances[0], nil
	}
	return nil, errors.New("qqofficial: bot_id is required")
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("qqofficial: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("qqofficial: %w", err)
	}
	in, err := a.instanceForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return in.client.sendMessage(ctx, req.Target, msg)
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("qqofficial: bad api payload: %w", err)
	}
	in, err := a.instanceForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	online, nickname, selfID := in.status()
	params := map[string]any{}
	if len(req.Params) > 0 && strings.TrimSpace(string(req.Params)) != "null" {
		_ = json.Unmarshal(req.Params, &params)
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "get_status":
		return map[string]any{
			"ok":        true,
			"bot_id":    in.botID,
			"name":      in.cfg.Name,
			"protocol":  adapterName,
			"online":    online,
			"connected": online,
			"sandbox":   in.cfg.Sandbox,
		}, nil
	case "get_login_info":
		return map[string]any{
			"bot_id":   in.botID,
			"user_id":  selfID,
			"nickname": nickname,
			"app_id":   in.cfg.AppID,
			"online":   online,
		}, nil
	case "get_user_info", "get_user_profile":
		userID := firstNonEmpty(strParam(params, "user_id"), strParam(params, "openid"), strParam(params, "open_id"), strParam(params, "id"))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		profile, err := in.client.getUserProfile(ctx, userID, boolParam(params, "force"))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"user_id":  firstNonEmpty(profile.ID, userID),
			"nickname": profile.Nickname,
			"role":     profile.Role,
			"avatar":   profile.Avatar,
		}, nil
	case "download_attachment", "download_media":
		rawURL := firstNonEmpty(strParam(params, "url"), strParam(params, "file_url"))
		if rawURL == "" {
			return nil, errors.New("qqofficial: download_attachment requires params.url")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		raw, mime, err := in.client.downloadURLBytes(ctx, rawURL, in.cfg.mediaMaxBytes())
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"url":    rawURL,
			"size":   len(raw),
			"mime":   firstNonEmpty(mime, strParam(params, "mime")),
			"name":   mediaNameFromURL(rawURL),
			"base64": encodeBase64(raw),
		}, nil
	case "respond_interaction", "interaction_response":
		interactionID := firstNonEmpty(strParam(params, "interaction_id"), strParam(params, "id"))
		data, _ := params["data"].(map[string]any)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := in.client.respondInteraction(ctx, interactionID, data)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "interaction_id": interactionID, "response": res}, nil
	case "delete_msg":
		return nil, errors.New("qqofficial: delete_msg is not supported by the QQ official API")
	default:
		return nil, fmt.Errorf("qqofficial: unsupported action %q", req.Action)
	}
}

func (in *qqInstance) run(a *pluginAdapter, ctx context.Context) {
	baseDelay := time.Duration(in.cfg.reconnectInterval()) * time.Second
	if baseDelay <= 0 {
		baseDelay = 5 * time.Second
	}
	delay := baseDelay
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		connected, err := in.connectOnce(a, ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			a.emitLog(fmt.Sprintf("qqofficial[%s]: %v", in.cfg.Name, err))
		}
		if !in.cfg.reconnectEnabled() {
			return
		}
		if connected && time.Since(started) > 60*time.Second {
			delay = baseDelay
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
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

func (in *qqInstance) connectOnce(a *pluginAdapter, ctx context.Context) (bool, error) {
	token, err := in.client.getToken(ctx, false)
	if err != nil {
		return false, err
	}
	gatewayURL, err := in.client.getGatewayURL(ctx)
	if err != nil {
		return false, err
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	ws, _, err := websocket.DefaultDialer.DialContext(dialCtx, gatewayURL, nil)
	cancelDial()
	if err != nil {
		return false, fmt.Errorf("gateway connect failed: %w", err)
	}
	in.writeMu.Lock()
	in.ws = ws
	in.writeMu.Unlock()

	var heartbeatStop chan struct{}
	var heartbeatDone chan struct{}
	stopHeartbeat := func() {
		if heartbeatStop != nil {
			close(heartbeatStop)
			<-heartbeatDone
			heartbeatStop = nil
		}
	}
	defer func() {
		stopHeartbeat()
		in.closeWS()
	}()

	var seqMu sync.Mutex
	var lastSeq int64
	connected := false
	defer func() {
		if connected {
			in.setOnline(false, "", "")
			a.emitBotDisconnected(in.botID, "connection closed")
		}
	}()

	for {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return connected, nil
			}
			return connected, fmt.Errorf("gateway read failed: %w", err)
		}
		var p gatewayPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			continue
		}
		switch p.Op {
		case 10: // Hello
			var hello gatewayHello
			_ = json.Unmarshal(p.D, &hello)
			if hello.HeartbeatInterval <= 0 {
				hello.HeartbeatInterval = 41250
			}
			stopHeartbeat()
			heartbeatStop = make(chan struct{})
			heartbeatDone = make(chan struct{})
			go func(interval time.Duration, stop <-chan struct{}, done chan struct{}) {
				defer close(done)
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-stop:
						return
					case <-ticker.C:
						seqMu.Lock()
						s := lastSeq
						seqMu.Unlock()
						_ = in.writeJSON(map[string]any{"op": 1, "d": s})
					}
				}
			}(time.Duration(hello.HeartbeatInterval)*time.Millisecond, heartbeatStop, heartbeatDone)
			identify := map[string]any{
				"op": 2,
				"d": map[string]any{
					"token":   "QQBot " + token,
					"intents": in.cfg.intents(),
					"shard":   []int{0, 1},
					"properties": map[string]string{
						"$os":      "linux",
						"$browser": "wzai",
						"$device":  "wzai",
					},
				},
			}
			if err := in.writeJSON(identify); err != nil {
				return false, fmt.Errorf("gateway identify failed: %w", err)
			}
		case 0: // Dispatch
			seqMu.Lock()
			lastSeq = p.S
			seqMu.Unlock()
			if p.T == "READY" {
				var ready gatewayReady
				if err := json.Unmarshal(p.D, &ready); err == nil {
					nickname := firstNonEmpty(ready.User.Username, in.cfg.Name)
					if !connected {
						connected = true
					}
					in.setOnline(true, ready.User.ID, nickname)
					a.emitBotConnected(in.botID, nickname)
				}
				continue
			}
			online, _, selfID := in.status()
			if !online {
				continue
			}
			if strings.EqualFold(p.T, "INTERACTION_CREATE") {
				ev, scene, ok := convertQQInteraction(p.D, selfID, in.botID, time.Now().Unix())
				if ok && ev != nil {
					if ev.EventID == "" {
						ev.EventID = p.ID
					}
					if scene != "" && ev.GroupID != "" {
						in.client.setScene(ev.GroupID, scene)
					}
					a.emitEvent(*ev)
				}
				continue
			}
			ev, scene, ok := convertQQEvent(p.T, p.D, selfID, in.botID, time.Now().Unix())
			if !ok || ev == nil {
				continue
			}
			if ev.EventID == "" {
				ev.EventID = p.ID
			}
			if scene != "" && ev.GroupID != "" {
				in.client.setScene(ev.GroupID, scene)
			}
			in.enrichQQEvent(ctx, ev)
			a.emitEvent(*ev)
		case 1: // Server heartbeat request
			seqMu.Lock()
			s := lastSeq
			seqMu.Unlock()
			_ = in.writeJSON(map[string]any{"op": 1, "d": s})
		case 7: // Reconnect
			return connected, fmt.Errorf("gateway requested reconnect")
		case 9: // Invalid session
			in.client.invalidateToken()
			return connected, fmt.Errorf("gateway invalid session")
		}
	}
}
