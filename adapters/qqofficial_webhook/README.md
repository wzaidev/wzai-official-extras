# qqofficial_webhook — QQ 机器人官方 API（Webhook）

移植自 AstrBot `astrbot/core/platform/sources/qqofficial_webhook`，作为 wzai 外置适配器插件运行。

## 功能

- **入站**：内置 HTTP 回调服务器（默认 `0.0.0.0:6196`，路径 `/astrbot-qo-webhook/callback`，与 AstrBot 一致，均可配置）。
  - `op == 13` 回调校验：校验 `event_ts` / `plain_token` 格式，按 AstrBot 方式用 `app_secret` 构造 32 字节 Ed25519 seed，对 `event_ts + plain_token` 签名，返回 `{"plain_token","signature"}`。
  - 普通事件：校验 `X-Signature-Ed25519` + `X-Signature-Timestamp` 对 `timestamp + body` 的 Ed25519 签名，失败返回 401。
  - 重放保护：拒绝 `X-Signature-Timestamp` 超出 `replay_window_seconds`（默认 300s）的请求；按事件 ID 与签名哈希双重去重，重复回调返回 `{"opcode":12}`。
  - 请求体限制 1 MiB（超限 413），仅允许 POST。
- **事件转换**：与 `qqofficial` 相同的消息转换（群 `GROUP_AT_MESSAGE_CREATE`/`GROUP_MESSAGE_CREATE`、频道 `AT_MESSAGE_CREATE`/`MESSAGE_CREATE`、私聊 `C2C_MESSAGE_CREATE`/`DIRECT_MESSAGE_CREATE`），支持文本/at/引用/附件（含 MIME/大小元数据）/表情，过滤自身消息；补齐统一字段 `event_id`、`sub_type`、`raw_message`、`message` 等。
- **交互事件**：`INTERACTION_CREATE` 解析为 `kind: "interaction"` 事件（button/modal 类型、`interaction.button_id/button_data/message_id/chat_type`），支持 API `respond_interaction` 回复。
- **登录**：后台使用 `app_id`/`app_secret` 获取 access token 并调用 `GET /users/@me` 获取机器人 openid/昵称；回调监听不依赖登录完成，启动即上报 `bot_connected`。
- **出站**：与 `qqofficial` 相同的 REST 发送：文本、@、引用（`msg_id`）、媒体（群/C2C URL/本地/Base64 上传 `/v2/{groups,users}/{id}/files` 后 `msg_type:7`；频道图片 URL 或 multipart `/channels/{id}/files` 上传）。
- **API**：`get_status`（含实际监听 `address` 与 `path`）、`get_login_info`、`get_user_info`（`/v2/users/{id}/info` 带缓存）、`download_attachment`、`respond_interaction`；`delete_msg` 返回不支持。
- **安全**：不记录 `app_secret` 与 token；body 限制、签名校验 fail-closed 与时间戳重放窗口；媒体下载受 `media_max_bytes` 限制。

## 配置

```yaml
adapters:
  qqofficial_webhook:
    instances:
      - name: "qq-webhook"
        app_id: "102xxxxx"
        app_secret: "你的 AppSecret"
        sandbox: false
        host: "0.0.0.0"
        port: 6196
        path: "/astrbot-qo-webhook/callback"
        replay_window_seconds: 300
        media_max_bytes: 10485760
        profile_cache_seconds: 600
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 是 | | 实例唯一名 |
| `app_id` | 是 | | QQ 机器人 AppID（兼容 `appid`） |
| `app_secret` | 是 | | AppSecret，同时作为 Ed25519 回调签名密钥（兼容 `secret`） |
| `sandbox` | 否 | `false` | 出站 REST 使用沙箱域名 |
| `host` | 否 | `0.0.0.0` | 监听地址（兼容 AstrBot `callback_server_host`） |
| `port` | 否 | `6196` | 监听端口；`0` 表示由系统分配临时端口（可通过 `get_status` 查询） |
| `path` | 否 | `/astrbot-qo-webhook/callback` | 回调路径 |
| `bot_id` | 否 | `app_id` | 宿主侧 `bot_id` |
| `replay_window_seconds` | 否 | `300` | 签名时间戳允许偏差窗口（秒，0-3600） |
| `media_max_bytes` | 否 | `10485760` | 媒体/附件大小上限（字节，上限 100 MiB） |
| `profile_cache_seconds` | 否 | `600` | 用户资料缓存 TTL（秒） |

QQ 开放平台后台的 Webhook 回调地址需指向 `http(s)://<你的域名或公网地址>:<port><path>`。

### 权限

声明 `["adapter","events","send_message","log","network"]`；`network` 为敏感权限，需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- 独立 Webhook HTTP 服务、严格签名校验、op13 校验签名、签名/事件 ID 去重与时间戳重放窗口、事件转换、REST 发送。
- 文本/@/引用/图片 URL 发送，群/C2C 本地/Base64/URL 图片/语音/视频/文件上传后 `msg_type:7`，频道图片上传发送。
- `INTERACTION_CREATE` 解析/事件投递与 `respond_interaction` 回复 API。
- 入站附件元数据（URL/MIME/大小）与 `download_attachment` API；用户资料 `/v2/users/{id}/info` 查询缓存与事件昵称缺失补全。

未实现 / 限制：
- AstrBot 的“统一 Webhook 模式”（`unified_webhook_mode` / `webhook_uuid`），本插件只启动独立回调端口。
- 原生 Markdown/键盘按钮消息发送、分片上传、主动群发限制逻辑、群资料/成员专属接口。
- `delete_msg`（平台不支持）。
- 与 AstrBot 一致：签名校验使用以 `app_secret` 派生 seed 的 Ed25519 密钥；带时间戳的普通回调必须在 `replay_window_seconds` 内，请确保网关原样转发 body 字节与时间戳头（op13 回调校验不校验时间戳）。

## 构建与测试

```bash
cd adapters/qqofficial_webhook
go test ./...
go build -buildmode=c-shared -o qqofficial_webhook.dll .
# Linux: -o qqofficial_webhook.so  | macOS: -o qqofficial_webhook.dylib
```

仅使用 Go 标准库。c-shared 构建需要 cgo + C 工具链；`CGO_ENABLED=0 go test ./...` 可运行。

## 许可

`AGPL-3.0-or-later`（仓库许可）。行为移植自 AstrBot `qqofficial_webhook` / `qqofficial`（上游 AGPL-3.0）。
