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
)

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []InstanceConfig
	clients   []*kookClient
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
		return errors.New("kook: adapter already started")
	}
	a.queue.clear()
	clients := make([]*kookClient, 0, len(instances))
	for _, cfg := range instances {
		cfg := cfg
		c := newKookClient(cfg)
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
	clients := append([]*kookClient(nil), a.clients...)
	a.clients = nil
	a.mu.Unlock()

	a.queue.clear()
	for _, c := range clients {
		if c.IsOnline() {
			a.emitBotDisconnected(c.BotID(), reason)
		}
		c.stop()
	}
	// Give readers a brief moment to finish; they check stopped() and do not
	// emit a second disconnect after the explicitly queued one above.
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
	clients := append([]*kookClient(nil), a.clients...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(instances))
	for i, cfg := range instances {
		info := InstanceInfo{
			Name:     cfg.Name,
			Protocol: adapterName,
			URL:      cfg.APIBaseURL,
		}
		if i < len(clients) {
			c := clients[i]
			info.BotID = c.BotID()
			info.Nickname = c.Nickname()
			info.Online = c.IsOnline()
		}
		out = append(out, info)
	}
	return out
}

func (a *pluginAdapter) clientForBot(botID string) (*kookClient, error) {
	a.mu.Lock()
	clients := append([]*kookClient(nil), a.clients...)
	a.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if len(clients) == 0 {
		return nil, errors.New("kook: adapter not started")
	}
	if botID != "" {
		for _, c := range clients {
			if c.BotID() == botID {
				return c, nil
			}
		}
	}
	if len(clients) == 1 {
		return clients[0], nil
	}
	if botID == "" {
		return nil, errors.New("kook: bot_id is required")
	}
	return nil, fmt.Errorf("kook: unknown bot_id %q", botID)
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("kook: bad send payload: %w", err)
	}
	cardJSON, hasCard, cardErr := extractKookCard(req.Message, nil)
	var msg *Message
	if hasCard {
		if cardErr != nil {
			return nil, cardErr
		}
		msg = &Message{}
	} else {
		var err error
		msg, err = parseOutgoingMessage(req.Message)
		if err != nil {
			return nil, fmt.Errorf("kook: %w", err)
		}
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
	chatCode := strings.TrimSpace(target.ChatCode)
	var endpoint string
	switch targetType {
	case "group":
		targetID = strings.TrimSpace(target.GroupID)
		endpoint = "/api/v3/message/create"
	case "private":
		targetID = strings.TrimSpace(target.UserID)
		endpoint = "/api/v3/direct-message/create"
	default:
		return nil, fmt.Errorf("kook: unsupported target type %q", target.Type)
	}
	if targetID == "" && !(targetType == "private" && chatCode != "") {
		return nil, fmt.Errorf("kook: target %s id is required", targetType)
	}
	if !hasCard {
		cardJSON, hasCard, err = extractKookCard(req.Message, msg)
		if err != nil {
			return nil, err
		}
	}
	content, quoteID, err := buildKookOutboundContent(c, msg)
	if err != nil {
		return nil, err
	}
	if !hasCard && content == "" && quoteID == "" {
		return nil, errors.New("kook: message content is empty")
	}
	body := map[string]any{
		"type": 9, // KMarkdown
	}
	if targetID != "" {
		body["target_id"] = targetID
	}
	if targetType == "private" && chatCode != "" {
		body["chat_code"] = chatCode
	}
	if hasCard {
		body["content"] = cardJSON
		body["type"] = 10 // Card
	} else {
		body["content"] = content
	}
	if quoteID != "" {
		body["quote"] = quoteID
		body["reply_msg_id"] = quoteID
	}
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			MsgID string `json:"msg_id"`
		} `json:"data"`
	}
	if err := kookPostJSON(c.cfg.APIBaseURL, endpoint, c.cfg.Token, body, &out); err != nil {
		return nil, err
	}
	if out.Code != 0 {
		return nil, fmt.Errorf("kook: send failed code=%d message=%s", out.Code, out.Message)
	}
	id := out.Data.MsgID
	if id == "" {
		id = fmt.Sprintf("kook-%d", time.Now().UnixNano())
	}
	return &SentMessage{MessageID: id}, nil
}

func buildKookContent(m *Message) (string, string, error) {
	var b strings.Builder
	quoteID := ""
	for _, s := range m.Segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			uid := strings.TrimSpace(s.Data["qq"])
			if uid == "" {
				uid = strings.TrimSpace(s.Data["user_id"])
			}
			if uid == "all" {
				b.WriteString("(met)all(met)")
			} else if uid != "" {
				b.WriteString("(met)" + uid + "(met)")
			} else if name := s.Data["name"]; name != "" {
				b.WriteString("@" + name)
			}
		case "image":
			ref := SegmentFile(s)
			if ref == "" {
				b.WriteString("[image]")
			} else {
				b.WriteString(ref)
			}
		case "reply":
			quoteID = strings.TrimSpace(s.Data["id"])
			if quoteID == "" {
				quoteID = strings.TrimSpace(s.Data["message_id"])
			}
		default:
			// Unsupported segments are rendered as text placeholders.
			if t := strings.TrimSpace(s.Type); t != "" {
				b.WriteString("[" + t + "]")
			}
		}
	}
	return strings.TrimSpace(b.String()), quoteID, nil
}

func kookPostJSON(baseURL, path, token string, payload any, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bot "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("kook: POST %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("kook: decode POST %s: %w", path, err)
		}
	}
	return nil
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("kook: bad api payload: %w", err)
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
			"bot_id":   c.BotID(),
			"nickname": c.Nickname(),
		}, nil
	case "get_login_info":
		return map[string]any{
			"user_id":  c.BotID(),
			"nickname": c.Nickname(),
			"username": c.Username(),
		}, nil
	case "delete_msg":
		msgID := strings.TrimSpace(toStr(params["message_id"]))
		if msgID == "" {
			msgID = strings.TrimSpace(toStr(params["msg_id"]))
		}
		if msgID == "" {
			return nil, errors.New("kook: delete_msg requires message_id")
		}
		var out struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if err := kookPostJSON(c.cfg.APIBaseURL, "/api/v3/message/delete", c.cfg.Token, map[string]any{"msg_id": msgID}, &out); err != nil {
			return nil, err
		}
		if out.Code != 0 {
			return nil, fmt.Errorf("kook: delete_msg failed code=%d message=%s", out.Code, out.Message)
		}
		return map[string]any{"ok": true}, nil
	case "get_guild_roles":
		guildID := strings.TrimSpace(toStr(params["guild_id"]))
		roles, cached, err := c.guildRoles(guildID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"guild_id": guildID, "roles": roles, "cached": cached}, nil
	case "get_guild_member":
		return c.guildMember(toStr(params["guild_id"]), toStr(params["user_id"]))
	default:
		return nil, fmt.Errorf("kook: unsupported api action %q", req.Action)
	}
}
