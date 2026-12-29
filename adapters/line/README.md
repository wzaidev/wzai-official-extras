# line — LINE Messaging API 外置适配器

移植自 AstrBot `astrbot/core/platform/sources/line`，作为 wzai 外置适配器插件（Go c-shared）运行：本地监听 LINE Webhook（校验签名）接收事件，并通过 LINE Messaging API 发送回复/推送。

## 功能

- **Webhook 接收**：
  - 监听 `host:port` 的 `path`（默认 `127.0.0.1:8080/line/webhook`），`POST` 接收事件；额外提供 `GET /health`。
  - 校验 `X-Line-Signature`：以 `channel_secret` 对原始请求体做 HMAC-SHA256 并 Base64，常量时间比较；签名错误返回 400。
  - 读取 `destination` 与 `events[]`，按 `webhookEventId` 做去重（30 分钟窗口），忽略 `standby` 模式、重复投递与不支持的 follow/unfollow 等事件。
- **入站消息转 wzai 事件**：
  - `source.type=group/room` → `message_type=group`（`group_id=groupId/roomId`、`group_name` 若存在）；`user` → `private`。
  - 过滤无消息体的消息；`time` 毫秒时间戳归一化为秒。
  - `text`：按 `mention.mentionees` 的 UTF-16 `index/length` 切分为 `text` + `at` 段（`type=user` 为 at，其他保留文本）。
  - `image`：`contentProvider.type=external` 且带 `originalContentUrl` 时生成 `image` 段，否则 `[image]` 占位。
  - `template/buttons/confirm/flex` 解析 `text/title/altText/content` 为文本消息；`video`/`audio`/`file`/`sticker`/`location` 转为对应文本占位。
  - **Postback/按钮回调**：`type=postback` 转为 `kind=notice`、`notice_type=postback`、`type=notice.postback`，`text` 为 `postback.data`，`raw_message` 保留完整 postback JSON（含 params），并照常缓存 replyToken。
  - **Quick reply**：消息携带 `quickReply` 时追加 `quick_reply` 元数据段（`items` JSON 与 `count`），文本解析保持原样。
  - 记录最近 `replyToken`（按 bot+目标 ID，60 秒过期）供回复时优先使用。
  - **会员资料**：入站事件可调用 `GET /v2/bot/profile/{userId}`（带 800ms 超时与 `profile_cache_ttl` 缓存）填充 `sender.nickname`，失败时回退 user_id。
  - **媒体下载**：`download_media=true` 时对 image/video/audio/file 调用 `GET {data_api_base_url}/v2/bot/message/{id}/content` 下载（受 `max_media_bytes` 限制），生成含 `attachment.data`/MIME/大小的媒体段；配置 `media_dir` 时以原子写入落盘到本地文件（`attachment.file`）。
  - `sender.role` 固定为 `member`（LINE 无群角色信息）。
- **出站发送（`adapter.send`）**：
  - 文本段合并为 LINE `text` 消息；超过 5000 字符时按 rune 分片为多条 text 消息（不再截断）；`at` 段降级为 `@name` 文本；`image` 仅支持 `https://` URL（生成 `image` 消息，`originalContentUrl`/`previewImageUrl` 同 URL）；`reply` 段忽略。
  - 每批最多 5 条消息；首批发优先使用请求中的 `reply_token` 或入站缓存的 `replyToken` 调 `/v2/bot/message/reply`，失败或无 token 时回退 `/v2/bot/message/push`；后续批次使用 push。
  - 请求头 `Authorization: Bearer <channel_token>`；返回本地生成的 `line-<ts>-<n>` 消息 ID（LINE API 不返回消息 ID）。
- **管理 API（`adapter.api`）**：
  - `get_status`：在线状态、webhook URL 等。
  - `get_login_info`：调用 `GET /v2/bot/info` 返回 `user_id/nickname/picture_url`。
  - `get_profile`：按 `user_id` 查询/缓存会员资料（`nickname/display_name/picture_url/status_message/language`）。
  - `get_message_content`：按 `message_id` 下载媒体内容，返回 `mime/size/saved_path/data`（base64）。
  - `delete_msg`：明确返回不支持（LINE Messaging API 无撤回接口）。
- **实例**：`bot_id` 固定为实例名 `name`（LINE 无登录握手）；启动时同步返回 `bot_connected`；`adapter.instances` 显示监听地址与在线状态。

## 配置

```yaml
adapters:
  line:
    instances:
      - name: "line-main"
        channel_token: "LINE Channel Access Token"
        channel_secret: "LINE Channel Secret"
        host: "127.0.0.1"
        port: 8080
        path: "/line/webhook"
        api_base_url: "https://api.line.me"
        data_api_base_url: "https://api-data.line.me"
        download_media: false
        media_dir: ""              # 可选：下载媒体落盘目录
        max_media_bytes: 10485760
        profile_cache_ttl: 300
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 否 | `line` | 实例唯一名，同时作为 `bot_id` |
| `channel_token` | 是 | | Channel Access Token（兼容 `channel_access_token`） |
| `channel_secret` | 是 | | Channel Secret，用于 Webhook 签名校验 |
| `host` | 否 | `127.0.0.1` | Webhook 监听地址（对外暴露可设 `0.0.0.0`） |
| `port` | 否 | `8080` | Webhook 监听端口 |
| `path` | 否 | `/line/webhook` | Webhook 路径 |
| `api_base_url` | 否 | `https://api.line.me` | LINE API 地址 |
| `data_api_base_url` | 否 | `https://api-data.line.me` | 媒体内容下载 API 地址 |
| `download_media` | 否 | `false` | 入站事件是否自动下载媒体内容 |
| `media_dir` | 否 | | 媒体落盘目录（为空则仅保留 bytes） |
| `max_media_bytes` | 否 | `10485760` | 媒体下载大小上限（字节，最大 64 MiB） |
| `profile_cache_ttl` | 否 | `300` | 会员资料缓存时间（秒） |

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限，需管理员批准后才会启动（本地监听端口同样使用该权限）。

## 移植范围与未实现项

已实现：
- Webhook HTTP 服务、HMAC 签名校验、事件去重、文本/@/外链图片/模板/quick reply/postback 入站转换。
- 文本/@/https 图片发送，超长文本按 5000 rune 分片，`reply` 优先并回退 `push`，每批 5 条。
- 会员资料查询与缓存填充昵称（`get_profile`）；媒体内容下载与原子落盘（`get_message_content` / 自动下载）。
- `get_status`/`get_login_info`；`delete_msg` 明确不支持。

未实现 / 限制：
- 未实现 AstrBot 统一 Webhook 路由（`webhook_uuid`），改为适配器自带独立 HTTP 监听端口。
- 出站不支持模板/按钮/quick reply/音频/视频/文件/位置消息；非 https 图片降级为 `[image]` 文本，媒体 bytes 不能直接推送（LINE 要求可公网访问的 HTTPS URL）。
- 入站媒体自动下载默认关闭，下载失败仅记录日志并保留 `[image]/[video]/[audio]/[file]` 占位；视频封面/语音转码（ffmpeg）未实现。
- 会员资料查询为同步且超时 800ms，失败时昵称回退 user_id；不查询群成员资料（LINE 无此 API）。
- LINE 每次只能回复/推送最多 5 条消息；超出时按 5 条分批。
- `delete_msg` 不支持；`get_status` 不主动调用 LINE API 检查 token 有效性。

## 构建与测试

```bash
cd adapters/line
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "-s -w" -o line.dll .
# Linux: line.so | macOS: line.dylib
```

## 第三方依赖与许可

- 仅使用 Go 标准库（`net/http`、`crypto/hmac`、`encoding/json` 等）。

本项目代码基于 AstrBot 对应适配器行为移植（AstrBot 为 AGPL-3.0），遵循仓库 `AGPL-3.0-or-later` 许可。
