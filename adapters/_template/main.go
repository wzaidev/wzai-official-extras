// Command example is the minimal external wzai adapter template.
//
// To create a new adapter:
//  1. cp -r adapters/_template adapters/<your-id>
//  2. edit plugin.json (id, name, description, version, permissions, schema)
//     and go.mod (module path)
//  3. implement the protocol in this file (replace exampleAdapter)
//  4. build: go build -buildmode=c-shared -o ../../dist/<id>/<platform>/<id>.<ext> .
//
// The protocol logic in this file is cgo-free so `go test ./...` works with
// CGO_ENABLED=0. The exported C symbols live in cgo_main.go.
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/wzaidev/wzai-official-extras/sdk"
)

//go:embed plugin.json
var metadataJSON []byte

// exampleAdapter holds the state of the adapter instance. Replace it with
// your protocol implementation.
type exampleAdapter struct {
	mu        sync.Mutex
	queue     *sdk.HostCallQueue // async adapter.emit calls drained by adapter.poll
	running   bool
	instances []sdk.InstanceInfo
	seq       uint64
}

func newExampleAdapter() *exampleAdapter {
	return &exampleAdapter{queue: sdk.NewHostCallQueue()}
}

// instanceConfig is the per-instance config inside adapters.<id>.instances[].
// Extend it to match the fields declared in plugin.json's schema.
type instanceConfig struct {
	Name string `json:"name"`
}

type adapterConfig struct {
	Instances []instanceConfig `json:"instances"`
}

func parseConfig(payload json.RawMessage) (adapterConfig, error) {
	var cfg adapterConfig
	trimmed := strings.TrimSpace(string(payload))
	if trimmed == "" || trimmed == "null" {
		return cfg, errors.New("example: config is required")
	}
	if err := json.Unmarshal(payload, &cfg); err != nil {
		return cfg, fmt.Errorf("example: bad config: %w", err)
	}
	if len(cfg.Instances) == 0 {
		return cfg, errors.New("example: adapters.example.instances is required")
	}
	seen := map[string]bool{}
	for i, inst := range cfg.Instances {
		name := strings.TrimSpace(inst.Name)
		if name == "" {
			return cfg, fmt.Errorf("example: instances[%d].name is required", i)
		}
		if seen[name] {
			return cfg, fmt.Errorf("example: duplicate instance name %q", name)
		}
		seen[name] = true
	}
	return cfg, nil
}

// validate implements adapter.validate. Returning an error makes the WebUI /
// config validation reject the adapter config.
func (a *exampleAdapter) validate(payload json.RawMessage) error {
	_, err := parseConfig(payload)
	return err
}

// start implements adapter.start. Bots are registered with the host by
// returning adapter.emit bot_connected calls in the response "host" array;
// they are served synchronously before adapter.start returns.
func (a *exampleAdapter) start(payload json.RawMessage) ([]sdk.HostCall, error) {
	cfg, err := parseConfig(payload)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	if a.running {
		a.mu.Unlock()
		return nil, errors.New("example: adapter already started")
	}
	a.running = true
	a.queue.Clear()
	a.instances = make([]sdk.InstanceInfo, 0, len(cfg.Instances))
	for _, inst := range cfg.Instances {
		name := strings.TrimSpace(inst.Name)
		a.instances = append(a.instances, sdk.InstanceInfo{
			Name:     name,
			BotID:    name,
			Nickname: name,
			Online:   true,
		})
	}
	a.mu.Unlock()

	// In a real adapter this is where you connect to the protocol backend.
	// Background goroutines push events with a.queue.EmitEvent(...), and the
	// host drains them via adapter.poll.
	calls := make([]sdk.HostCall, 0, len(cfg.Instances)+1)
	for _, inst := range cfg.Instances {
		name := strings.TrimSpace(inst.Name)
		calls = append(calls, sdk.HostCall{
			ID:      "start-bot-" + name,
			Method:  sdk.MethodAdapterEmit,
			Payload: sdk.EmitPayload{Action: sdk.EmitActionBotConnected, BotID: name, Nickname: name},
		})
	}
	calls = append(calls, sdk.HostCall{
		ID:      "start-log",
		Method:  sdk.MethodAdapterEmit,
		Payload: sdk.EmitPayload{Action: sdk.EmitActionLog, Msg: "example adapter started"},
	})
	return calls, nil
}

// stop implements adapter.stop. It clears pending async calls, marks every
// bot disconnected and returns those host calls in the response "host" array.
func (a *exampleAdapter) stop(reason string) []sdk.HostCall {
	if strings.TrimSpace(reason) == "" {
		reason = "stopped"
	}
	a.mu.Lock()
	a.running = false
	instances := a.instances
	a.instances = nil
	a.mu.Unlock()

	// Drop pre-stop async calls so nothing stale is replayed after a restart.
	a.queue.Clear()
	calls := make([]sdk.HostCall, 0, len(instances)+1)
	for _, inst := range instances {
		calls = append(calls, sdk.HostCall{
			ID:      "stop-bot-" + inst.BotID,
			Method:  sdk.MethodAdapterEmit,
			Payload: sdk.EmitPayload{Action: sdk.EmitActionBotDisconnected, BotID: inst.BotID, Reason: reason},
		})
	}
	if len(instances) > 0 {
		calls = append(calls, sdk.HostCall{
			ID:      "stop-log",
			Method:  sdk.MethodAdapterEmit,
			Payload: sdk.EmitPayload{Action: sdk.EmitActionLog, Msg: "example adapter stopped: " + reason},
		})
	}
	return calls
}

// send implements adapter.send. The host passes {bot_id, target, message}.
func (a *exampleAdapter) send(payload json.RawMessage) (*sdk.SentMessage, error) {
	var req sdk.SendRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("example: bad send payload: %w", err)
	}
	a.mu.Lock()
	if !a.running {
		a.mu.Unlock()
		return nil, errors.New("example: adapter not started")
	}
	a.seq++
	seq := a.seq
	a.mu.Unlock()

	// TODO: deliver req.Message to req.Target through the real protocol.
	// The log call below is queued for adapter.poll to show async emission.
	a.queue.EmitLog(fmt.Sprintf("example: send #%d to %s (%s)", seq, req.Target.Type, req.BotID))
	return &sdk.SentMessage{MessageID: fmt.Sprintf("example-%d", seq)}, nil
}

// api implements adapter.api. The host passes {bot_id, action, params}.
func (a *exampleAdapter) api(payload json.RawMessage) (any, error) {
	var req sdk.APIRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		return nil, fmt.Errorf("example: bad api payload: %w", err)
	}
	switch req.Action {
	case "ping":
		return map[string]any{"pong": true}, nil
	case "echo":
		return map[string]any{"params": req.Params}, nil
	default:
		return nil, fmt.Errorf("example: unsupported api action %q", req.Action)
	}
}

// Instances implements adapter.instances. The result is a bare JSON array.
func (a *exampleAdapter) Instances() []sdk.InstanceInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]sdk.InstanceInfo, len(a.instances))
	copy(out, a.instances)
	return out
}

// buildMux wires every ABI method to the adapter.
func buildMux(meta sdk.Metadata, a *exampleAdapter) *sdk.Mux {
	mux := sdk.NewMux()

	mux.Handle(sdk.MethodPluginRegister, func(json.RawMessage) string {
		return meta.RegisterJSON()
	})
	mux.Handle(sdk.MethodPluginSetup, func(json.RawMessage) string {
		return sdk.OK()
	})
	mux.Handle(sdk.MethodPluginShutdown, func(json.RawMessage) string {
		calls := a.stop("plugin shutdown")
		return sdk.ResultHostJSON(map[string]any{"ok": true}, calls)
	})

	mux.Handle(sdk.MethodAdapterValidate, func(payload json.RawMessage) string {
		if err := a.validate(payload); err != nil {
			return sdk.ErrorJSON(err.Error())
		}
		return sdk.OK()
	})
	mux.Handle(sdk.MethodAdapterStart, func(payload json.RawMessage) string {
		calls, err := a.start(payload)
		if err != nil {
			return sdk.ErrorJSON(err.Error())
		}
		return sdk.ResultHostJSON("ok", calls)
	})
	mux.Handle(sdk.MethodAdapterStop, func(payload json.RawMessage) string {
		var req struct {
			Reason string `json:"reason"`
		}
		if len(payload) > 0 {
			_ = json.Unmarshal(payload, &req)
		}
		return sdk.ResultHostJSON("ok", a.stop(req.Reason))
	})
	mux.Handle(sdk.MethodAdapterInstances, func(json.RawMessage) string {
		return sdk.JSON(a.Instances())
	})
	mux.Handle(sdk.MethodAdapterSend, func(payload json.RawMessage) string {
		sent, err := a.send(payload)
		if err != nil {
			return sdk.ErrorJSON(err.Error())
		}
		return sdk.ResultJSON(sent)
	})
	mux.Handle(sdk.MethodAdapterAPI, func(payload json.RawMessage) string {
		res, err := a.api(payload)
		if err != nil {
			return sdk.ErrorJSON(err.Error())
		}
		return sdk.ResultJSON(res)
	})
	// adapter.poll drains async plugin -> host calls emitted by background
	// goroutines. It must return promptly; the host polls every ~50ms.
	mux.Handle(sdk.MethodAdapterPoll, func(json.RawMessage) string {
		return sdk.HostJSON(a.queue.Drain())
	})

	return mux
}

var (
	defaultAdapter = newExampleAdapter()
	defaultMux     = mustBuildDefaultMux()
)

func mustBuildDefaultMux() *sdk.Mux {
	meta, err := sdk.ParseMetadata(metadataJSON)
	if err != nil {
		// plugin.json is embedded at build time. Keep the plugin loadable so
		// the host reports the failure via plugin.register instead of a
		// missing symbol/ABI error.
		meta = sdk.Metadata{
			ID:      "example",
			Name:    "example",
			Version: "0.0.0",
			Kind:    "adapter",
		}
	}
	return buildMux(meta, defaultAdapter)
}

// handleCall is the protocol entry point shared by plugin_call (cgo) and the
// tests.
func handleCall(method, payload string) string {
	return defaultMux.Dispatch(method, payload)
}
