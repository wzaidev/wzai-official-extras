# Telegram adapter (wzai external plugin)

Telegram Bot API adapter for wzai, ported from AstrBot's
`astrbot/core/platform/sources/telegram`. It is an independent Go module
compiled as a `c-shared` plugin and depends only on the Go standard library.

## Configuration

`adapters.telegram.instances[]` fields (schema keys follow AstrBot naming;
short aliases are accepted in JSON):

| Key | Alias | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `name` | | no | `telegram` / `telegram-N` | Unique instance name |
| `telegram_token` | `bot_token`, `token` | yes | | BotFather bot token |
| `telegram_api_base_url` | `api_base` | no | `https://api.telegram.org/bot` | Bot API base (must end in `/bot`; appended if missing) |
| `telegram_file_base_url` | `file_base` | no | `https://api.telegram.org/file/bot` | File download base |
| `telegram_polling_restart_delay` | | no | `5` | Poll restart delay (min 0.1s) |
| `telegram_command_register` | | no | `true` | Stored for compatibility; command registration is not implemented |
| `reconnect` | | no | `true` | Reconnect after failure |
| `reconnect_interval_seconds` | | no | `5` | Reconnect delay |

`plugin.register` declares `network`, `events`, `send_message`, `adapter`
permissions; `network` is sensitive, so grant it in
`data/plugin_permissions.json` before starting.

## Ported scope

- Long polling via `getMe` + `getUpdates` (`timeout=25`) with update offset and
  reconnect loop.
- Inbound messages: private chats and groups/supergroups, text and caption,
  `mention`/`text_link` entities converted to text/at segments (UTF-16 entity
  offsets like AstrBot), reply chain via `reply_to_message`, photos and static
  stickers resolved with `getFile`, sender role via `getChatMember`
  (`creator`→owner, `administrator`→admin, otherwise member; cached 5 min).
- Self messages (bot's own user id) are filtered out.
- Outbound `adapter.send`: text, at (username or `tg://user?id=` HTML link),
  reply (`reply_parameters`), image by URL/file id or in-memory bytes uploaded
  via multipart `sendPhoto`.
- `adapter.api`: `get_status`, `get_login_info`; any other action returns
  `not supported`.
- `adapter.poll` drains `adapter.emit` host calls; `adapter.instances` reports
  name/bot_id/uin/nickname/online/url.

## Not implemented / limits

- No `setWebhook`, command menu registration, inline keyboards/callback
  queries, media groups, polls, documents/voice/audio/video/stickers animated
  media, streaming edits, forum topic naming, or MarkdownV2 formatting.
- Unsupported outbound segments are skipped; unknown `adapter.api` actions
  return `not supported`.
- `telegram_command_register` is accepted but ignored.

## Build & test

```bash
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../../dist/telegram.dll
# Linux/macOS: replace .dll with .so / .dylib
```

License: AGPL-3.0-or-later (see `LICENSE`, copied from the repository root).
