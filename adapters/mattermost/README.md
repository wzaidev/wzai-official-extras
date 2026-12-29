# Mattermost adapter (wzai external plugin)

Mattermost adapter for wzai, ported from AstrBot's
`astrbot/core/platform/sources/mattermost`. It is an independent Go module
compiled as a `c-shared` plugin. Third-party dependency:
`github.com/gorilla/websocket v1.5.3` (BSD-2-Clause).

## Configuration

`adapters.mattermost.instances[]` fields (AstrBot names, with short aliases):

| Key | Alias | Required | Default | Description |
| --- | --- | --- | --- | --- |
| `name` | | no | `mattermost` / `mattermost-N` | Unique instance name |
| `mattermost_url` | `url` | yes | | Mattermost base URL (`http(s)://host`) |
| `mattermost_bot_token` | `token` | yes | | Bot account access token |
| `mattermost_team` | `team` | no | | Optional team identifier (stored, not required for REST v4 calls) |
| `mattermost_reconnect_delay` | | no | `5` | Reconnect delay seconds (rounded up) |
| `reconnect` | | no | `true` | Reconnect on disconnect |
| `reconnect_interval_seconds` | | no | `5` | Reconnect delay override |

`plugin.register` declares `network`, `events`, `send_message`, `adapter`;
grant the sensitive `network` permission before start.

## Ported scope

- REST v4 login via `GET /users/me`, WebSocket
  `ws(s)://<url>/api/v4/websocket` with `authentication_challenge`, heartbeat
  ping/pong with read deadlines, read-limit guarding and reconnect loop.
- Inbound `posted` events: ignores system posts (`post.type` non-empty), own
  messages (`user_id` == bot id), and duplicate post ids (5 minute cache);
  channel vs direct (`channel_type == "D"`), channel display name, sender
  nickname from `sender_name`, text with `@botUsername` mention converted to
  at segment (and removed from text), reply via `root_id` (preserved on
  outbound as `root_id`), image attachments and non-image file attachments
  resolved via `GET /files/{id}/info` into `image`/`file` segments with
  URL/name/mime/size metadata; sender role from
  `GET /channels/{id}/members/{user_id}` (`channel_owner`→owner,
  `channel_admin`/`team_admin`/`system_admin`→admin, otherwise `member`;
  cached 5 min, defaults to `member` on error).
- Inbound post edits/deletions (`post_edited`/`post_deleted`) emit
  `kind:"notice"` events with `notice_type:"message_update"` (new text in
  `text`) and `notice_type:"message_delete"`; `reaction_added`/
  `reaction_removed` emit notices with target post id in `message_id` and
  emoji name in `comment`/`text`.
- Outbound `adapter.send`: text, at (`@name`, `@all`), reply (`root_id`),
  images and non-image files/video/audio by URL or bytes uploaded via
  multipart `POST /files`; private targets open a direct channel via
  `POST /channels/direct` (cached).
- `adapter.api`: `get_status`, `get_login_info`; other actions return
  `not supported`.
- `adapter.poll` drains `adapter.emit` calls; `adapter.instances` reports
  name/bot_id/nickname/online/url.

## Not implemented / limits

- No buttons/actions/webhooks, threads listing, team management, local
  file-path uploads, downloading inbound file bytes (segments carry metadata
  and the authenticated `/api/v4/files/{id}` URL only), or outbound post
  editing/deletion/reactions.
- `mattermost_team` is accepted and stored for compatibility but not used by
  the REST v4 calls implemented here.
- `adapter.api` has no platform-specific Mattermost calls (returns
  `not supported`).

## Build & test

```bash
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -o ../../dist/mattermost.dll
# Linux/macOS: replace .dll with .so / .dylib
```

License: AGPL-3.0-or-later (see `LICENSE`). Third-party:
`github.com/gorilla/websocket` BSD-2-Clause.