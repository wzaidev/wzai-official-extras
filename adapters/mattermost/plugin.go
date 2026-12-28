package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type platformConn interface {
	// run connects to the platform and serves events until ctx is cancelled or
	// the connection fails. It must emit bot_connected / bot_disconnected and
	// update info() state.
	run(ctx context.Context) error
	send(ctx context.Context, target MessageTarget, m *Message) (*SentMessage, error)
	api(ctx context.Context, action string, params map[string]any) (any, error)
	info() InstanceInfo
}

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []InstanceConfig
	conns     []*managedConn
	started   bool
}

type managedConn struct {
	cfg    InstanceConfig
	conn   platformConn
	cancel context.CancelFunc
	done   chan struct{}
	a      *pluginAdapter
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

func (a *pluginAdapter) emitEvent(ev *EventPayload) {
	if ev == nil {
		return
	}
	if ev.Adapter == "" {
		ev.Adapter = adapterName
	}
	if ev.Kind == "" {
		ev.Kind = "message"
	}
	if ev.Type == "" && ev.MessageType != "" {
		ev.Type = "message." + ev.MessageType
	}
	if ev.Time == 0 {
		ev.Time = time.Now().Unix()
	}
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
	if len(instances) == 0 {
		return fmt.Errorf("%s: no instances configured", adapterName)
	}
	a.mu.Lock()
	if a.started {
		a.mu.Unlock()
		return fmt.Errorf("%s: adapter already started", adapterName)
	}
	conns := make([]*managedConn, 0, len(instances))
	ctxs := make([]context.Context, 0, len(instances))
	for i := range instances {
		cfg := instances[i]
		ctx, cancel := context.WithCancel(context.Background())
		mc := &managedConn{
			cfg:    cfg,
			conn:   newPlatformConn(cfg, a),
			cancel: cancel,
			done:   make(chan struct{}),
			a:      a,
		}
		conns = append(conns, mc)
		ctxs = append(ctxs, ctx)
	}
	a.instances = instances
	a.conns = conns
	a.started = true
	a.mu.Unlock()

	a.queue.clear()
	for i, mc := range conns {
		go a.runInstance(ctxs[i], mc)
	}
	return nil
}

func (a *pluginAdapter) runInstance(ctx context.Context, mc *managedConn) {
	defer close(mc.done)
	for {
		if ctx.Err() != nil {
			return
		}
		err := mc.conn.run(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			a.emitLog(fmt.Sprintf("%s[%s]: %v", adapterName, mc.cfg.Name, err))
		}
		if !mc.cfg.reconnectEnabled() {
			return
		}
		timer := time.NewTimer(mc.cfg.reconnectInterval())
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	if !a.started && len(a.conns) == 0 {
		a.mu.Unlock()
		return []HostCall{}
	}
	a.started = false
	conns := append([]*managedConn(nil), a.conns...)
	a.conns = nil
	a.instances = nil
	a.mu.Unlock()

	// Drop pre-stop queued events so nothing stale is replayed after stop.
	a.queue.clear()
	for _, mc := range conns {
		if mc.cancel != nil {
			mc.cancel()
		}
	}
	done := make(chan struct{})
	go func() {
		for _, mc := range conns {
			<-mc.done
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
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
	conns := append([]*managedConn(nil), a.conns...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(conns))
	for _, mc := range conns {
		info := mc.conn.info()
		if info.Name == "" {
			info.Name = mc.cfg.Name
		}
		if info.Protocol == "" {
			info.Protocol = adapterName
		}
		out = append(out, info)
	}
	return out
}

func (a *pluginAdapter) connForBot(botID string) (platformConn, string, error) {
	a.mu.Lock()
	conns := append([]*managedConn(nil), a.conns...)
	a.mu.Unlock()
	if len(conns) == 0 {
		return nil, "", fmt.Errorf("%s: adapter not started", adapterName)
	}
	botID = strings.TrimSpace(botID)
	if botID != "" {
		for _, mc := range conns {
			info := mc.conn.info()
			if info.BotID == botID || mc.cfg.Name == botID {
				return mc.conn, mc.cfg.Name, nil
			}
		}
	}
	if len(conns) == 1 {
		return conns[0].conn, conns[0].cfg.Name, nil
	}
	if botID == "" {
		return nil, "", fmt.Errorf("%s: bot_id is required", adapterName)
	}
	return nil, "", fmt.Errorf("%s: unknown bot_id %q", adapterName, botID)
}

type sendRequest struct {
	BotID   string          `json:"bot_id"`
	Target  MessageTarget   `json:"target"`
	Message json.RawMessage `json:"message"`
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("%s: bad send payload: %w", adapterName, err)
	}
	m, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", adapterName, err)
	}
	if m == nil || len(m.Segments) == 0 {
		return nil, fmt.Errorf("%s: message is required", adapterName)
	}
	conn, _, err := a.connForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sent, err := conn.send(ctx, req.Target, m)
	if err != nil {
		return nil, err
	}
	if sent == nil {
		sent = &SentMessage{}
	}
	return sent, nil
}

type apiRequest struct {
	BotID  string          `json:"bot_id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("%s: bad api payload: %w", adapterName, err)
	}
	params := map[string]any{}
	if len(req.Params) > 0 && strings.TrimSpace(string(req.Params)) != "null" {
		_ = json.Unmarshal(req.Params, &params)
	}
	if strings.TrimSpace(req.Action) == "" {
		return nil, errors.New("action is required")
	}
	if req.Action == "get_status" || req.Action == "get_login_info" {
		conn, name, err := a.connForBot(req.BotID)
		if err != nil {
			return nil, err
		}
		info := conn.info()
		if info.Name == "" {
			info.Name = name
		}
		if info.Protocol == "" {
			info.Protocol = adapterName
		}
		res := map[string]any{
			"online":   info.Online,
			"bot_id":   info.BotID,
			"name":     info.Name,
			"nickname": info.Nickname,
			"url":      info.URL,
			"protocol": info.Protocol,
			"adapter":  adapterName,
		}
		if info.Uin != 0 {
			res["uin"] = info.Uin
		}
		if req.Action == "get_login_info" {
			res["user_id"] = info.BotID
			res["nick"] = info.Nickname
		}
		return res, nil
	}
	conn, _, err := a.connForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return conn.api(ctx, req.Action, params)
}
