# External adapter template

Minimal Go c-shared external adapter for wzai. Copy this directory to create a
new official adapter:

```sh
cp -r adapters/_template adapters/my-adapter
```

Then:

1. Edit `plugin.json`: `id` (stable, lowercase, used as directory name in
   `dist/` and `adapters.<id>` in wzai.yaml), `name`, `description`, `version`,
   `license`, `permissions`, `tags`, `homepage`, and `schema`.
2. Edit `go.mod`: rename the module to
   `github.com/wzaidev/wzai-official-extras/adapters/my-adapter`. Keep the
   `replace` directive pointing at `../../sdk` (or pin a tagged SDK version).
3. Implement the protocol in `main.go`:
   - `adapter.validate`: validate the `adapters.<id>` config map.
   - `adapter.start`: connect, then return `adapter.emit bot_connected` calls in
     the `host` array (or push to `a.queue` and let `adapter.poll` deliver them).
   - background goroutines: only push to `a.queue` (`EmitEvent`, `EmitLog`,
     `EmitBotConnected`, `EmitBotDisconnected`), never call the host directly.
   - `adapter.poll`: `return sdk.HostJSON(a.queue.Drain())` — return promptly,
     the host polls every ~50ms with a 2s timeout.
   - `adapter.send` / `adapter.api`: implement protocol sends and custom API.
   - `adapter.stop` / `plugin.shutdown`: clear `a.queue`, disconnect and return
     `adapter.emit bot_disconnected` calls.
4. Keep `cgo_main.go` / `nocgo_main.go` (ABI shim) unless you know what you are
   doing. The shim exports `wzai_plugin_init`, `plugin_call`,
   `plugin_shutdown`.
5. Write tests in `*_test.go` that call `handleCall` / `mux.Dispatch` directly
   (works with `CGO_ENABLED=0`).

Build (Linux):

```sh
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "-s -w" \
  -o ../../dist/my-adapter/linux-amd64/my-adapter.so .
```

Windows needs MinGW-w64 gcc (`.dll`), macOS needs clang (`.dylib`). From the
repository root you can also run:

```sh
python scripts/build-adapters.py --platform linux-amd64 --out-dir dist
```

The template itself is named `_template` so `scripts/build-index.py` and
`scripts/build-adapters.py` skip it by default (`build-adapters.py
--include-template` builds it for smoke tests).

See [`../../docs/plugin-development.md`](../../docs/plugin-development.md) for
the full ABI, event payload, permission and schema reference.
