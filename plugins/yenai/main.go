// Command yenai is an external wzai plugin (native Go c-shared library).
//
// It ports the status panel, monitor page and "#原图" features of
// Yenai-Plugin v2 (GPL-3.0) and exposes a reusable internal/ykit bridge for
// additional commands (assistant / groupAdmin).
//
// The protocol logic lives in plugin.go / internal/* and is cgo-free so
// `CGO_ENABLED=0 go test ./...` works; the exported C symbols live in
// cgo_main.go.
package main

import (
	"embed"
	"sync"
)

//go:embed plugin.json
var metadataJSON []byte

// resourceFS embeds state/** and common/** (templates, CSS, JS, ECharts,
// icons, backgrounds, fonts) copied from Yenai-Plugin v2.
//
//go:embed all:resources
var resourceFS embed.FS

var (
	defaultPluginMu sync.Mutex
	defaultPlugin   = NewPlugin(resourceFS)
)

// handleCall is the protocol entry point used by plugin_call and tests.
func handleCall(method, payload string) string {
	defaultPluginMu.Lock()
	p := defaultPlugin
	defaultPluginMu.Unlock()
	if p == nil {
		return errorJSON("plugin not initialised")
	}
	return p.HandleCall(method, payload)
}
