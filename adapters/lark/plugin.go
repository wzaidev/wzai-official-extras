package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

type InstanceInfo struct {
	Name     string `json:"name,omitempty"`
	BotID    string `json:"bot_id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	Online   bool   `json:"online"`
}

type larkInstance struct {
	cfg    InstanceConfig
	botID  string
	client *larkClient
	owner  *pluginAdapter

	listener net.Listener
	server   *http.Server
	ctxDone  chan struct{}
	wg       sync.WaitGroup

	mu       sync.Mutex
	online   bool
	nickname string
	openID   string

	dedupMu sync.Mutex
	seen    map[string]time.Time

	ws *larkWSConn
}

func newLarkInstance(cfg InstanceConfig, owner *pluginAdapter) *larkInstance {
	return &larkInstance{
		cfg:      cfg,
		botID:    cfg.botID(),
		client:   newLarkClient(cfg),
		owner:    owner,
		nickname: cfg.botID(),
		openID:   cfg.BotOpenID,
		seen:     map[string]time.Time{},
	}
}

func contextWithCancel(done <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func ctxDoneClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func (in *larkInstance) status() (online bool, nickname, openID string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.online, in.nickname, in.openID
}

func (in *larkInstance) setOnline(online bool, openID, nickname string) {
	in.mu.Lock()
	in.online = online
	if openID != "" {
		in.openID = openID
	}
	if nickname != "" {
		in.nickname = nickname
	}
	in.mu.Unlock()
}

func (in *larkInstance) setIdentity(openID, nickname string) {
	in.mu.Lock()
	if openID != "" {
		in.openID = openID
	}
	if nickname != "" {
		in.nickname = nickname
	}
	in.mu.Unlock()
}

func (in *larkInstance) address() string {
	if in.listener == nil {
		return ""
	}
	return in.listener.Addr().String()
}

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*larkInstance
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
		return errors.New("lark: adapter already started")
	}
	a.mu.Unlock()

	created := make([]*larkInstance, 0, len(configs))
	cleanup := func() {
		for _, in := range created {
			if in.listener != nil {
				_ = in.listener.Close()
			}
		}
	}
	for _, cfg := range configs {
		in := newLarkInstance(cfg, a)
		if cfg.webhookEnabled() {
			ln, err := net.Listen("tcp", cfg.listenAddr())
			if err != nil {
				cleanup()
				return fmt.Errorf("%s: listen %s: %w", adapterName, cfg.listenAddr(), err)
			}
			in.listener = ln
			in.server = &http.Server{
				Handler:           http.HandlerFunc(in.handleWebhook),
				ReadHeaderTimeout: 10 * time.Second,
				ReadTimeout:       15 * time.Second,
				WriteTimeout:      15 * time.Second,
				IdleTimeout:       60 * time.Second,
				MaxHeaderBytes:    64 << 10,
			}
		}
		created = append(created, in)
	}

	a.queue.clear()
	a.mu.Lock()
	a.instances = created
	a.started = true
	a.mu.Unlock()

	for _, in := range created {
		in.setOnline(true, in.cfg.BotOpenID, in.cfg.botID())
		a.emitBotConnected(in.botID, in.cfg.botID())
		in.ctxDone = make(chan struct{})
		if in.cfg.webhookEnabled() {
			in.wg.Add(1)
			go in.serve(a)
		}
		if in.cfg.socketEnabled() {
			in.wg.Add(1)
			go in.wsLoop(a, in.ctxDone)
		}
		in.wg.Add(1)
		go in.loginLoop(a, in.ctxDone)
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
		if in.ctxDone != nil {
			close(in.ctxDone)
		}
		in.closeWS()
		if in.server != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = in.server.Shutdown(ctx)
			cancel()
		}
		if in.listener != nil {
			_ = in.listener.Close()
		}
	}
	for _, in := range instances {
		in.wg.Wait()
		online, _, _ := in.status()
		if online {
			in.setOnline(false, "", "")
			a.emitBotDisconnected(in.botID, reason)
		}
	}
	return a.queue.drain()
}

func (a *pluginAdapter) Poll() []HostCall {
	return a.queue.drain()
}

func (a *pluginAdapter) Instances() []InstanceInfo {
	a.mu.Lock()
	instances := append([]*larkInstance(nil), a.instances...)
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

func (a *pluginAdapter) instanceForBot(botID string) (*larkInstance, error) {
	a.mu.Lock()
	instances := append([]*larkInstance(nil), a.instances...)
	a.mu.Unlock()
	if len(instances) == 0 {
		return nil, errors.New("lark: adapter not started")
	}
	botID = strings.TrimSpace(botID)
	if botID != "" {
		for _, in := range instances {
			if in.botID == botID {
				return in, nil
			}
		}
		return nil, fmt.Errorf("lark: unknown bot_id %q", botID)
	}
	if len(instances) == 1 {
		return instances[0], nil
	}
	return nil, errors.New("lark: bot_id is required")
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("lark: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("lark: %w", err)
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
		return nil, fmt.Errorf("lark: bad api payload: %w", err)
	}
	in, err := a.instanceForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	online, nickname, openID := in.status()
	params := map[string]any{}
	if len(req.Params) > 0 && strings.TrimSpace(string(req.Params)) != "null" {
		_ = json.Unmarshal(req.Params, &params)
	}
	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "get_status":
		return map[string]any{
			"ok":              true,
			"bot_id":          in.botID,
			"name":            in.cfg.Name,
			"protocol":        adapterName,
			"online":          online,
			"connected":       online,
			"address":         in.address(),
			"path":            in.cfg.Path,
			"domain":          in.cfg.domainURL(),
			"connection_mode": in.cfg.connectionMode(),
		}, nil
	case "get_login_info", "get_bot_info":
		return map[string]any{
			"bot_id":   in.botID,
			"user_id":  openID,
			"nickname": nickname,
			"app_id":   in.cfg.AppID,
			"online":   online,
		}, nil
	case "download_resource", "download_message_resource":
		messageID := firstNonEmpty(strVal(params, "message_id"), strVal(params, "messageId"))
		fileKey := firstNonEmpty(strVal(params, "file_key"), strVal(params, "fileKey"))
		rt := firstNonEmpty(strVal(params, "type"), strVal(params, "resource_type"))
		if rt == "" {
			rt = "file"
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		raw, mime, err := in.client.downloadMessageResource(ctx, messageID, fileKey, rt)
		if err != nil {
			return nil, err
		}
		result := map[string]any{
			"ok":         true,
			"message_id": messageID,
			"file_key":   fileKey,
			"size":       len(raw),
			"mime":       mime,
			"base64":     base64.StdEncoding.EncodeToString(raw),
		}
		if dir := in.cfg.DownloadDir; dir != "" {
			save := true
			if v, ok := params["save"].(bool); ok {
				save = v
			}
			if save {
				name := firstNonEmpty(strVal(params, "name"), sanitizeDownloadName(fileKey))
				saved, err := saveDownloadedResource(dir, name, raw)
				if err != nil {
					return nil, err
				}
				result["saved_path"] = saved
			}
		}
		return result, nil
	case "get_user_info", "get_user":
		userID := firstNonEmpty(strVal(params, "user_id"), strVal(params, "open_id"), strVal(params, "openId"), strVal(params, "id"))
		force := false
		if v, ok := params["force"].(bool); ok {
			force = v
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		name, err := in.client.getUserName(ctx, userID, force)
		if err != nil {
			return map[string]any{
				"user_id":  userID,
				"nickname": fallbackLarkNickname(userID),
				"resolved": false,
				"error":    err.Error(),
			}, nil
		}
		return map[string]any{
			"user_id":  userID,
			"nickname": name,
			"resolved": true,
		}, nil
	case "delete_msg":
		messageID := strings.TrimSpace(strVal(params, "message_id"))
		if messageID == "" {
			messageID = strings.TrimSpace(strVal(params, "messageId"))
		}
		if messageID == "" {
			return nil, errors.New("lark: delete_msg requires params.message_id")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := in.client.doAPI(ctx, http.MethodDelete, "/open-apis/im/v1/messages/"+urlPathEscape(messageID), nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "message_id": messageID}, nil
	default:
		return nil, fmt.Errorf("lark: unsupported action %q", req.Action)
	}
}
