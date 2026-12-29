# wzai gooq QQ adapter (optional external plugin)

This directory (in [`wzai-official-extras`](https://github.com/wzaidev/wzai-official-extras))
is a **standalone, optional external adapter plugin** for wzai, backed by [`github.com/wzaidev/gooq`](https://github.com/wzaidev/gooq). It is a
separate Go module (`github.com/wzaidev/wzai-gooq-adapter`) and is **not** part
of the wzai main module build, dependency graph or release package.

## License（许可）

This plugin is licensed under **AGPL-3.0-only**. The full license text is in
[`LICENSE`](./LICENSE) in this directory (copied from `github.com/wzaidev/gooq`,
which is also AGPL-3.0-only). Because this is an independent third-party /
optional plugin, loading, building or distributing it does **not** change the
license of the wzai main project (`AGPL-3.0-or-later with Additional Terms`) and
does **not** make `github.com/wzaidev/gooq` a dependency of the main module.
If you redistribute a built `gooq.dll` / `gooq.so` / `gooq.dylib` together with
this plugin, comply with AGPL-3.0-only (including source availability).

## Requirements

- Go **1.26+** with cgo enabled (`CGO_ENABLED=1`)
- A C compiler (Windows: mingw-w64 gcc; Linux: gcc/clang; macOS: Xcode clang)
- No QQ desktop process is needed, but login requires an external **gooq signer**
  service (signing is fail-closed; `sign_url` and, for `gooq-v1`/`legacy`, a
  bearer token are required).

## Build

From this directory (`adapters/gooq/` of `wzai-official-extras`):

```sh
go mod tidy
go test ./...
```

Windows:

```powershell
go build -buildmode=c-shared -o ../../dist/gooq/windows-amd64/gooq.dll .
# or: .\build.ps1
```

Linux:

```sh
go build -buildmode=c-shared -o ../../dist/gooq/linux-amd64/gooq.so .
# or: ./build.sh
```

macOS:

```sh
go build -buildmode=c-shared -o ../../dist/gooq/darwin-arm64/gooq.dylib .
```

Place the resulting shared library in the wzai deployment's `plugins_ext/`
directory (or the directory configured as `external_dir` in `wzai.yaml`). wzai
loads it at startup as an adapter named `gooq`; no rebuild of the main wzai
binary is required. Delete the library to remove the adapter.

Tests (`go test ./...`) cover event/segment conversion, config validation,
`plugin.register`, message/API routing, the bounded poll queue and the
`adapter.poll` / `adapter.stop` envelope formats. They use a fake gooq client
and never perform a real QQ login.

## Configuration

Config field `adapters.gooq.instances` is unchanged from the former built-in
adapter. You can also install the prebuilt library from the wzai WebUI plugin
market (`/control/market`) or download it from the official-extras GitHub
Release. The plugin publishes the schema via `plugin.register` (WebUI form
fields and defaults), validates it in `adapter.validate`, and accepts the
`adapters.gooq` map (`{"instances":[...]}`), a bare instances array, or a
wrapped `{"config":...}` / `{"gooq":...}` / `{"adapters":{"gooq":...}}`
envelope in `adapter.start`.

```yaml
adapters:
  gooq:
    instances:
      - name: qq-main
        uin: 123456789
        app: linux                # linux | linux-39038 | linux-46494 | linux-54395 | mac | mac-52892 | mac-52194
        session_path: ""          # default data/gooq/<name>/session.json (relative to deployment data/)
        device_name: ""           # only used when creating a fresh session
        sign_url: "http://127.0.0.1:8080"
        sign_token: ""            # prefer env GOOQ_SIGN_TOKEN or sign_token_file over committing secrets
        sign_token_file: ""       # e.g. .wzai/secrets/gooq.token (max 4096 bytes)
        sign_token_env: "GOOQ_SIGN_TOKEN"
        sign_format: gooq-v1      # gooq-v1 | compat-v2 | legacy
        preload: false
        session_renewal: false
        renewal_interval_seconds: 0
        renewal_jitter_seconds: 0
        renewal_drain_timeout_seconds: 0
        renewal_timeout_seconds: 0
        verification_timeout_seconds: 0
        reconnect: true
        reconnect_interval_seconds: 3
        reconnect_max_interval_seconds: 30
        download_inbound_media: false
        media_dir: ""
        max_media_bytes: 20971520
```

Validation requires: non-empty unique `name` (no path separators/control chars),
positive integer `uin`, valid `http(s)` `sign_url`, known `app` profile, known
`sign_format`, and a `session_path` that is absolute or stays inside `data/`.
Token presence and session/signer preflight are checked synchronously in
`adapter.start`; login itself runs asynchronously per instance and never blocks
the start call. Multiple instances run independent sessions; each persists
`<session>.json` plus `<session>.appinfo.json` sidecar.

## Protocol surface

Declared registration: `{"name":"gooq","kind":"adapter","version":"1.0.0",
"permissions":["adapter","log","events"],"schema":{...}}` — only basic
permissions, no sensitive `terminal`/`network`/`filesystem` grants required
(gooq's own network/filesystem activity happens inside the plugin).

Methods handled by `plugin_call(method, payload)`:

- `plugin.register` — adapter metadata, permissions and `instance_fields` schema.
- `plugin.setup` / `plugin.shutdown` — basic responses; shutdown stops all instances.
- `adapter.validate` — validates config; returns `{"error":"..."}` on failure.
- `adapter.start` — validates/preflights every instance, starts background login
  goroutines and returns immediately (`{"result":"ok"}`).
- `adapter.stop` — stops/cancels all clients, clears the emit queue and returns
  `{"result":"ok","host":[...]}` containing any `bot_disconnected`/`log` emits.
- `adapter.instances` — bare JSON array of instance info
  (`name`, `uin`, `protocol`, `online`, `bot_id`, `url` for pending QR).
- `adapter.send` — payload `{"bot_id","target":{"type","user_id","group_id"},
  "message":{"segments":[...]}}`; supports `text`, `at` (including all),
  `image` (bytes/local file/http URL; png/jpeg/gif/bmp/webp/tiff), `reply`,
  `face`. Returns `{"result":{"message_id":"..."}}` or `{"error":"..."}`.
- `adapter.api` — payload `{"bot_id","action","params"}`; supports `delete_msg`
  (recall, using recent target cache when `group_id`/`user_id` omitted),
  `get_login_info`, `get_status`/`bot.status`, `download_media`
  (`resource_id`/`file_id`/`url`, optional `group_id`/`user_id`/`hash`/`name`,
  returns base64/size/mime and saves to `media_dir` when configured),
  `renew_session`, group operations `set_group_name`, `set_member_card`,
  `set_member_mute` (`duration_seconds`), `set_member_admin`,
  `set_group_whole_mute`, and nudges `send_nudge`/`poke`/`group_poke`/
  `friend_poke` (`group_id`+`target_id` or `user_id`, optional `is_self`).
  Operations unsupported by the active gooq client return an explicit error;
  unknown action returns `{"error":"gooq: api <name> not supported"}`.
- `adapter.poll` — drains the thread-safe bounded emit queue and returns
  `{"host":[...]}` (`{"host":[]}` when empty). Never blocks.

### Async `adapter.poll` contract

Background gooq goroutines never call the host directly (works with
`CGO_ENABLED=0` hosts where `host_api_t.call_fn == 0`). They enqueue host calls
(`{"id":"gooq-N","method":"adapter.emit","payload":{...}}`) into a bounded
(4096-entry, drop-oldest) mutex-protected queue. The host periodically invokes
`plugin_call("adapter.poll", "")`; the plugin atomically drains the queue and
returns the `host` array, which the host serves through its normal `adapter.emit`
handler. Empty queue returns `{"host":[]}` quickly; the lock is held only for a
slice swap.

`adapter.emit` payloads use the host's `action` envelope:

- `{"action":"bot_connected","bot_id":"<uin>","uin":<uin>}`
- `{"action":"bot_disconnected","bot_id":"<uin>","reason":"..."}`
- `{"action":"log","msg":"..."}` (QR URL, login/offline/reconnect logs)
- `{"action":"event","event":{...}}` with `adapter:"gooq"`, `bot_id`, `kind`,
  `type`, `time` (Unix seconds), `message_type` (`group`/`private`), `group_id`,
  `user_id`, `message_id`, `raw_message`, `text`, `message`
  (`{"segments":[...],"raw_message":...}`), `sender`
  (`user_id`,`nickname`,`card`,`role` where group role is always
  `owner`/`admin`/`member` from gooq `ExtraInfo.Role`), plus `at`, `is_to_me`,
  `quote_id`; notices carry `notice_type`/`sub_type`/`operator_id`, requests
  carry `request_type`/`flag`/`comment`. Self-mirrored messages are dropped.
  Inbound recalls, pokes, member changes, admin changes, group disband/rename,
  reactions, group member/whole mute, group invite requests/invitations,
  friend join requests, friend file uploads/deletions, pin changes and DND
  changes are converted to `notice.*` / `request.*` events.

`adapter.stop` stops connection goroutines (bounded wait), drains and returns
disconnect emits in its synchronous `host` array, and clears the queue so no
stale events leak into a later restart.

### Media, reconnect and session renewal

- With `download_inbound_media: true`, inbound `image`/`record`/`video`/`file`
  segments are resolved through gooq (`GetDownloadURL`, falling back to group /
  private file download URL APIs), fetched with a `max_media_bytes` bound
  (default 20 MiB, validated 1 KiB–100 MiB), attached as `attachment.data` with
  `mime`/`size` metadata, and optionally written atomically with `0600`
  permissions into `media_dir`.
- Reconnect uses bounded exponential backoff from `reconnect_interval_seconds`
  up to `reconnect_max_interval_seconds` (default 30s), resetting after a
  successful login. `get_status`/`bot.status` reports `reconnect_attempts`,
  `last_error`, `last_connected_at`, media limits and (when available) session
  maintenance phase/busy/success counters.
- Session renewal failures report `SessionMaintenanceError.Code`; `renew_session`
  can trigger an explicit renewal. Rate/verification limits are enforced by the
  embedded gooq library. Inbound media download is opt-in because gooq media
  URLs may be short-lived and large.
