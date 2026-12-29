package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []InstanceConfig
	clients   []*webchatClient
	started   bool
	stopped   bool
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
	if a.started && !a.stopped {
		a.mu.Unlock()
		return errors.New("webchat: adapter already started")
	}
	a.mu.Unlock()
	a.queue.clear()
	clients := make([]*webchatClient, 0, len(instances))
	for _, cfg := range instances {
		cfg := cfg
		c := newWebchatClient(cfg)
		c.onLog = a.emitLog
		c.onEvent = a.emitEvent
		if err := c.startListener(); err != nil {
			for _, prev := range clients {
				prev.stop()
			}
			return err
		}
		clients = append(clients, c)
	}
	a.mu.Lock()
	a.instances = instances
	a.clients = clients
	a.started = true
	a.stopped = false
	a.mu.Unlock()
	for _, c := range clients {
		a.emitBotConnected(c.cfg.Name, c.cfg.Name)
		go c.serve()
	}
	return nil
}

func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	a.stopped = true
	a.started = false
	clients := append([]*webchatClient(nil), a.clients...)
	a.clients = nil
	a.mu.Unlock()

	a.queue.clear()
	for _, c := range clients {
		if c.IsOnline() {
			a.emitBotDisconnected(c.cfg.Name, reason)
		}
		c.stop()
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
	instances := append([]InstanceConfig(nil), a.instances...)
	clients := append([]*webchatClient(nil), a.clients...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(instances))
	for i, cfg := range instances {
		info := InstanceInfo{
			Name:     cfg.Name,
			BotID:    cfg.Name,
			Nickname: cfg.Name,
			Protocol: adapterName,
			URL:      fmt.Sprintf("http://%s:%d", cfg.Host, cfg.Port),
		}
		if i < len(clients) {
			c := clients[i]
			info.Online = c.IsOnline()
			info.URL = c.URL()
		}
		out = append(out, info)
	}
	return out
}

func (a *pluginAdapter) clientForBot(botID string) (*webchatClient, error) {
	a.mu.Lock()
	clients := append([]*webchatClient(nil), a.clients...)
	a.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if len(clients) == 0 {
		return nil, errors.New("webchat: adapter not started")
	}
	if botID != "" {
		for _, c := range clients {
			if c.cfg.Name == botID {
				return c, nil
			}
		}
	}
	if len(clients) == 1 {
		return clients[0], nil
	}
	if botID == "" {
		return nil, errors.New("webchat: bot_id is required")
	}
	return nil, fmt.Errorf("webchat: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("webchat: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("webchat: %w", err)
	}
	c, err := a.clientForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	return c.sendReply(req.Target, msg, ""), nil
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("webchat: bad api payload: %w", err)
	}
	c, err := a.clientForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	params := map[string]any{}
	if len(req.Params) > 0 && strings.TrimSpace(string(req.Params)) != "null" {
		_ = json.Unmarshal(req.Params, &params)
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "get_status":
		return map[string]any{
			"adapter":  adapterName,
			"online":   c.IsOnline(),
			"status":   map[bool]string{true: "online", false: "offline"}[c.IsOnline()],
			"bot_id":   c.cfg.Name,
			"nickname": c.cfg.Name,
			"url":      c.URL(),
			"clients":  c.hub.count(),
		}, nil
	case "get_login_info":
		return map[string]any{
			"user_id":  c.cfg.Name,
			"nickname": c.cfg.Name,
		}, nil
	case "delete_msg":
		msgID := strings.TrimSpace(toStr(params["message_id"]))
		if msgID == "" {
			msgID = strings.TrimSpace(toStr(params["id"]))
		}
		if msgID == "" {
			return nil, errors.New("webchat: delete_msg requires message_id")
		}
		deleted := c.deleteHistoryMessage(msgID)
		return map[string]any{"ok": true, "deleted": deleted, "message_id": msgID}, nil
	case "stream_chunk", "stream_delta":
		event := c.broadcastStreamChunk(params)
		return map[string]any{"ok": true, "event": event}, nil
	default:
		return nil, fmt.Errorf("webchat: unsupported api action %q", req.Action)
	}
}
