# Discord adapter (wzai external plugin)

Discord adapter for wzai, ported from AstrBot's
`astrbot/core/platform/sources/discord`. It is an independent Go module
compiled as a `c-shared` plugin. Third-party dependency:
`github.com/gorilla/websocket v1.5.3` (BSD-2-Clause).

## Configuration

`adapters.discord.instances[]` fields (AstrBot names, with short aliases):

| Key | Alias | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `name` | | no | `discord` / `discord-N` | Unique instance name |
| `discord_token` | `bot_token`, `token` | yes | | Discord Bot Token |
| `discord_proxy` | `proxy` | no | | Optional HTTP(S)/SOCKS5 proxy for REST + Gateway |
| `discord_allow_bot_messages` | | no | `false` | Forward messages from other bots (own messages always filtered) |
| `discord_command_register` | | no | `true` | Accepted for compatibility; slash commands are not registered |
| `discord_api_base` | | no | `https://discord.com/api/v10` | REST API base |
| `discord_gateway_url` | | no | | Optional explicit Gateway URL (default discovered via `/gateway/bot`) |
| `reconnect` | | no | `true` | Reconnect after Gateway failure |
| `reconnect_interval_seconds` | | no | `5` | Reconnect delay |

`plugin.register` declares `network`, `events`, `send_message`, `adapter`;
grant the sensitive `network` permission before start.

## Ported scope

- Discord Gateway v10 WebSocket client: HELLO/heartbeat, IDENTIFY
  (intents GUILDS, GUILD_MESSAGES, DIRECT_MESSAGES, MESSAGE_CONTENT),
  READY, **RESUME** (stores `session_id`/`resume_gateway_url`/last sequence,
  sends op 6 RESUME on reconnect, handles RESUMED; op 9 clears the session and
  re-identifies; op 7 keeps the session), MESSAGE_CREATE, MESSAGE_UPDATE,
  MESSAGE_DELETE, optional proxy.
- Inbound `MESSAGE_CREATE`: guild channels (`message_type:"group"`,
  `group_id` = channel id) and DMs (`private`), content parsed into
  text/at segments (leading bot self-mention stripped), reply reference,
  image attachments (`image/*`) and non-image attachments as `file` segments
  with URL/name/mime/size metadata, embeds converted to text (author, title,
  description, fields, URL, footer), stickers converted to text segments,
  timestamp, self/bot filtering.
- `MESSAGE_UPDATE` emits `kind:"notice"`, `type:"notice.message_update"`,
  `notice_type:"message_update"` with new text; `MESSAGE_DELETE` emits
  `notice_type:"message_delete"` with message/channel ids. Own edits are
  filtered.
- Sender role for guild messages resolved best-effort from
  `GET /guilds/{id}` + `/roles` (`owner`, `admin` for ADMINISTRATOR roles,
  otherwise `member`, cached 5 min; defaults to `member` on API failure).
- Outbound `adapter.send`: text, at (`<@id>`, `@everyone`), reply
  (`message_reference`), images and non-image files/video/audio by URL
  (fetched then uploaded) or in-memory bytes via multipart; DMs opened via
  `POST /users/@me/channels`. Content longer than 2000 characters is split
  into multiple messages on newline/space boundaries (mention tokens kept
  intact; reply reference on the first chunk, attachments on the first chunk).
- `adapter.api`: `get_status`, `get_login_info`; any other action returns
  `not supported`.
- `adapter.poll` drains `adapter.emit` calls; `adapter.instances` reports
  name/bot_id/uin/nickname/online/url.

## Not implemented / limits

- No sharding, slash command registration, interactions/buttons, reactions,
  threads, local file-path uploads, or message delete/edit REST operations.
- Partial `MESSAGE_UPDATE` payloads without `author` are emitted with empty
  sender info; embeds/stickers are flattened to plain text, not structured
  fields.
- Privileged Message Content intent must be enabled in the Discord
  Developer Portal for message text to arrive.
- `discord_command_register` is accepted but ignored.

## Build & test

```bash
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../../dist/discord.dll
# Linux/macOS: replace .dll with .so / .dylib
```

License: AGPL-3.0-or-later (see `LICENSE`). Third-party:
`github.com/gorilla/websocket` BSD-2-Clause.