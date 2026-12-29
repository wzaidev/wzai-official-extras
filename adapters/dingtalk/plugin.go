package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type InstanceInfo struct {
	Name     string `json:"name,omitempty"`
	BotID    string `json:"bot_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Online   bool   `json:"online"`
}

type dingtalkInstance struct {
	cfg    InstanceConfig
	botID  string
	client *dingtalkClient

	mu       sync.Mutex
	online   bool
	nickname string
	selfID   string
	ws       *websocket.Conn
	writeMu  sync.Mutex
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

func newDingtalkInstance(cfg InstanceConfig) *dingtalkInstance {
	return &dingtalkInstance{
		cfg:      cfg,
		botID:    cfg.botID(),
		client:   newDingtalkClient(cfg),
		nickname: cfg.botID(),
	}
}

func (in *dingtalkInstance) writeJSON(v any) error {
	in.writeMu.Lock()
	defer in.writeMu.Unlock()
	ws := in.ws
	if ws == nil {
		return errors.New("websocket is not connected")
	}
	_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return ws.WriteJSON(v)
}

func (in *dingtalkInstance) closeWS() {
	in.writeMu.Lock()
	ws := in.ws
	in.ws = nil
	in.writeMu.Unlock()
	if ws != nil {
		_ = ws.Close()
	}
}

func (in *dingtalkInstance) status() (online bool, nickname, selfID string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.online, in.nickname, in.selfID
}

func (in *dingtalkInstance) setOnline(online bool, selfID, nickname string) {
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

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*dingtalkInstance
	started   bool
}

func newPluginAdapter() *pluginAdapter {
	return &pluginAdapter{queue: newEmitQueue()}
}

func (a *pluginAdapter) emitLog(msg string) {
	a.queue.push("adapter.emit", map[string]any{"action": "log", "msg": msg})
}

func (a *pluginAdapter) emitBotConnected(botID, nickname string) {
	a.queue.push("adapter.emit", map[string]any{"action": "bot_connected", "bot_id": botID, "nickname": nickname})
}

func (a *pluginAdapter) emitBotDisconnected(botID, reason string) {
	a.queue.push("adapter.emit", map[string]any{"action": "bot_disconnected", "bot_id": botID, "reason": reason})
}

func (a *pluginAdapter) emitEvent(ev EventPayload) {
	a.queue.push("adapter.emit", map[string]any{"action": "event", "event": ev})
}

func (a *pluginAdapter) Start(payload []byte) error {
	configs, err := parseConfigPayload(string(payload))
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.started {
		a.mu.Unlock()
		return errors.New("dingtalk: adapter already started")
	}
	a.mu.Unlock()

	created := make([]*dingtalkInstance, 0, len(configs))
	for _, cfg := range configs {
		created = append(created, newDingtalkInstance(cfg))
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
		go func(in *dingtalkInstance, ctx context.Context) {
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
	instances := append([]*dingtalkInstance(nil), a.instances...)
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

func (a *pluginAdapter) instanceForBot(botID string) (*dingtalkInstance, error) {
	a.mu.Lock()
	instances := append([]*dingtalkInstance(nil), a.instances...)
	a.mu.Unlock()
	if len(instances) == 0 {
		return nil, errors.New("dingtalk: adapter not started")
	}
	botID = strings.TrimSpace(botID)
	if botID != "" {
		for _, in := range instances {
			if in.botID == botID {
				return in, nil
			}
		}
		return nil, fmt.Errorf("dingtalk: unknown bot_id %q", botID)
	}
	if len(instances) == 1 {
		return instances[0], nil
	}
	return nil, errors.New("dingtalk: bot_id is required")
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("dingtalk: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("dingtalk: %w", err)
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
		return nil, fmt.Errorf("dingtalk: bad api payload: %w", err)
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
			"ok":         true,
			"bot_id":     in.botID,
			"name":       in.cfg.Name,
			"protocol":   adapterName,
			"online":     online,
			"connected":  online,
			"robot_code": in.cfg.robotCode(),
		}, nil
	case "download_media", "download_robot_media":
		code := firstNonEmpty(dingtalkStrParam(params, "download_code"), dingtalkStrParam(params, "downloadCode"))
		fileKey := firstNonEmpty(dingtalkStrParam(params, "file_key"), dingtalkStrParam(params, "fileKey"))
		robotCode := firstNonEmpty(dingtalkStrParam(params, "robot_code"), dingtalkStrParam(params, "robotCode"), in.cfg.robotCode())
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		downloadURL, err := in.client.downloadRobotMediaURL(ctx, code, fileKey, robotCode)
		if err != nil {
			return nil, err
		}
		result := map[string]any{"ok": true, "url": downloadURL, "download_url": downloadURL}
		if dingtalkBoolParam(params, "include_bytes", true) || dingtalkBoolParam(params, "include_base64", true) {
			raw, mime, err := in.client.fetchMediaURL(ctx, downloadURL, in.cfg.mediaMaxBytes())
			if err != nil {
				return nil, err
			}
			result["size"] = len(raw)
			result["mime"] = mime
			result["base64"] = base64.StdEncoding.EncodeToString(raw)
		}
		return result, nil
	case "get_login_info":
		return map[string]any{
			"bot_id":     in.botID,
			"user_id":    firstNonEmpty(selfID, in.cfg.ClientID),
			"nickname":   nickname,
			"robot_code": in.cfg.robotCode(),
			"online":     online,
		}, nil
	case "delete_msg":
		return nil, errors.New("dingtalk: delete_msg is not supported by the DingTalk robot API")
	default:
		return nil, fmt.Errorf("dingtalk: unsupported action %q", req.Action)
	}
}

func (in *dingtalkInstance) run(a *pluginAdapter, ctx context.Context) {
	baseDelay := time.Duration(in.cfg.reconnectInterval()) * time.Second
	if baseDelay <= 0 {
		baseDelay = 10 * time.Second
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
			a.emitLog(fmt.Sprintf("dingtalk[%s]: %v", in.cfg.Name, err))
		}
		if !in.cfg.reconnectEnabled() {
			return
		}
		if connected && time.Since(started) > 300*time.Second {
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
		if delay > 300*time.Second {
			delay = 300 * time.Second
		}
	}
}
