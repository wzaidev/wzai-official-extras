package main

import (
	"encoding/base64"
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
	clients   []*lineClient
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
		return errors.New("line: adapter already started")
	}
	a.mu.Unlock()
	a.queue.clear()
	clients := make([]*lineClient, 0, len(instances))
	for _, cfg := range instances {
		cfg := cfg
		c := newLineClient(cfg)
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
	clients := append([]*lineClient(nil), a.clients...)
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
	clients := append([]*lineClient(nil), a.clients...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(instances))
	for i, cfg := range instances {
		info := InstanceInfo{
			Name:     cfg.Name,
			BotID:    cfg.Name,
			Nickname: cfg.Name,
			Protocol: adapterName,
			URL:      fmt.Sprintf("http://%s:%d%s", cfg.Host, cfg.Port, cfg.Path),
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

func (a *pluginAdapter) clientForBot(botID string) (*lineClient, error) {
	a.mu.Lock()
	clients := append([]*lineClient(nil), a.clients...)
	a.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if len(clients) == 0 {
		return nil, errors.New("line: adapter not started")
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
		return nil, errors.New("line: bot_id is required")
	}
	return nil, fmt.Errorf("line: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("line: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("line: %w", err)
	}
	c, err := a.clientForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	target := req.Target
	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	if targetType == "" {
		if target.GroupID != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	var targetID string
	switch targetType {
	case "group":
		targetID = strings.TrimSpace(target.GroupID)
	case "private":
		targetID = strings.TrimSpace(target.UserID)
	default:
		return nil, fmt.Errorf("line: unsupported target type %q", target.Type)
	}
	if targetID == "" {
		return nil, fmt.Errorf("line: target %s id is required", targetType)
	}
	messages := buildLineMessages(msg)
	if len(messages) == 0 {
		return nil, errors.New("line: message content is empty")
	}
	return c.sendMessages(c.cfg.Name, targetID, req.ReplyToken, messages)
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("line: bad api payload: %w", err)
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
			"webhook":  c.URL(),
		}, nil
	case "get_login_info":
		info, err := c.getLoginInfo()
		if err != nil {
			return nil, err
		}
		return info, nil
	case "get_profile":
		userID := strings.TrimSpace(toStr(params["user_id"]))
		if userID == "" {
			userID = strings.TrimSpace(toStr(params["userId"]))
		}
		if userID == "" {
			return nil, errors.New("line: get_profile requires user_id")
		}
		return c.getProfile(userID)
	case "get_message_content":
		msgID := strings.TrimSpace(toStr(params["message_id"]))
		if msgID == "" {
			msgID = strings.TrimSpace(toStr(params["id"]))
		}
		if msgID == "" {
			return nil, errors.New("line: get_message_content requires message_id")
		}
		data, mime, err := c.getMessageContent(msgID)
		if err != nil {
			return nil, err
		}
		saved, err := c.persistMedia(msgID, mime, data)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"message_id": msgID,
			"mime":       mime,
			"size":       len(data),
			"saved_path": saved,
			"data":       base64.StdEncoding.EncodeToString(data),
		}, nil
	case "delete_msg":
		return nil, errors.New("line: delete_msg is not supported by LINE Messaging API")
	default:
		return nil, fmt.Errorf("line: unsupported api action %q", req.Action)
	}
}
