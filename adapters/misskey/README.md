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
| `misskey_default_cw` | | no | | Default content warning for `notes/create` when no `cw` segment is sent |
| `misskey_enable_typing` | | no | `false` | Best-effort `chat/typing` call before private/room chat send |
| `misskey_replay_missed` | | no | `true` | Replay missed mention/reply/quote notifications via `i/notifications` after streaming reconnect |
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
  renote/quote segment from `note.renote`/`renoteId` (with quoted text/user
  metadata and `quote_id` fallback), CW (`note.cw`) and sensitive markers
  (`isSensitive` on note/files) exposed as `cw`/`sensitive` event fields,
  polls parsed into a text segment (`[poll]` with choices/votes) and appended
  to `text`, image files (`type image/*`) with sensitive metadata, timestamp,
  sender nickname/card, self messages filtered. Notes use
  `message_type:"group"` with `group_id` = note id so a reply targets the note
  via `notes/create` `replyId`.
- Inbound chat messages (`messaging:newChatMessage` / `newChatMessage`):
  private chat (`message_type:"private"`) and room messages
  (`message_type:"group"`, `group_id` = room id, room name, owner→`owner`
  role), reply metadata from `replyId`/`reply`; room ids are cached for
  outbound routing.
- Streaming reconnect: after a previous stream connection, the adapter calls
  `POST /api/i/notifications` with `sinceId` = last streamed notification id
  and replays unseen mention/reply/quote notifications (deduplicated), when
  `misskey_replay_missed=true`.
- Outbound `adapter.send`:
  - private → `chat/messages/create-to-user` (`toUserId`, `text`, optional
    `replyId` from reply segment, optional single `fileId`); with
    `misskey_enable_typing=true` a best-effort `chat/typing` call is made;
  - group room → `chat/messages/create-to-room` (`toRoomId`, `text`,
    optional `replyId`, `fileIds`, best-effort typing); selected when the
    group id was seen as a room or uses the `room:<id>` prefix;
  - otherwise group → `notes/create` (`text`, `visibility`, `localOnly`,
    `replyId` = group id or reply segment, `renoteId` from renote/quote
    segment or `renote:<id>`/`quote:<id>` route prefixes, `cw` from `cw`
    segment / text segment `cw` field / `misskey_default_cw`, `fileIds`);
    `note:<id>` prefix forces note mode;
  - images and non-image files/video/audio by bytes or URL uploaded through
    `drive/files/create`; `at` segments resolve `@username` (via segment name
    or `users/show`).
- `adapter.api`: `get_status`, `get_login_info`; other actions return
  `not supported`.
- `adapter.poll` drains `adapter.emit` calls; `adapter.instances` reports
  name/bot_id/nickname/online/url.

## Not implemented / limits

- No reactions, `specified` visibility user list handling, chat message
  history replay (reconnect replay covers mention/reply/quote notifications
  only, not chat messages), or structured poll creation outbound.
- `chat/typing` is best-effort and depends on the instance version; errors are
  ignored. Non-image inbound file segments are still skipped (outbound upload
  of non-image segments is supported).
- Room vs note routing for a raw `group_id` relies on the in-memory room
  cache populated from inbound room events; use `room:<id>` / `note:<id>` /
  `renote:<id>` / `quote:<id>` prefixes to be explicit (cache resets on
  restart).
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