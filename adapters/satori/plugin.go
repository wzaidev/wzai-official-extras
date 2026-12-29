package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []InstanceConfig
	clients   []*satoriClient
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
		return errors.New("satori: adapter already started")
	}
	a.queue.clear()
	clients := make([]*satoriClient, 0, len(instances))
	for _, cfg := range instances {
		cfg := cfg
		c := newSatoriClient(cfg)
		c.onLog = a.emitLog
		c.onEvent = a.emitEvent
		c.onConnected = a.emitBotConnected
		c.onDisconnected = a.emitBotDisconnected
		clients = append(clients, c)
	}
	a.instances = instances
	a.clients = clients
	a.started = true
	a.stopped = false
	a.mu.Unlock()
	for _, c := range clients {
		go c.run()
	}
	return nil
}

func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	a.stopped = true
	a.started = false
	clients := append([]*satoriClient(nil), a.clients...)
	a.clients = nil
	a.mu.Unlock()

	a.queue.clear()
	for _, c := range clients {
		for _, botID := range c.ActiveBots() {
			a.emitBotDisconnected(botID, reason)
		}
		c.stop()
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, c := range clients {
		for time.Now().Before(deadline) && c.IsOnline() {
			time.Sleep(10 * time.Millisecond)
		}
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
	clients := append([]*satoriClient(nil), a.clients...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(instances))
	for i, cfg := range instances {
		info := InstanceInfo{
			Name:     cfg.Name,
			Protocol: adapterName,
			URL:      cfg.Endpoint,
		}
		if i < len(clients) {
			c := clients[i]
			info.Online = c.IsOnline()
			if login := c.FirstLogin(); login.userID() != "" {
				info.BotID = login.userID()
				info.Nickname = login.nickname()
			}
			if bots := c.ActiveBots(); len(bots) > 0 {
				info.BotID = bots[0]
			}
		}
		out = append(out, info)
	}
	return out
}

func (a *pluginAdapter) clientForBot(botID string) (*satoriClient, error) {
	a.mu.Lock()
	clients := append([]*satoriClient(nil), a.clients...)
	a.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if len(clients) == 0 {
		return nil, errors.New("satori: adapter not started")
	}
	if botID != "" {
		for _, c := range clients {
			for _, l := range c.Logins() {
				if l.userID() == botID {
					return c, nil
				}
			}
		}
	}
	if len(clients) == 1 {
		return clients[0], nil
	}
	if botID == "" {
		return nil, errors.New("satori: bot_id is required")
	}
	return nil, fmt.Errorf("satori: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("satori: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("satori: %w", err)
	}
	c, err := a.clientForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	botID := strings.TrimSpace(req.BotID)
	if botID == "" {
		botID = c.FirstLogin().userID()
	}
	content, resources, err := buildSatoriOutbound(c, botID, msg)
	if err != nil {
		return nil, err
	}
	if content == "" {
		return nil, errors.New("satori: message content is empty")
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
	var channelID string
	switch targetType {
	case "group":
		channelID = strings.TrimSpace(target.GroupID)
	case "private":
		uid := strings.TrimSpace(target.UserID)
		if uid == "" {
			return nil, errors.New("satori: target user_id is required")
		}
		channelID = c.privateChannel(botID, uid)
		if channelID == "" {
			channelID = c.resolvePrivateChannel(botID, uid)
		}
		if channelID == "" {
			channelID = uid
		}
	default:
		return nil, fmt.Errorf("satori: unsupported target type %q", target.Type)
	}
	if channelID == "" {
		return nil, fmt.Errorf("satori: target %s id is required", targetType)
	}
	return c.sendMessageWithResources(targetType, channelID, content, resources, botID)
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("satori: bad api payload: %w", err)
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
		login := c.FirstLogin()
		botID := login.userID()
		if bots := c.ActiveBots(); len(bots) > 0 {
			botID = bots[0]
		}
		return map[string]any{
			"adapter":  adapterName,
			"online":   c.IsOnline(),
			"status":   map[bool]string{true: "online", false: "offline"}[c.IsOnline()],
			"bot_id":   botID,
			"nickname": login.nickname(),
		}, nil
	case "get_login_info":
		botID := strings.TrimSpace(toStr(params["bot_id"]))
		if botID == "" {
			botID = req.BotID
		}
		login := c.LoginForBot(botID)
		return map[string]any{
			"user_id":  login.userID(),
			"nickname": login.nickname(),
			"platform": login.Platform,
		}, nil
	case "delete_msg":
		msgID := strings.TrimSpace(toStr(params["message_id"]))
		if msgID == "" {
			msgID = strings.TrimSpace(toStr(params["id"]))
		}
		if msgID == "" {
			return nil, errors.New("satori: delete_msg requires message_id")
		}
		if err := c.deleteMessage(msgID, req.BotID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "get_guild":
		guild, cached, err := c.getGuild(req.BotID, toStr(params["guild_id"]))
		if err != nil {
			return nil, err
		}
		return map[string]any{"guild": guild, "cached": cached}, nil
	case "get_guild_members":
		members, cached, err := c.listGuildMembers(req.BotID, toStr(params["guild_id"]))
		if err != nil {
			return nil, err
		}
		return map[string]any{"members": members, "cached": cached}, nil
	case "get_guild_member":
		member, cached, err := c.guildMember(req.BotID, toStr(params["guild_id"]), toStr(params["user_id"]))
		if err != nil {
			return nil, err
		}
		return map[string]any{"member": member, "cached": cached}, nil
	default:
		return nil, fmt.Errorf("satori: unsupported api action %q", req.Action)
	}
}
