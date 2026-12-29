# dingtalk — 钉钉机器人官方 API（Stream 模式）

移植自 AstrBot `astrbot/core/platform/sources/dingtalk`，作为 wzai 外置适配器插件运行，实现 **Stream 模式** 核心路径。

## 功能

- **入站（Stream WebSocket）**：
  - `POST https://api.dingtalk.com/v1.0/gateway/connections/open` 注册订阅并获取 `endpoint` + `ticket`。
  - 连接 `wss://...?...ticket=...`，订阅 `/v1.0/im/bot/messages/get`（CALLBACK）、`/v1.0/card/instances/callback` 与（`enable_events` 时）`/v1.0/event/callback`（EVENT）。
  - 处理 `SYSTEM` `ping`（回复 ACK）、`disconnect`/`kickout`（重连）；所有回调帧按钉钉 Stream 协议返回 `{"code":200,"headers":{"contentType":"application/json","messageId":...},"message":"OK","data":...}`。
  - 断线重连：初始延迟由 `reconnect_interval_seconds`（默认 10s）起指数退避至 300s，稳定连接超过 300s 后重置。
- **消息转换**：`text`、`richText`（文本 + 图片）、`picture`、`audio`/`voice`、`file`、`video`；群 `atUsers` 转为 at 段（过滤机器人自身）；`isAdmin` 映射为 `admin`，否则群成员为 `member`；`senderId` 去掉 `$:LWCP_v1:$` 前缀；记录 `senderStaffId` 用于私聊回复；过滤自身消息。
- **事件/卡片**：`EVENT` topic 帧（任意 topic，如 `/v1.0/event/callback`）转为 `kind: "event"` / `type: "event.<topic>"` 宿主事件并保留 `event_data`；卡片回调 topic 转为 `kind: "interaction"` / `type: "interaction.card"` 事件，解析 `cardInstanceId`/`outTrackId`、`userId`/`staffId`、`conversationId`、`actionIds`、`cardPrivateData` 等。
- **入站媒体**：`picture`/`richText`/`audio`/`file`/`video` 的 `downloadCode` 或 `fileKey` 通过 `POST /v1.0/robot/messageFiles/download` 换取下载地址；`download_inbound_media` 默认开启时再下载 bytes（受 `media_max_bytes` 限制），写入段 `url`、`base64`、`size`、`mime` 元数据。API `download_media` 也可按需下载返回 base64。
- **出站（REST）**：
  - 群：`POST /v1.0/robot/groupMessages/send`（`openConversationId`、`robotCode`、`msgKey`、`msgParam`）。
  - 私聊：`POST /v1.0/robot/oToMessages/batchSend`（`userIds: [staffId]`，优先使用记录到的 `senderStaffId`）。
  - Token：`POST /v1.0/oauth2/accessToken`（`appKey`/`appSecret`），缓存并在 401 时刷新重试。
  - 文本支持 `sampleText`（默认）或 `markdown: true` 时 `sampleMarkdown`；@ 段收集 `atUsers` 并写入 `msgParam.atUsers`；`reply` 段以引用前缀（`[引用 #id]` / Markdown `> 引用 #id`）写入文本。
  - 图片 URL 使用 `sampleImageMsg`（`photoURL`）；本地/Base64 图片、文件、语音、视频先通过 multipart `POST /v1.0/robot/messageFiles/upload?robotCode=...` 上传（`file` 字段），再按 `sampleFile`/`sampleAudio`/`sampleVideo` 发送（上传返回 URL 的图片仍用 `sampleImageMsg`）。
- **API**：`get_status`、`get_login_info`、`download_media`；`delete_msg` 返回不支持。
- **安全**：不记录 client_secret/access token；媒体上传/下载受 `media_max_bytes` 限制。

## 配置

```yaml
adapters:
  dingtalk:
    instances:
      - name: "ding-main"
        client_id: "你的 ClientID/AppKey"
        client_secret: "你的 ClientSecret/AppSecret"
        robot_code: ""          # 默认使用 client_id
        markdown: false
        reconnect: true
        reconnect_interval_seconds: 10
        enable_events: true
        download_inbound_media: true
        media_max_bytes: 10485760
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 是 | | 实例唯一名 |
| `client_id` | 是 | | 钉钉机器人应用 ClientID（兼容 `app_key`） |
| `client_secret` | 是 | | 钉钉机器人应用 ClientSecret（兼容 `app_secret`） |
| `robot_code` | 否 | `client_id` | 发送接口使用的 `robotCode` |
| `markdown` | 否 | `false` | 文本消息使用 `sampleMarkdown` 而不是 `sampleText` |
| `bot_id` | 否 | `client_id` | 宿主侧 `bot_id` |
| `reconnect` | 否 | `true` | 断线自动重连 |
| `reconnect_interval_seconds` | 否 | `10` | 初始重连延迟（秒） |
| `enable_events` | 否 | `true` | 订阅并转发 `EVENT` topic 帧 |
| `download_inbound_media` | 否 | `true` | 入站媒体解析下载地址并下载 bytes/Base64（关闭时仅解析 URL） |
| `media_max_bytes` | 否 | `10485760` | 入站/出站媒体大小上限（字节，上限 100 MiB） |

### 权限

声明 `["adapter","events","send_message","log","network"]`；`network` 为敏感权限，需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- Stream 模式连接/订阅/ACK/重连核心路径。
- 机器人单聊/群聊消息回调转 wzai 事件（含 `richText`、图片/语音/文件/视频与 `download_code`/`file_key` 元数据）；入站媒体通过机器人 API 解析下载 URL 并下载 bytes/Base64。
- `EVENT` 事件订阅转发与卡片回调解析为宿主事件/交互事件。
- 文本（sampleText/sampleMarkdown）、@（`sampleText`/`sampleMarkdown` + `atUsers` 元数据并保留文本 `@id`）、引用前缀、图片 URL（`sampleImageMsg`）发送；私聊 `senderStaffId` 映射。
- 本地/Base64/URL 图片、文件、语音、视频上传（multipart `/v1.0/robot/messageFiles/upload`）并用 `sampleFile`/`sampleAudio`/`sampleVideo`/`sampleImageMsg` 发送。

未实现 / 限制：
- 按钮卡片创建/投递、卡片更新响应（回调仅 ACK `{"response":null}` 并转发事件）未实现。
- 钉钉机器人 REST 不提供原生引用字段，`reply` 段以文本引用前缀近似；`atUsers` 是否生效取决于钉钉群/单聊接口对 `msgParam` 的字段支持。
- 语音转码（amr/silk）、视频封面生成未实现；上传接口返回字段以 `downloadCode`/`mediaId`/`url` 兼容解析。
- `delete_msg` 不支持。

## 构建与测试

```bash
cd adapters/dingtalk
go test ./...
go build -buildmode=c-shared -o dingtalk.dll .
# Linux: -o dingtalk.so  | macOS: -o dingtalk.dylib
```

需要 cgo + C 工具链；`CGO_ENABLED=0 go test ./...` 也可运行。

## 第三方依赖与许可

- `github.com/gorilla/websocket v1.5.3` — BSD-3-Clause（纯 Go，用于钉钉 Stream WebSocket）。
- 其余仅使用 Go 标准库。

本项目代码基于 AstrBot 对应适配器行为移植（AstrBot 为 AGPL-3.0），遵循仓库 `AGPL-3.0-or-later` 许可。
