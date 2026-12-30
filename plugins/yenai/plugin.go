package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"time"

	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/assistant"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/groupadmin"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/state"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ycommon"
	"github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

// registerInfo is the plugin.register response required by the wzai host.
// priority -1000 makes the plugin run before built-in commands (human: 90).
type registerInfo struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Priority    int      `json:"priority"`
	Permissions []string `json:"permissions"`
}

const (
	pluginPriority = -1000
	configRefresh  = 60 * time.Second
)

var defaultPermissions = []string{"events", "send_message", "log", "service", "network", "filesystem"}

// Plugin is the protocol implementation shared by plugin_call and tests.
type Plugin struct {
	rt     *ykit.Runtime
	host   *ykit.HostClient
	engine *state.Engine

	registerJSON string

	mu      sync.Mutex
	stopped bool

	loopMu   sync.Mutex
	loopStop chan struct{}
	loopWG   sync.WaitGroup
}

// NewPlugin builds a plugin instance over the given embedded resources FS
// (the FS must contain "resources/state/..." and "resources/common/...").
func NewPlugin(resourceFS fs.FS) *Plugin {
	host := ykit.NewHostClient()
	rt := ykit.NewRuntime(host)

	assetsFS := resourceFS
	if sub, err := fs.Sub(resourceFS, "resources"); err == nil {
		assetsFS = sub
	}
	engine := state.NewEngine(rt, assetsFS)
	rt.SetConfig(ykit.EmptyConfig())
	engine.UpdateConfig(state.ParseStateConfig(rt.Config()))
	registerExtraRoutes(rt, engine)

	p := &Plugin{
		rt:           rt,
		host:         host,
		engine:       engine,
		registerJSON: buildRegisterJSON(),
	}
	return p
}

// registerExtraRoutes is the extension point for feature modules.
func registerExtraRoutes(rt *ykit.Runtime, engine *state.Engine) {
	engine.Register(rt)
	assistant.Register(rt)
	groupadmin.Register(rt)
}

// Engine exposes the status engine for tests.
func (p *Plugin) Engine() *state.Engine { return p.engine }

// Runtime exposes the shared runtime for feature modules and tests.
func (p *Plugin) Runtime() *ykit.Runtime { return p.rt }

func defaultRegister() registerInfo {
	return registerInfo{
		Name:        "yenai",
		Kind:        "plugin",
		Version:     "1.0.0",
		Description: "Yenai assistant, group admin and status panel (ported from yenai-plugin v2)",
		Priority:    pluginPriority,
		Permissions: append([]string(nil), defaultPermissions...),
	}
}

func buildRegisterJSON() string {
	info := defaultRegister()
	if meta, err := parsePluginMetadata(metadataJSON); err == nil {
		if meta.Name != "" {
			info.Name = meta.Name
		}
		if meta.Version != "" {
			info.Version = meta.Version
		}
		if meta.Description != "" {
			info.Description = meta.Description
		}
		if len(meta.Permissions) > 0 {
			info.Permissions = meta.Permissions
		}
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return `{"name":"yenai","kind":"plugin","version":"1.0.0","priority":-1000}`
	}
	return string(raw)
}

type pluginMetadata struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Version     string   `json:"version"`
	Kind        string   `json:"kind"`
	License     string   `json:"license"`
	Permissions []string `json:"permissions"`
}

func parsePluginMetadata(raw []byte) (pluginMetadata, error) {
	var m pluginMetadata
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	return m, nil
}

func envelopeResult(v any) string {
	raw, err := json.Marshal(struct {
		Result any `json:"result"`
	}{Result: v})
	if err != nil {
		return errorJSON("encode result: " + err.Error())
	}
	return string(raw)
}

func errorJSON(msg string) string {
	raw, _ := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: msg})
	return string(raw)
}

// HandleCall is the protocol entry point shared by plugin_call (cgo) and
// tests. Every entry is concurrency safe and panic-contained.
func (p *Plugin) HandleCall(method, payload string) (out string) {
	defer func() {
		if rec := recover(); rec != nil {
			out = errorJSON(fmt.Sprintf("plugin panic in %s: %v", method, rec))
		}
	}()
	if p == nil {
		return errorJSON("plugin not initialised")
	}
	switch strings.TrimSpace(method) {
	case ykit.MethodPluginRegister:
		return p.registerJSON
	case ykit.MethodPluginSetup:
		return p.handleSetup(payload)
	case ykit.MethodPluginShutdown:
		return p.handleShutdown()
	case ykit.MethodPluginPoll:
		return p.handlePoll(payload)
	case ykit.MethodEventDispatch:
		return p.handleEventDispatch(payload)
	default:
		return errorJSON("unknown method: " + method)
	}
}

func (p *Plugin) handleSetup(payload string) string {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return errorJSON("yenai: plugin is shut down")
	}
	p.mu.Unlock()

	// Some hosts pass the plugin config directly in plugin.setup. Apply it
	// immediately when the payload contains state config keys.
	if cfg := configFromSetupPayload(payload); cfg != nil {
		p.applyConfig(cfg)
		p.engine.Start()
	}
	p.ensureConfigLoop()
	return envelopeResult("ok")
}

func configFromSetupPayload(payload string) *ykit.Config {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil || len(m) == 0 {
		return nil
	}
	if sub, ok := m["config"].(map[string]any); ok && len(sub) > 0 {
		return ykit.NewConfig(sub)
	}
	// Any JSON object is accepted as plugin config (state keys plus
	// assistant/groupAdmin keys such as whiteQQ/blackQQ/groupVerify/...).
	return ykit.NewConfig(m)
}

func (p *Plugin) applyConfig(cfg *ykit.Config) {
	if cfg == nil {
		return
	}
	// Unwrap a {"config": {...}} wrapper when present and no recognized root
	// keys are present at the top level.
	if len(cfg.Map()) > 0 && !cfg.Has("default_state", "defaultState", "style", "monitor", "whiteQQ", "blackQQ", "groupVerify", "groupAdmin") {
		if sub := cfg.MapAt("config"); sub != nil && len(sub) > 0 {
			cfg = ykit.NewConfig(sub)
		}
	}
	p.rt.SetConfig(cfg)
	p.engine.UpdateConfig(state.ParseStateConfig(cfg))
}

func (p *Plugin) ensureConfigLoop() {
	p.loopMu.Lock()
	defer p.loopMu.Unlock()
	if p.loopStop != nil {
		return
	}
	stop := make(chan struct{})
	p.loopStop = stop
	p.loopWG.Add(1)
	go p.configLoop(stop)
}

func (p *Plugin) configLoop(stop <-chan struct{}) {
	defer p.loopWG.Done()
	backoff := 150 * time.Millisecond
	failures := 0
	for {
		ok := p.loadConfigOnce()
		// Start the background monitor once the first config load attempt has
		// finished (either with the host config or with defaults), so a
		// configured monitor.open=false never samples even briefly.
		p.engine.Start()
		wait := configRefresh
		if ok {
			failures = 0
			backoff = 150 * time.Millisecond
		} else {
			failures++
			if failures <= 8 {
				wait = backoff
				backoff *= 2
				if backoff > 5*time.Second {
					backoff = 5 * time.Second
				}
			} else {
				wait = configRefresh
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (p *Plugin) loadConfigOnce() bool {
	p.mu.Lock()
	stopped := p.stopped
	p.mu.Unlock()
	if stopped {
		return false
	}
	raw, err := p.host.RequestTimeout(ykit.MethodHostGetPluginConfig, map[string]any{}, 3*time.Second)
	if err != nil {
		return false
	}
	cfg, err := ykit.ParseConfig(raw)
	if err != nil {
		return false
	}
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return false
	}
	p.mu.Unlock()
	p.applyConfig(cfg)
	return true
}

func (p *Plugin) handleShutdown() string {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return envelopeResult(map[string]any{"ok": true})
	}
	p.stopped = true
	p.mu.Unlock()

	p.loopMu.Lock()
	stop := p.loopStop
	p.loopStop = nil
	p.loopMu.Unlock()
	if stop != nil {
		close(stop)
	}
	p.engine.Shutdown()
	ycommon.LifecycleFor(p.rt).Close()
	p.host.Close()
	if stop != nil {
		p.loopWG.Wait()
	}
	return envelopeResult(map[string]any{"ok": true})
}

func (p *Plugin) handlePoll(payload string) string {
	return p.host.Poll(json.RawMessage(payload))
}

func (p *Plugin) handleEventDispatch(payload string) string {
	ev, err := ykit.ParseEvent(json.RawMessage(payload))
	if err != nil || ev == nil {
		return envelopeResult(map[string]any{"handled": false})
	}
	if p.rt.Stats != nil {
		p.rt.Stats.IncRecv(ev)
	}
	ctx := p.rt.NewContext(ev)
	handled := p.rt.Dispatcher.Dispatch(ev, ctx)
	return envelopeResult(map[string]any{"handled": handled})
}
