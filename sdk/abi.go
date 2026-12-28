// Package sdk contains the shared, dependency-free Go helpers for building
// external wzai plugins and protocol adapters as native shared libraries
// (Go c-shared: .dll / .so / .dylib).
//
// It mirrors the wire contract of wzai's pluginabi/pluginhost packages (ABI
// version 1) without importing the wzai core module, so every adapter in this
// repository stays an independent Go module that only needs:
//
//	require github.com/wzaidev/wzai-official-extras/sdk v0.0.0
//	replace github.com/wzaidev/wzai-official-extras/sdk => ../../sdk
//
// What is in this package:
//   - ABI constants: method names, permission names, emit actions.
//   - Wire types: plugin/adapter registration info, schema, messages, events,
//     host calls and the response envelope.
//   - Response builders: JSON, ResultJSON, ResultHostJSON, HostJSON, ErrorJSON...
//   - HostCallQueue: a concurrency-safe queue drained by adapter.poll for
//     asynchronous plugin -> host calls emitted by background goroutines.
//   - Mux: a tiny method dispatcher with panic containment.
//   - Metadata: parses the adapter's plugin.json and builds the
//     plugin.register response from it.
//
// The package never imports "C": cgo export shims (wzai_plugin_init /
// plugin_call / plugin_shutdown) must live in the adapter's package main; see
// adapters/_template/cgo_main.go for the canonical shim.
package sdk

import "strings"

// ABI and schema versions understood by this SDK. The host requires an exact
// ABI match (currently 1) and tolerates plugin schema versions <= its own.
const (
	ABIVersion    = 1
	SchemaVersion = 1
)

// JSON-RPC method names (host -> plugin).
const (
	MethodPluginRegister = "plugin.register"
	MethodPluginSetup    = "plugin.setup"
	MethodPluginShutdown = "plugin.shutdown"

	// Event delivery for regular (non-adapter) plugins.
	MethodEventDispatch = "event.dispatch"

	// External adapter protocol.
	MethodAdapterValidate  = "adapter.validate"
	MethodAdapterStart     = "adapter.start"
	MethodAdapterStop      = "adapter.stop"
	MethodAdapterInstances = "adapter.instances"
	MethodAdapterSend      = "adapter.send"
	MethodAdapterAPI       = "adapter.api"
	// MethodAdapterPoll drains queued plugin -> host calls. The host calls it
	// periodically (default every 50ms, 2s timeout) while the adapter is
	// running. It must return promptly (no long-polling):
	//
	//	{"host":[{"id":"...","method":"adapter.emit","payload":{...}}, ...]}
	//
	// An "unknown method"/"unsupported" error makes the host stop polling.
	MethodAdapterPoll = "adapter.poll"
)

// Host method names (plugin -> host), usually placed in a HostCall.
const (
	MethodAdapterEmit = "adapter.emit" // payload: EmitPayload

	MethodHostReply           = "host.reply"
	MethodHostSend            = "host.send"
	MethodHostLog             = "host.log"
	MethodHostGetConfig       = "host.getConfig"
	MethodHostGetPluginConfig = "host.getPluginConfig"
	MethodHostGetService      = "host.getService"

	// Sensitive host capabilities (require the matching granted permission).
	MethodHostExec      = "host.exec"
	MethodHostTerminal  = "host.terminal" // alias of host.exec
	MethodHostHTTP      = "host.http"
	MethodHostNetwork   = "host.network" // alias of host.http
	MethodHostReadFile  = "host.readFile"
	MethodHostWriteFile = "host.writeFile"
	MethodHostFS        = "host.fs"
)

// Adapter emit actions carried in EmitPayload.Action.
const (
	EmitActionBotConnected    = "bot_connected"
	EmitActionBotDisconnected = "bot_disconnected"
	EmitActionEvent           = "event"
	EmitActionLog             = "log"
)

// Permission names declared in plugin.register (and in plugin.json).
//
// Basic permissions are informational and never block loading. A plugin that
// declares a sensitive permission (terminal / network / filesystem) stays
// pending until an administrator grants it in wzai (data/plugin_permissions.json
// or the WebUI permission manager). Adapters that talk to the network should
// declare "network" and expect an approval step.
const (
	PermissionEvents      = "events"
	PermissionSendMessage = "send_message"
	PermissionLog         = "log"
	PermissionConfig      = "config"
	PermissionService     = "service"
	PermissionAdapter     = "adapter"

	// Sensitive permissions (require explicit approval).
	PermissionTerminal   = "terminal"
	PermissionNetwork    = "network"
	PermissionFilesystem = "filesystem"
)

// SensitivePermissions lists every permission that requires explicit approval.
var SensitivePermissions = []string{
	PermissionTerminal,
	PermissionNetwork,
	PermissionFilesystem,
}

// AllPermissions lists every permission understood by the wzai host.
var AllPermissions = []string{
	PermissionEvents,
	PermissionSendMessage,
	PermissionLog,
	PermissionConfig,
	PermissionService,
	PermissionAdapter,
	PermissionTerminal,
	PermissionNetwork,
	PermissionFilesystem,
}

// IsSensitivePermission reports whether p requires explicit approval.
func IsSensitivePermission(p string) bool {
	switch normalizePermission(p) {
	case PermissionTerminal, PermissionNetwork, PermissionFilesystem:
		return true
	}
	return false
}

// IsKnownPermission reports whether p is one of the protocol permissions.
func IsKnownPermission(p string) bool {
	for _, known := range AllPermissions {
		if normalizePermission(p) == known {
			return true
		}
	}
	return false
}

func normalizePermission(p string) string {
	return strings.ToLower(strings.TrimSpace(p))
}
