# Misskey adapter (wzai external plugin)

Misskey adapter for wzai, ported from AstrBot's
`astrbot/core/platform/sources/misskey`. It is an independent Go module
compiled as a `c-shared` plugin. Third-party dependency:
`github.com/gorilla/websocket v1.5.3` (BSD-2-Clause).

## Configuration

`adapters.misskey.instances[]` fields (AstrBot names, with short aliases):

| Key | Alias | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `name` | | no | `misskey` / `misskey-N` | Unique instance name |
| `misskey_instance_url` | `url` | yes | | Instance base URL (`http(s)://host`) |
| `misskey_token` | `token` | yes | | Access token (sent as `i` in JSON body and streaming query) |
| `misskey_default_visibility` | | no | `public` | `public`/`home`/`followers`/`specified` for `notes/create` |
| `misskey_local_only` | | no | `false` | `localOnly` for `notes/create` |
| `misskey_enable_chat` | | no | `true` | Subscribe to `messaging`/`messagingIndex` channels |
| `misskey_enable_file_upload` | | no | `true` | Allow image upload via `drive/files/create`; false returns `not supported` |
| `misskey_upload_folder` | | no | | Optional drive folder id for uploads |
| `websocket` | `misskey_websocket`, `misskey_enable_streaming` | no | `true` | Streaming WebSocket for inbound events; false = REST only (send/API only) |
| `max_message_length` | | no | `3000` | Outbound text length limit |
| `reconnect` | | no | `true` | Reconnect after disconnect |
| `reconnect_interval_seconds` | | no | `5` | Reconnect delay |

`plugin.register` declares `network`, `events`, `send_message`, `adapter`;
grant the sensitive `network` permission before start.

## Ported scope

- REST auth via `POST /api/i`, streaming WebSocket
  `ws(s)://<url>/streaming?i=<token>`, channel subscriptions `main`,
  `messaging`, `messagingIndex` (chat subscription optional).
- Inbound notifications (`main:notification` / top-level `notification`):
  `mention`, `reply`, `quote` where the bot is mentioned by `@username`
  (optional `@host`) / `mentions` array / reply target; note text parsed into
  text/at segments for the bot mention, reply segment from `note.reply`,
  image files (`type image/*`), timestamp, sender nickname/card, self
  messages filtered. Notes use `message_type:"group"` with `group_id` = note
  id so a reply targets the note via `notes/create` `replyId`.
- Inbound chat messages (`messaging:newChatMessage` / `newChatMessage`):
  private chat (`message_type:"private"`) and room messages
  (`message_type:"group"`, `group_id` = room id, room name, owner→`owner`
  role); room ids are cached for outbound routing.
- Outbound `adapter.send`:
  - private → `chat/messages/create-to-user` (`toUserId`, `text`, optional
    single `fileId`);
  - group room → `chat/messages/create-to-room` (`toRoomId`, `text`,
    `fileIds`); selected when the group id was seen as a room or uses the
    `room:<id>` prefix;
  - otherwise group → `notes/create` (`text`, `visibility`, `localOnly`,
    `replyId` = group id or reply segment, `fileIds`); `note:<id>` prefix is
    also accepted to force note mode;
  - images by bytes or URL uploaded through `drive/files/create`; `at`
    segments resolve `@username` (via segment name or `users/show`).
- `adapter.api`: `get_status`, `get_login_info`; other actions return
  `not supported`.
- `adapter.poll` drains `adapter.emit` calls; `adapter.instances` reports
  name/bot_id/nickname/online/url.

## Not implemented / limits

- No renote/quote/renote creation, polls, CW content warnings, reactions,
  disabled upload error message beyond `not supported`, non-image file
  segments, chat message reply/quote, or `specified` visibility user list
  handling.
- Room vs note routing for a raw `group_id` relies on the in-memory room
  cache populated from inbound room events; use `room:<id>` / `note:<id>`
  prefixes to be explicit (cache resets on restart).
- Streaming reconnect does NOT replay missed notifications.
- `adapter.api` has no platform-specific Misskey calls (returns
  `not supported`).

## Build & test

```bash
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../../dist/misskey.dll
# Linux/macOS: replace .dll with .so / .dylib
```

License: AGPL-3.0-or-later (see `LICENSE`). Third-party:
`github.com/gorilla/websocket` BSD-2-Clause.