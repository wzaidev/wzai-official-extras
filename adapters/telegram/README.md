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
| `telegram_webhook_enable` | | no | `false` | Enable local webhook HTTP server instead of `getUpdates` polling |
| `telegram_webhook_host` | | no | `0.0.0.0` | Webhook bind host |
| `telegram_webhook_port` | | no | `8443` | Webhook bind port |
| `telegram_webhook_path` | | no | `/telegram/webhook` | Webhook HTTP path (must start with `/`) |
| `telegram_webhook_secret_token` | | no | | Optional `X-Telegram-Bot-Api-Secret-Token` value checked on inbound webhook requests |
| `telegram_text_format` | | no | `plain` | `plain` or `markdownv2` (escapes outbound text and sets `parse_mode=MarkdownV2`) |
| `reconnect` | | no | `true` | Reconnect after failure |
| `reconnect_interval_seconds` | | no | `5` | Reconnect delay |

`plugin.register` declares `network`, `events`, `send_message`, `adapter`
permissions; `network` is sensitive, so grant it in
`data/plugin_permissions.json` before starting.

## Ported scope

- Long polling via `getMe` + `getUpdates` (`timeout=25`, `allowed_updates`
  `message` + `callback_query`) with update offset and reconnect loop.
- **Optional webhook mode** (`telegram_webhook_enable=true`): local HTTP server
  on configured host/port/path; rejects non-POST, enforces a 1 MiB body limit,
  validates `X-Telegram-Bot-Api-Secret-Token` with constant-time compare when
  configured, parses updates and enqueues events. Polling remains the default.
- Inbound messages: private chats and groups/supergroups, text and caption,
  `mention`/`text_link` entities converted to text/at segments (UTF-16 entity
  offsets like AstrBot), reply chain via `reply_to_message`, photos and static
  stickers resolved with `getFile`, sender role via `getChatMember`
  (`creator`→owner, `administrator`→admin, otherwise member; cached 5 min).
- Inbound media metadata segments: documents (`file`), voice (`record`),
  video/video notes (`video`), animations (`animation`), audio (`audio`) and
  animated/video stickers, with file id/name/mime/size/width/height/duration
  metadata and best-effort `getFile` URL resolution.
- `callback_query` updates (polling or webhook) are converted to notice events:
  `kind:"notice"`, `type:"notice.callback_query"`,
  `notice_type:"callback_query"`, `comment`/`text` = callback data,
  `message_id` = source message id, plus sender/group metadata.
- Self messages (bot's own user id) are filtered out.
- Outbound `adapter.send`: text, at (username or `tg://user?id=` HTML link),
  reply (`reply_parameters`), image by URL/file id or in-memory bytes uploaded
  via multipart `sendPhoto`, documents (`sendDocument`), voice (`sendVoice`),
  video (`sendVideo`), animation (`sendAnimation`), audio (`sendAudio`) by
  URL/file id/bytes. `telegram_text_format=markdownv2` escapes MarkdownV2
  special characters in text and sets `parse_mode=MarkdownV2`.
- `adapter.api`: `get_status`, `get_login_info`; any other action returns
  `not supported`.
- `adapter.poll` drains `adapter.emit` host calls; `adapter.instances` reports
  name/bot_id/uin/nickname/online/url.

## Not implemented / limits

- Webhook mode does not call `setWebhook`/`deleteWebhook`; point Telegram (or a
  reverse proxy) at the local server yourself.
- No command menu registration, inline keyboard builder / `answerCallbackQuery`,
  media groups, polls, streaming message edits, forum topic naming, or remote
  media download bodies (segments carry metadata and resolved file URLs).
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
