# aiocqhttp — OneBot v11 外置适配器（AstrBot aiocqhttp 移植）

移植自 AstrBot `astrbot/core/platform/sources/aiocqhttp`，作为 wzai 外置适配器插件（Go c-shared）运行。配置字段与 wzai 内置 `onebotv11` 尽量保持一致，并兼容 AstrBot 的 `ws_reverse_*` 字段以便互通。

## 功能

- **传输模式（`protocol`）**：
  - `ws`（正向 WebSocket，默认）：连接 `ws://host:port/path`（`host` 也可直接写 `ws://...`/`wss://...`），支持自定义 `headers` 与 `Authorization: Bearer <token>`；连接后调用 `get_login_info` 上报 `bot_connected`；按 `reconnect`/`reconnect_interval`/`max_reconnect_attempts` 重连。
  - `ws-reverse`（反向 WebSocket）：本地监听 `host:port`（默认 AstrBot 风格 `0.0.0.0:6199`），OneBot 实现以 `X-Self-ID` 与 Bearer/`access_token` 连接；支持多个连接会话；对每个连接调用 `get_login_info`（失败回退 `X-Self-ID`/`self_id`/实例名）。
  - `http`：本地监听 `host:port` 的 `path`（默认 `/onebot`）接收 OneBot HTTP POST 事件（校验 token，返回 204），并通过 `api_base_url`（默认 `http://127.0.0.1:5700`）调用 OneBot HTTP API。
- **入站事件**：
  - `message`/`message_sent`：转换为 `message_type=group/private`、`type=message.<type>`，字段含 `bot_id`(self_id)、`user_id`、`group_id`、`group_name`、`message_id`、`time`、`raw_message`、`sender{user_id,nickname,card,role}`、`message{segments,raw_message}`。
  - 过滤自身消息：`user_id == self_id`（或等于会话 bot_id）以及 `post_type=message_sent` 均丢弃。
  - 消息段数组与 CQ 码字符串均支持：`text`、`at`（`qq`/`user_id`）、`image`（`file`/`url`）、`reply`（`id`/`message_id`）；其他段降级为 `[type]` 文本占位。
  - 群 `sender.role` 规范化为 `owner/admin/member`；无群角色/私聊为 `member`。
  - 额外转发 `notice`、`request` 与非 lifecycle/heartbeat 的 `meta_event` 事件（`kind/type/notice_type/request_type/...`）。
- **出站发送（`adapter.send`）**：
  - 群聊调用 `send_group_msg`（`group_id`、`message` 段数组）；私聊调用 `send_private_msg`（`user_id`、`message`）。
  - 段转换：`text`、`at`（`qq`；缺失回退 `user_id`/`name`）、`image`（`attachment` URL/file/base64 或段 `url/file`，转 `{"type":"image","data":{"file":...}}`）、`reply`（`id`）；未知段降级文本占位。
  - 返回 OneBot 结果的 `message_id`（字符串化），缺失时生成本地 ID。
- **管理 API（`adapter.api`）**：
  - `get_status`：在线状态、`bot_id`、昵称、传输协议。
  - `get_login_info`：调用 OneBot `get_login_info` 动作，失败时回退缓存账号信息。
  - `delete_msg`：调用 OneBot `delete_msg` 动作（`message_id` 数字自动转换）。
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
- OneBot v11 正向 WS、反向 WS、HTTP 事件 + HTTP API 三种传输；AstrBot `ws_reverse_*` 字段兼容。
- 群/私聊消息转换、自身消息过滤、消息段数组与 CQ 字符串解析（text/at/image/reply）。
- 群/私聊消息发送；OneBot API 透传与 `get_status`/`get_login_info`/`delete_msg`。
- 通知/请求/非心跳元事件转发。

未实现 / 限制：
- 仅完整支持 `text/at/image/reply` 四种段；`face/record/video/file/forward/node` 等入站与出站均降级为文本占位（不做媒体上传/下载/转发）。
- 按钮/交互卡片（ActionRow/Button/inline_keyboard/markdown）未实现。
- @ 群成员时不调用 `get_group_member_info`/`get_stranger_info` 补全昵称；不查询群信息/成员列表。
- 反向 WS 不区分 OneBot 的 Event-only / API-only / Universal 角色，默认同一连接可收发事件与 API 调用；多连接共享同一 runtime，事件按 `self_id` 归属。
- HTTP 模式不校验 OneBot 的 `X-Signature` 请求头（仅校验 access token）；不实现 HTTP SSE；不支持正向 HTTP 轮询事件。
- 出站未实现合并转发（`send_group_forward_msg`/`send_private_forward_msg`）、文件上传、请求处理（`set_friend_add_request` 等，需通过 `adapter.api` 透传）。
- `routing_params`（`self_id`）不随发送 API 附带；单账号场景无影响。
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
