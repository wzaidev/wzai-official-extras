package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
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

type webhookInstance struct {
	cfg    InstanceConfig
	botID  string
	client *qqClient
	owner  *pluginAdapter

	listener net.Listener
	server   *http.Server
	ctxDone  chan struct{}
	wg       sync.WaitGroup

	mu       sync.Mutex
	online   bool
	nickname string
	selfID   string

	dedupMu sync.Mutex
	seen    map[string]time.Time
}

func newWebhookInstance(cfg InstanceConfig, owner *pluginAdapter) *webhookInstance {
	return &webhookInstance{
		cfg:      cfg,
		botID:    cfg.botID(),
		client:   newQQClient(InstanceConfig{Name: cfg.Name, AppID: cfg.AppID, AppSecret: cfg.AppSecret, Sandbox: cfg.Sandbox, BotID: cfg.BotID, MediaMaxBytes: cfg.MediaMaxBytes, ProfileCacheSeconds: cfg.ProfileCacheSeconds}),
		owner:    owner,
		nickname: cfg.botID(),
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

func (in *webhookInstance) status() (online bool, nickname, selfID string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.online, in.nickname, in.selfID
}

func (in *webhookInstance) setOnline(online bool, selfID, nickname string) {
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

func (in *webhookInstance) address() string {
	if in.listener == nil {
		return ""
	}
	return in.listener.Addr().String()
}

type pluginAdapter struct {
	queue *emitQueue

	mu        sync.Mutex
	instances []*webhookInstance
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
		return errors.New("qqofficial_webhook: adapter already started")
	}
	a.mu.Unlock()

	created := make([]*webhookInstance, 0, len(configs))
	cleanup := func() {
		for _, in := range created {
			if in.listener != nil {
				_ = in.listener.Close()
			}
		}
	}
	for _, cfg := range configs {
		in := newWebhookInstance(cfg, a)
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
		created = append(created, in)
	}

	a.queue.clear()
	a.mu.Lock()
	a.instances = created
	a.started = true
	a.mu.Unlock()

	for _, in := range created {
		in.setOnline(true, "", in.cfg.botID())
		a.emitBotConnected(in.botID, in.cfg.botID())
		in.ctxDone = make(chan struct{})
		in.wg.Add(2)
		go in.serve(a)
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
	instances := append([]*webhookInstance(nil), a.instances...)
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

func (a *pluginAdapter) instanceForBot(botID string) (*webhookInstance, error) {
	a.mu.Lock()
	instances := append([]*webhookInstance(nil), a.instances...)
	a.mu.Unlock()
	if len(instances) == 0 {
		return nil, errors.New("qqofficial_webhook: adapter not started")
	}
	botID = strings.TrimSpace(botID)
	if botID != "" {
		for _, in := range instances {
			if in.botID == botID {
				return in, nil
			}
		}
		return nil, fmt.Errorf("qqofficial_webhook: unknown bot_id %q", botID)
	}
	if len(instances) == 1 {
		return instances[0], nil
	}
	return nil, errors.New("qqofficial_webhook: bot_id is required")
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("qqofficial_webhook: bad send payload: %w", err)
	}
	msg, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, fmt.Errorf("qqofficial_webhook: %w", err)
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
		return nil, fmt.Errorf("qqofficial_webhook: bad api payload: %w", err)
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
			"address":   in.address(),
			"path":      in.cfg.Path,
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
			return nil, errors.New("qqofficial_webhook: download_attachment requires params.url")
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
		return nil, errors.New("qqofficial_webhook: delete_msg is not supported by the QQ official API")
	default:
		return nil, fmt.Errorf("qqofficial_webhook: unsupported action %q", req.Action)
	}
}
