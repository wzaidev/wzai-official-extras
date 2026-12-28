package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// pluginAdapter owns every configured gooq instance for this plugin library.
// Background goroutines never call into the host directly: they enqueue
// adapter.emit host calls in queue, drained by adapter.poll (or returned in a
// synchronous response).
type pluginAdapter struct {
	queue   *emitQueue
	factory clientFactory

	mu        sync.Mutex
	baseDir   string
	instances []InstanceConfig
	conns     []*gooqConn
	started   bool
	stopped   bool
}

func newPluginAdapter() *pluginAdapter {
	return &pluginAdapter{queue: newEmitQueue()}
}

func (a *pluginAdapter) clientFactory() clientFactory {
	a.mu.Lock()
	f := a.factory
	a.mu.Unlock()
	if f == nil {
		return defaultClientFactory
	}
	return f
}

func (a *pluginAdapter) emitLog(msg string) {
	a.queue.push("adapter.emit", map[string]any{"action": "log", "msg": msg})
}

func (a *pluginAdapter) emitBotConnected(botID string, uin int64) {
	a.queue.push("adapter.emit", map[string]any{
		"action": "bot_connected",
		"bot_id": botID,
		"uin":    uin,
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

func (a *pluginAdapter) getBaseDir() string {
	a.mu.Lock()
	base := a.baseDir
	a.mu.Unlock()
	if base != "" {
		return base
	}
	cwd, err := os.Getwd()
	if err != nil || cwd == "" {
		return "."
	}
	a.mu.Lock()
	if a.baseDir == "" {
		a.baseDir = cwd
	}
	base = a.baseDir
	a.mu.Unlock()
	return base
}

func (a *pluginAdapter) dataDir() string {
	return filepath.Join(a.getBaseDir(), "data")
}

// resolveSessionPath turns per-instance config into a concrete path. Relative
// explicit paths resolve against the deployment data directory; empty uses
// data/gooq/<instance>/session.json.
func (a *pluginAdapter) resolveSessionPath(cfg InstanceConfig) string {
	return resolveSessionPathIn(a.dataDir(), cfg)
}

func resolveSessionPathIn(dataDir string, cfg InstanceConfig) string {
	if p := strings.TrimSpace(cfg.SessionPath); p != "" {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(dataDir, filepath.Clean(p))
	}
	return filepath.Join(dataDir, "gooq", cfg.Name, "session.json")
}

func (a *pluginAdapter) Start(payload []byte) error {
	instances, err := parseConfigPayload(string(payload))
	if err != nil {
		return err
	}
	if len(instances) == 0 {
		return errors.New("gooq: no instances configured")
	}
	a.mu.Lock()
	if a.started && !a.stopped {
		a.mu.Unlock()
		return errors.New("gooq: adapter already started")
	}
	a.mu.Unlock()

	dataDir := a.dataDir()
	for i := range instances {
		cfg := instances[i]
		if err := preflightInstance(cfg, dataDir); err != nil {
			return fmt.Errorf("gooq: instance %s preflight failed: %w", cfg.Name, err)
		}
		instances[i] = cfg
	}

	conns := make([]*gooqConn, 0, len(instances))
	for i := range instances {
		conns = append(conns, newGooqConn(instances[i], a))
	}
	a.queue.clear()
	a.mu.Lock()
	a.instances = instances
	a.conns = conns
	a.started = true
	a.stopped = false
	a.mu.Unlock()
	for _, c := range conns {
		go c.run()
	}
	return nil
}

// preflight checks everything that can be validated before network login:
// profile/appinfo, session readability and account binding, signer/token
// presence, and the appinfo sidecar binding.
func preflightInstance(cfg InstanceConfig, dataDir string) error {
	info, err := appInfoForProfile(cfg.App)
	if err != nil {
		return err
	}
	path := resolveSessionPathIn(dataDir, cfg)
	session, err := loadSession(path, cfg.DeviceName)
	if err != nil {
		return fmt.Errorf("load session %s: %w", path, err)
	}
	expectedUIN := cfg.Uin
	if expectedUIN == 0 {
		expectedUIN = session.UIN
	}
	if expectedUIN == 0 {
		return errors.New("uin is required for a fresh session")
	}
	if err := session.ValidateExpectedUIN(expectedUIN); err != nil {
		return fmt.Errorf("session account mismatch: %w", err)
	}
	token, err := resolveSignToken(cfg)
	if err != nil {
		return err
	}
	if _, err := buildSigner(cfg, info, session, expectedUIN, token); err != nil {
		return fmt.Errorf("signer: %w", err)
	}
	bound, err := loadBoundAppInfo(appInfoSidecarPath(path))
	if err != nil {
		return fmt.Errorf("load appinfo sidecar: %w", err)
	}
	if err := validateBoundAppInfo(bound, info); err != nil {
		return err
	}
	return nil
}

// Stop cancels every instance, waits for bounded cleanup and returns pending
// host calls (normally bot_disconnected/log) while clearing the queue.
func (a *pluginAdapter) Stop(reason string) []HostCall {
	a.mu.Lock()
	a.stopped = true
	a.started = false
	conns := append([]*gooqConn(nil), a.conns...)
	a.mu.Unlock()

	// Drop pre-stop queued events so nothing stale is replayed after stop.
	a.queue.clear()
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Add(1)
		go func(c *gooqConn) {
			defer wg.Done()
			c.stop(reason)
		}(c)
	}
	wg.Wait()
	calls := a.queue.drain()
	// Ensure nothing left behind by late goroutines before a future restart.
	a.queue.clear()
	return calls
}

func (a *pluginAdapter) Poll() []HostCall {
	return a.queue.drain()
}

// Instances reports configured accounts and live connection state. While a
// fresh session waits for QR confirmation, URL carries the latest QR URL.
func (a *pluginAdapter) Instances() []InstanceInfo {
	a.mu.Lock()
	conns := append([]*gooqConn(nil), a.conns...)
	instances := append([]InstanceConfig(nil), a.instances...)
	a.mu.Unlock()
	out := make([]InstanceInfo, 0, len(instances))
	for i, cfg := range instances {
		info := InstanceInfo{
			Name:     cfg.Name,
			Uin:      cfg.Uin,
			Protocol: cfg.App,
		}
		if i < len(conns) {
			c := conns[i]
			c.mu.Lock()
			online := c.online
			botID := c.botID
			qrURL := c.qrURL
			c.mu.Unlock()
			info.Online = online
			if botID != "" {
				info.BotID = botID
			}
			if qrURL != "" && !online {
				info.URL = qrURL
			}
		}
		out = append(out, info)
	}
	return out
}

func (a *pluginAdapter) connForBot(botID string) (*gooqConn, error) {
	a.mu.Lock()
	conns := append([]*gooqConn(nil), a.conns...)
	a.mu.Unlock()
	botID = strings.TrimSpace(botID)
	if botID != "" {
		for _, c := range conns {
			if c.matchesBotID(botID) {
				return c, nil
			}
		}
	}
	if len(conns) == 1 {
		return conns[0], nil
	}
	if len(conns) == 0 {
		return nil, errors.New("gooq: adapter not started")
	}
	if botID == "" {
		return nil, errors.New("gooq: bot_id is required")
	}
	return nil, fmt.Errorf("gooq: unknown bot_id %q", botID)
}

type sendRequest struct {
	BotID   string          `json:"bot_id"`
	Target  MessageTarget   `json:"target"`
	Message json.RawMessage `json:"message"`
}

func parseOutgoingMessage(raw json.RawMessage) (*Message, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, errors.New("gooq: message is required")
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("gooq: bad message: %w", err)
		}
		return &Message{
			Segments: []Segment{{Type: "text", Data: map[string]string{"text": s}}},
			Raw:      s,
		}, nil
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("gooq: bad message: %w", err)
	}
	if len(m.Segments) == 0 {
		var alt struct {
			Text    string `json:"text"`
			Content string `json:"content"`
		}
		_ = json.Unmarshal(raw, &alt)
		t := alt.Text
		if t == "" {
			t = alt.Content
		}
		if t != "" {
			m.Segments = []Segment{{Type: "text", Data: map[string]string{"text": t}}}
			m.Raw = t
		}
	}
	return &m, nil
}

func (a *pluginAdapter) Send(payload []byte) (*SentMessage, error) {
	var req sendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("gooq: bad send payload: %w", err)
	}
	m, err := parseOutgoingMessage(req.Message)
	if err != nil {
		return nil, err
	}
	if m == nil || len(m.Segments) == 0 {
		return nil, errors.New("gooq: message is required")
	}
	conn, err := a.connForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	return conn.send(req.Target, m)
}

type apiRequest struct {
	BotID  string          `json:"bot_id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params"`
}

func (a *pluginAdapter) API(payload []byte) (any, error) {
	var req apiRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("gooq: bad api payload: %w", err)
	}
	params := map[string]any{}
	if len(req.Params) > 0 && strings.TrimSpace(string(req.Params)) != "null" {
		_ = json.Unmarshal(req.Params, &params)
	}
	conn, err := a.connForBot(req.BotID)
	if err != nil {
		return nil, err
	}
	return conn.apiCall(req.Action, params)
}

func asMap(input any) map[string]any {
	if m, ok := input.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func toStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case json.Number:
		return x.String()
	default:
		return ""
	}
}
