# aiocqhttp — OneBot v11 外置适配器（AstrBot aiocqhttp 移植）

移植自 AstrBot `astrbot/core/platform/sources/aiocqhttp`，作为 wzai 外置适配器插件（Go c-shared）运行。配置字段与 wzai 内置 `onebotv11` 尽量保持一致，并兼容 AstrBot 的 `ws_reverse_*` 字段以便互通。

## 功能

- **传输模式（`protocol`）**：
  - `ws`（正向 WebSocket，默认）：连接 `ws://host:port/path`（`host` 也可直接写 `ws://...`/`wss://...`），支持自定义 `headers` 与 `Authorization: Bearer <token>`；连接后调用 `get_login_info` 上报 `bot_connected`；按 `reconnect`/`reconnect_interval`/`max_reconnect_attempts` 重连。
  - `ws-reverse`（反向 WebSocket）：本地监听 `host:port`（默认 AstrBot 风格 `0.0.0.0:6199`），OneBot 实现以 `X-Self-ID` 与 Bearer/`access_token` 连接；按 `X-Client-Role` 区分 `Event`（仅收事件，不发起 API，不调用 `get_login_info`）、`API`（仅处理 API 调用，忽略事件）与 `Universal`（默认），多连接按 `self_id` 路由且发送/API 跳过 Event-only 连接；对每个 API 连接调用 `get_login_info`（失败回退 `X-Self-ID`/`self_id`/实例名）。
  - `http`：本地监听 `host:port` 的 `path`（默认 `/onebot`）接收 OneBot HTTP POST 事件（校验 token 与可选 `X-Signature: sha1=<hex>` HMAC-SHA1 签名，返回 204），并通过 `api_base_url`（默认 `http://127.0.0.1:5700`）调用 OneBot HTTP API；可选在 `sse_path`（默认 `/events`）提供 GET SSE 事件流（推送收到的原始事件 JSON，需 token）。
- **入站事件**：
  - `message`/`message_sent`：转换为 `message_type=group/private`、`type=message.<type>`，字段含 `bot_id`(self_id)、`user_id`、`group_id`、`group_name`、`message_id`、`time`、`raw_message`、`sender{user_id,nickname,card,role}`、`message{segments,raw_message}`。
  - 过滤自身消息：`user_id == self_id`（或等于会话 bot_id）以及 `post_type=message_sent` 均丢弃。
  - 消息段数组与 CQ 码字符串均支持：`text`、`at`（`qq`/`user_id`）、`image`（`file`/`url`）、`reply`（`id`/`message_id`）、`face`（`id`）、`record/audio`、`video`、`file`（`file`/`url`/`name`）、`forward`（`id`/`forward_id`）；其他段降级为 `[type]` 文本占位。
  - 群 `sender.role` 规范化为 `owner/admin/member`；无群角色/私聊为 `member`。
  - **群成员角色查询/缓存**：入站群消息对 `member` 角色异步调用 `get_group_member_info`（3s 超时，按 `group_id+user_id` 缓存 `member_cache_ttl`，失败缓存 30s 并降级 `member`，并补全缺失的 card/nickname）；`adapter.api` 的 `get_group_member_info` 同样使用缓存并标记 `degraded`。
  - 额外转发 `notice`、`request` 与非 lifecycle/heartbeat 的 `meta_event` 事件（`kind/type/notice_type/request_type/...`）。
- **出站发送（`adapter.send`）**：
  - 群聊调用 `send_group_msg`（`group_id`、`message`）；私聊调用 `send_private_msg`（`user_id`、`message`）。
  - `message_format` 控制出站格式：`array`（默认）发送段数组，`string` 发送 CQ 码字符串（文本与参数按 OneBot 规则转义 `& [ ] ,`）。
  - 段转换：`text`、`at`（`qq`；缺失回退 `user_id`/`name`）、`image`（`attachment` URL/file/base64 或段 `url/file`）、`face`（`id`）、`record/video/file`（附件或 `file/url`，文件名写入 `name`）、`forward`（`id`）、`reply`（`id`）；未知段降级文本占位。
  - 返回 OneBot 结果的 `message_id`（字符串化），缺失时生成本地 ID。
- **管理 API（`adapter.api`）**：
  - `get_status`：在线状态、`bot_id`、昵称、传输协议。
  - `get_login_info`：调用 OneBot `get_login_info` 动作，失败时回退缓存账号信息。
  - `delete_msg`：调用 OneBot `delete_msg` 动作（`message_id` 数字自动转换）。
  - `get_group_member_info`：带缓存的群成员查询，失败降级返回 `role=member` 与 `degraded=true`。
  - 其他任意 `action` 原样透传为 OneBot v11 API 调用（`params` JSON 对象），返回 `data`。
- **实例与队列**：`adapter.instances` 返回实例协议/URL/bot 状态；`adapter.poll` 排空有界队列（上限 4096）。

## 配置

```yaml
adapters:
  aiocqhttp:
    instances:
      - name: "onebot-main"
        protocol: "ws"          # ws | ws-reverse | http
        host: "127.0.0.1"       # ws: OneBot 服务地址；ws-reverse/http: 本地监听地址
        port: 3001
        path: "/"               # http 模式默认 /onebot
        token: ""               # access_token，可留空
        secret: ""              # http 模式可选 X-Signature HMAC-SHA1 密钥
        sse_path: "/events"     # http 模式可选 SSE 事件流路径
        message_format: "array" # array | string (CQ 码)
        member_cache_ttl: 300
        reconnect: true
        reconnect_interval: 3000
        max_reconnect_attempts: 0
        # api_base_url: "http://127.0.0.1:5700"  # protocol=http 时使用
        # self_id: ""                            # get_login_info 失败时的 bot_id 兜底
```

AstrBot 旧字段可直接使用（自动推断 `protocol: ws-reverse`）：

```yaml
adapters:
  aiocqhttp:
    instances:
      - name: "aiocqhttp"
        ws_reverse_host: "0.0.0.0"
        ws_reverse_port: 6199
        ws_reverse_token: "your-token"
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 否 | `aiocqhttp` | 实例唯一名 |
| `protocol` | 否 | `ws`（使用旧字段时为 `ws-reverse`） | `ws` / `ws-reverse` / `http` |
| `host` | 是 | `127.0.0.1`（ws-reverse 默认 `0.0.0.0`） | 正向连接地址或本地监听地址，可带 `ws://`/`wss://` |
| `port` | 是 | `3001`（ws-reverse 默认 `6199`） | 端口 |
| `path` | 否 | `/`（http 默认 `/onebot`） | WS/HTTP 路径 |
| `token` | 否 | | OneBot access token（兼容 `access_token`、`ws_reverse_token`） |
| `secret` | 否 | | HTTP 事件 `X-Signature` HMAC-SHA1 密钥；为空不校验签名 |
| `sse_path` | 否 | `/events` | HTTP 模式 GET SSE 事件流路径 |
| `message_format` | 否 | `array` | 出站消息格式：`array` 段数组 / `string` CQ 码 |
| `member_cache_ttl` | 否 | `300` | `get_group_member_info` 缓存时间（秒） |
| `reconnect` | 否 | `true` | 仅 `ws` 正向模式自动重连 |
| `reconnect_interval` | 否 | `3000` | 重连间隔（毫秒） |
| `max_reconnect_attempts` | 否 | `0` | 最大重连次数，0 为无限 |
| `headers` | 否 | | 正向 WS 额外请求头（对象） |
| `api_base_url` | 否 | `http://127.0.0.1:5700` | `http` 模式的 OneBot HTTP API 地址 |
| `self_id` | 否 | | `get_login_info` 失败时的 bot_id 兜底 |
| `ws_reverse_host` / `ws_reverse_port` / `ws_reverse_token` | 否 | | AstrBot aiocqhttp 兼容字段 |

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限，需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- OneBot v11 正向 WS、反向 WS（事件/API/Universal 角色区分与 self_id 路由）、HTTP 事件（token + `X-Signature` 校验 + 可选 SSE 事件流）+ HTTP API 三种传输；AstrBot `ws_reverse_*` 字段兼容。
- 群/私聊消息转换、自身消息过滤、消息段数组与 CQ 字符串解析（text/at/image/reply/face/record/video/file/forward）。
- 群/私聊消息发送（段数组或 CQ 码字符串）；OneBot API 透传与 `get_status`/`get_login_info`/`delete_msg`/`get_group_member_info`。
- 群成员角色查询缓存与失败降级 member；通知/请求/非心跳元事件转发。

未实现 / 限制：
- `record/video/file/forward` 仅做元数据/引用文件透传与文本占位，不做媒体上传、下载、转码或合并转发节点展开；未实现按钮/交互卡片（ActionRow/Button/inline_keyboard/markdown）。
- `get_group_member_info` 仅用于群消息角色补全与 API 查询，不查询群信息/成员列表/陌生人资料；缓存仅驻留内存。
- 反向 WS 角色依赖 OneBot 实现发送 `X-Client-Role`；未提供该头时按 Universal 处理；Event-only 连接不调用 `get_login_info`，使用 `X-Self-ID` 兜底。
- HTTP 模式不实现正向 SSE 客户端拉取；仅提供本地 GET SSE 事件广播；`X-Signature` 支持 `sha1=<hex>` HMAC-SHA1。
- 未实现 `send_group_forward_msg`/`send_private_forward_msg`、文件上传、请求处理（`set_friend_add_request` 等，需通过 `adapter.api` 透传）。
- `routing_params`（`self_id`）不随发送 API 附带；多账号场景按会话 `bot_id` 匹配，匹配不到返回错误。
- `protocol=http` 启动后异步调用 `get_login_info` 上报 `bot_connected`；若 OneBot HTTP API 不可达会回退 `self_id`/实例名。

## 构建与测试

```bash
cd adapters/aiocqhttp
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "-s -w" -o aiocqhttp.dll .
# Linux: aiocqhttp.so | macOS: aiocqhttp.dylib
```

## 第三方依赖与许可

- `github.com/gorilla/websocket v1.5.3` — BSD-3-Clause（纯 Go，用于正向/反向 OneBot v11 WebSocket）。
- 其余仅使用 Go 标准库。

本项目代码基于 AstrBot 对应适配器行为移植（AstrBot 为 AGPL-3.0），遵循仓库 `AGPL-3.0-or-later` 许可。
