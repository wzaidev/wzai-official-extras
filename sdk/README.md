# wzai-official-extras/sdk

Shared Go helpers for external wzai plugins/adapters in this repository. It
mirrors the wire contract of wzai's `pluginabi` / `pluginhost` packages (ABI
version 1) and has **no dependencies** outside the Go standard library.

```go
// go.mod of an adapter
module github.com/wzaidev/wzai-official-extras/adapters/my-adapter

go 1.22

require github.com/wzaidev/wzai-official-extras/sdk v0.0.0

replace github.com/wzaidev/wzai-official-extras/sdk => ../../sdk
```

## What's inside

| File | Contents |
| --- | --- |
| `abi.go` | ABI version, method names, permission names, emit actions, permission helpers |
| `wire.go` | Wire types: `Info`, `AdapterSchema`, `InstanceInfo`, `SendRequest`, `APIRequest`, messages, `EventPayload`, `EmitPayload`, `HostCall` |
| `response.go` | Response builders: `JSON`, `ResultJSON`, `ResultHostJSON`, `HostJSON`, `ErrorJSON`, `ErrorfJSON`, `OK` |
| `queue.go` | `HostCallQueue`: bounded, concurrency-safe queue for `adapter.poll` with `EmitLog` / `EmitBotConnected` / `EmitBotDisconnected` / `EmitEvent` helpers |
| `mux.go` | `Mux`: method dispatcher with panic containment |
| `metadata.go` | `Metadata` / `ParseMetadata`: parse `plugin.json` and build the `plugin.register` response |

## Typical adapter

```go
//go:embed plugin.json
var metadataJSON []byte

var (
	meta  = mustParse(metadataJSON)
	queue = sdk.NewHostCallQueue()
	mux   = sdk.NewMux()
)

func init() {
	mux.Handle(sdk.MethodPluginRegister, func(json.RawMessage) string { return meta.RegisterJSON() })
	mux.Handle(sdk.MethodAdapterPoll, func(json.RawMessage) string { return sdk.HostJSON(queue.Drain()) })
	// ... adapter.validate / adapter.start / adapter.stop / adapter.instances /
	// adapter.send / adapter.api / plugin.setup / plugin.shutdown
}

func handleCall(method, payload string) string { return mux.Dispatch(method, payload) }
```

The cgo export shim (`wzai_plugin_init`, `plugin_call`, `plugin_shutdown`)
cannot live in an importable package because Go only allows `//export` in
`package main`. Copy `adapters/_template/cgo_main.go` into the adapter.

## Notes

- `HostCallQueue` drops the oldest call when full (default capacity 8192) and
  counts drops in `Dropped()`.
- `adapter.poll` must return promptly; the host polls every 50 ms with a 2 s
  timeout and disables polling permanently if the method returns
  "unknown method"/"unsupported".
- `Mux.Dispatch` recovers panics and returns an error envelope; a panic crossing
  a cgo boundary would terminate the wzai process.
- Background goroutines must only push to `HostCallQueue` (or their own queue);
  they must never call the host directly. `adapter.poll` drains the queue for
  them.

See [`../docs/plugin-development.md`](../docs/plugin-development.md) for the
full ABI guide.
