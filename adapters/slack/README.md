# Slack adapter (wzai external plugin)

Slack adapter for wzai, ported from AstrBot's
`astrbot/core/platform/sources/slack`. It is an independent Go module compiled
as a `c-shared` plugin. Third-party dependency:
`github.com/gorilla/websocket v1.5.3` (BSD-2-Clause).

## Configuration

`adapters.slack.instances[]` fields:

| Key | Required | Default | Description |
| --- | --- | --- | --- |
| `name` | no | `slack` / `slack-N` | Unique instance name |
| `bot_token` | yes | | Bot User OAuth Token (`xoxb-...`) |
| `app_token` | socket mode | | App-Level Token (`xapp-...`) for Socket Mode |
| `signing_secret` | webhook mode | | Slack signing secret |
| `slack_connection_mode` | no | `socket` | `socket` (Socket Mode) or `webhook` (local Events API HTTP server) |
| `socket_mode` | no | | Optional boolean alias for connection mode (true→socket, false→webhook) |
| `slack_webhook_host` | no | `0.0.0.0` | Webhook bind host |
| `slack_webhook_port` | no | `3000` | Webhook bind port |
| `slack_webhook_path` | no | `/astrbot-slack-webhook/callback` | Webhook path |
| `slack_api_base` | no | `https://slack.com/api` | Web API base |
| `reconnect` | no | `true` | Reconnect after disconnect |
| `reconnect_interval_seconds` | no | `5` | Reconnect delay |

`plugin.register` declares `network`, `events`, `send_message`, `adapter`;
grant the sensitive `network` permission before start.

## Ported scope

- `auth.test` login confirming `user_id`.
- **Socket Mode**: `apps.connections.open`, WebSocket dial, envelope ack,
  `hello`/`disconnect` handling, `events_api` messages.
- **Webhook mode**: local HTTP server, HMAC-SHA256 signature verification
  (`v0:{timestamp}:{body}`), `url_verification` challenge, form-encoded
  `payload` support, `event_callback` dispatch.
- Inbound `message` / `app_mention`: ignores `bot_id`, `bot_message`,
  `message_changed`, `message_deleted`, and self messages; channel vs IM
  classification via `conversations.info` (fallback `channel_type`); sender
  nickname via `users.info`; `<@U...>` mentions parsed into at segments and
  removed from text; thread replies become reply segments; image files
  (`mimetype image/*`) become image segments; sender role default `member`.
- Outbound `adapter.send`: text, at (`<@id>`, `<!here>`), reply (`thread_ts`),
  images by bytes or URL via Slack external upload flow
  (`files.getUploadURLExternal` → upload → `files.completeUploadExternal`)
  rendered as image blocks; `chat.postMessage` returns `ts` as `message_id`.
- `adapter.api`: `get_status`, `get_login_info`; other actions return
  `not supported`.
- `adapter.poll` drains `adapter.emit` calls; `adapter.instances` reports
  name/bot_id/nickname/online/url.

## Not implemented / limits

- No interactive components/buttons/slash commands, reactions, file
  download for non-image files (skipped), rich_text blocks parsing (falls
  back to `text`), user/group role lookup beyond default `member`, or
  `unified_webhook_mode` integration with the host (webhook mode listens on
  its own local port).
- Image file paths are not supported; use URL or bytes.
- `adapter.api` has no platform-specific Slack calls (returns `not supported`).

## Build & test

```bash
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../../dist/slack.dll
# Linux/macOS: replace .dll with .so / .dylib
```

License: AGPL-3.0-or-later (see `LICENSE`). Third-party:
`github.com/gorilla/websocket` BSD-2-Clause.