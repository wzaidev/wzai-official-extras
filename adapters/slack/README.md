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
  `hello`/`disconnect` handling, `events_api` messages, plus `interactive`
  and `slash_commands` envelopes (acknowledged and converted to notices).
- **Webhook mode**: local HTTP server, HMAC-SHA256 signature verification
  (`v0:{timestamp}:{body}`), `url_verification` challenge, form-encoded
  `payload` support, `event_callback` dispatch, and interactive/slash payload
  routing (`block_actions`, `view_submission`, `slash_commands`).
- Interactive notices: `kind:"notice"`, `notice_type` =
  `block_actions`/`view_submission`/`slash_command`, with user/channel/
  message/view ids, action value or slash text in `text`, action id or slash
  command in `comment`, block id in `flag`.
- Inbound `message` / `app_mention`: ignores `bot_id`, `bot_message`,
  `message_changed`, `message_deleted`, and self messages; channel vs IM
  classification via `conversations.info` (fallback `channel_type`); sender
  nickname and workspace role via `users.info` (`is_owner`/
  `is_primary_owner`→owner, `is_admin`→admin, otherwise member); `<@U...>`
  mentions parsed into at segments and removed from text; thread replies
  become reply segments; `blocks`/`rich_text` parsed to text when `text` is
  empty; image files become image segments and non-image files become `file`
  segments with URL/name/mime metadata.
- Outbound `adapter.send`: text, at (`<@id>`, `<!here>`), reply (`thread_ts`),
  images and non-image files by bytes or URL via Slack external upload flow
  (`files.getUploadURLExternal` → upload → `files.completeUploadExternal`
  with `channel_id`/`thread_ts`); images are rendered as image blocks while
  non-image files are shared to the channel with a text fallback;
  `chat.postMessage` returns `ts` as `message_id`.
- `adapter.api`: `get_status`, `get_login_info`; other actions return
  `not supported`.
- `adapter.poll` drains `adapter.emit` calls; `adapter.instances` reports
  name/bot_id/nickname/online/url.

## Not implemented / limits

- No reactions, rich_text fully structured formatting (flattened to text),
  channel-membership role lookup via `conversations.members` (sender role uses
  workspace-level `users.info` flags), or `unified_webhook_mode` integration
  with the host (webhook mode listens on its own local port).
- Local file paths are not supported; use URL or bytes. Non-image upload files
  are shared via `completeUploadExternal` `channel_id`, not a message file
  block.
- `adapter.api` has no platform-specific Slack calls (returns `not supported`).

## Build & test

```bash
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../../dist/slack.dll
# Linux/macOS: replace .dll with .so / .dylib
```

License: AGPL-3.0-or-later (see `LICENSE`). Third-party:
`github.com/gorilla/websocket` BSD-2-Clause.