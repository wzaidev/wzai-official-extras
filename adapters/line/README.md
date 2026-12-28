# line — LINE Messaging API 外置适配器

移植自 AstrBot `astrbot/core/platform/sources/line`，作为 wzai 外置适配器插件（Go c-shared）运行：本地监听 LINE Webhook（校验签名）接收事件，并通过 LINE Messaging API 发送回复/推送。

## 功能

- **Webhook 接收**：
  - 监听 `host:port` 的 `path`（默认 `127.0.0.1:8080/line/webhook`），`POST` 接收事件；额外提供 `GET /health`。
  - 校验 `X-Line-Signature`：以 `channel_secret` 对原始请求体做 HMAC-SHA256 并 Base64，常量时间比较；签名错误返回 400。
  - 读取 `destination` 与 `events[]`，按 `webhookEventId` 做去重（30 分钟窗口），忽略 `standby` 模式、非 `message` 事件（follow/unfollow/postback 等）与重复投递。
- **入站消息转 wzai 事件**：
  - `source.type=group/room` → `message_type=group`（`group_id=groupId/roomId`、`group_name` 若存在）；`user` → `private`。
  - 过滤无消息体的消息；`time` 毫秒时间戳归一化为秒。
  - `text`：按 `mention.mentionees` 的 UTF-16 `index/length` 切分为 `text` + `at` 段（`type=user` 为 at，其他保留文本）。
  - `image`：`contentProvider.type=external` 且带 `originalContentUrl` 时生成 `image` 段，否则 `[image]` 占位。
  - `video`/`audio`/`file`/`sticker`/`location` 转为对应文本占位。
  - 记录最近 `replyToken`（按 bot+目标 ID，60 秒过期）供回复时优先使用。
  - `sender.role` 固定为 `member`（LINE 无群角色信息）。
- **出站发送（`adapter.send`）**：
  - 文本段合并为 LINE `text` 消息（裁剪至 5000 字符）；`at` 段降级为 `@name` 文本；`image` 仅支持 `https://` URL（生成 `image` 消息，`originalContentUrl`/`previewImageUrl` 同 URL）；`reply` 段忽略。
  - 每批最多 5 条消息；首批发优先使用请求中的 `reply_token` 或入站缓存的 `replyToken` 调 `/v2/bot/message/reply`，失败或无 token 时回退 `/v2/bot/message/push`；后续批次使用 push。
  - 请求头 `Authorization: Bearer <channel_token>`；返回本地生成的 `line-<ts>-<n>` 消息 ID（LINE API 不返回消息 ID）。
- **管理 API（`adapter.api`）**：
  - `get_status`：在线状态、webhook URL 等。
  - `get_login_info`：调用 `GET /v2/bot/info` 返回 `user_id/nickname/picture_url`。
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

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限，需管理员批准后才会启动（本地监听端口同样使用该权限）。

## 移植范围与未实现项

已实现：
- Webhook HTTP 服务、签名校验、事件去重、文本/@/外链图片入站转换。
- 文本/@/https 图片发送，`reply` 优先并回退 `push`，每批 5 条。
- `get_status`/`get_login_info`；`delete_msg` 明确不支持。

未实现 / 限制：
- 未实现 AstrBot 统一 Webhook 路由（`webhook_uuid`），改为适配器自带独立 HTTP 监听端口。
- Postback/按钮回调、模板/按钮消息未实现（postback 事件被忽略）。
- 入站媒体下载未实现：LINE 托管的 image/video/audio/file 不调用 `api-data.line.me` 下载，只生成占位文本；外链图片仅保留 URL；视频封面/语音转码（ffmpeg）未实现。
- 出站仅支持文本与 https 图片；音频/视频/文件/模板/按钮/位置等未实现，非 https 图片降级为 `[image]` 文本。
- `sender.nickname` 直接使用 `user_id`（不查询群成员资料）。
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
