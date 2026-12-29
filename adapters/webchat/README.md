# webchat — 独立 WebChat HTTP/WebSocket 外置适配器

移植自 AstrBot `astrbot/core/platform/sources/webchat`，作为 wzai 外置适配器插件（Go c-shared）运行。适配器自带一个轻量独立聊天服务（HTTP + WebSocket），不依赖 / 不占用 wzai 宿主 WebUI 端口。

## 功能

- **独立 HTTP/WebSocket 服务**（监听 `host:port`）：
  - `GET /`：聊天页面（token 输入并保存 sessionStorage、连接时自动加载历史、附件上传发送、流式 chunk 展示）。
  - `GET /api/health`：健康检查（`ok`、实例名、在线状态、WebSocket 客户端数）。
  - `POST /api/message`（别名 `/api/send`）：接收 JSON `{"conversation_id","user_id","username","nickname","text","message","attachments"}`；`message` 可为字符串、段数组、`{"segments":[...]}` 或 `{"text":"..."}`；`attachments` 可携带附件 bytes（`data`）或元数据，转为入站事件与媒体段。
  - `GET /api/history?conversation_id=...`：返回最近消息历史（内存保存最近 `max_history` 条，默认 200；配置 `history_path` 时以原子临时文件+rename 方式持久化 JSON，重启自动加载并裁剪到上限）。
  - `POST /api/upload`：multipart 上传附件（字段 `file` 或 `attachment`，受 `max_upload_bytes` 限制与请求体上限保护），返回附件元数据与下载 URL；配置 `media_dir` 时原子写入该目录。
  - `GET /api/attachments/{id}`：下载/内联显示附件（`?download=1` 作为附件下载），支持 `Authorization: Bearer`/`X-Webchat-Token`/`?token=` 鉴权；内存附件存储有数量与总字节上限并淘汰最旧项。
  - `GET /api/events`（别名 `/api/stream`）：SSE 事件流，推送 `message`/`user_message`/`message_deleted`/`stream_chunk` 等广播事件（含心跳注释）。
  - `WS /ws`：双向 WebSocket 聊天；客户端可发 JSON 消息（或纯文本），支持查询参数 `conversation_id`、`user_id`、`username` 作为默认值；服务端推送用户消息 `user_message`、bot 回复 `message`（`from:"bot"`）、删除通知 `message_deleted`、流式 `stream_chunk` 与 `ack`；消息段支持 `attachment` 元数据/bytes 附件自动转存为下载 URL。
  - 可选 `token` 鉴权：配置后 `/api/*`（含上传/下载/SSE）与 `/ws` 需要 `Authorization: Bearer <token>`、`X-Webchat-Token` 或 `?token=`（`GET /` 页面本身不拦截）。
- **入站事件**：
  - 所有消息为 `message_type=private`，`adapter=webchat`，`bot_id=实例名`，`message_id` 自动生成（`wc-...`，也可由请求传入）。
  - 字段包含 `text`、`user_id`、`sender{user_id,nickname,role:"member"}`、`message`（`{segments,raw_message}`，规范化保留 `text/at/image/reply/file/audio/video/record/face`）、`time`（秒）、`raw_message`，并记录 `user_id → conversation_id` 映射。
- **出站发送（`adapter.send`）**：
  - 解析消息段，生成广播对象 `{"type":"message","from":"bot","conversation_id","user_id","message_id","text","message":{segments,raw_message},"time","sender"}`，广播给所有 WebSocket/SSE 客户端并写入（持久化）历史。
  - `conversation_id` 优先取目标 `group_id`，否则按目标 `user_id` 查入站映射；返回 `message_id`（`wb-...`）。
  - 出站段 `attachment.data` bytes 自动转存为附件存储/`media_dir`，广播时替换为 `id`/`url` 元数据。
- **管理 API（`adapter.api`）**：`get_status`、`get_login_info`、`delete_msg`（按 `message_id`/`id` 删除历史并广播 `message_deleted`，缺少 ID 报错）、`stream_chunk`（别名 `stream_delta`：参数 `conversation_id`/`user_id`/`stream_id`/`delta`/`done`，广播流式增量事件）。
- **实例与队列**：启动时绑定监听端口并同步上报 `bot_connected`；`adapter.instances` 返回监听 URL 与在线状态；`adapter.poll` 排空有界队列（上限 4096）。

## 配置

```yaml
adapters:
  webchat:
    instances:
      - name: "webchat-main"
        host: "127.0.0.1"
        port: 18080          # 注意避开 wzai WebUI（默认 6185）
        token: ""            # 可选访问令牌
        history_path: ""     # 可选：历史持久化 JSON 文件
        max_history: 200
        media_dir: ""        # 可选：附件落盘目录
        max_upload_bytes: 10485760
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 否 | `webchat` | 实例唯一名，同时作为 `bot_id` |
| `host` | 否 | `127.0.0.1` | 监听地址；对外提供可设 `0.0.0.0` |
| `port` | 是 | `18080` | 监听端口，需避开 wzai WebUI 默认端口 `6185` |
| `token` | 否 | | 可选 Bearer Token；为空表示不鉴权 |
| `history_path` | 否 | | 历史持久化 JSON 文件路径；为空仅内存保存 |
| `max_history` | 否 | `200` | 历史最大条数（1..5000） |
| `media_dir` | 否 | | 上传附件落盘目录；为空仅内存保存 |
| `max_upload_bytes` | 否 | `10485760` | 单附件上传大小上限（字节，最大 64 MiB） |

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限（监听端口与 WebSocket 服务），需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- 独立 HTTP/WS 聊天服务、入站事件转换、出站广播与有界历史（可选 `history_path` 原子持久化）。
- 文本/at/image/reply/file/audio/video/record/face 段保留；WebSocket 多客户端广播；可选 token 鉴权。
- 附件 multipart 上传、附件下载/鉴权、bytes 附件自动转存与 WS 消息附件元数据。
- `delete_msg` 删除历史并广播；SSE `/api/events`（`/api/stream`）事件流；`stream_chunk` 流式增量事件；页面历史加载/附件上传/流式展示。

未实现 / 限制：
- 未接入 AstrBot WebUI / 数据库会话历史；不提供跨实例共享存储，持久化仅为单 JSON 文件（历史附件 bytes 已转存为元数据不内嵌）。
- 附件存储为进程内存（可选写入 `media_dir`），重启后内存索引清空；不下载远端 `attachment.url`，不校验媒体内容/病毒。
- 流式输出为简单 `stream_chunk` 广播事件，不维护 `WebChatQueueMgr` 的 request/back-queue 语义与自动聚合终稿。
- SSE 订阅不做按 conversation 过滤（客户端自行按 `conversation_id` 过滤），慢客户端缓冲满时丢弃事件。
- `delete_msg` 仅从本适配器历史删除并广播，不撤回外部平台消息；多实例间不同步。
- 单条 WS/HTTP 消息体上限 2 MiB（附件走 `/api/upload`）；未做反向代理/限流，生产对外暴露时建议配置 `token` 并置于防火墙之后。

## 构建与测试

```bash
cd adapters/webchat
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "-s -w" -o webchat.dll .
# Linux: webchat.so | macOS: webchat.dylib
```

## 第三方依赖与许可

- `github.com/gorilla/websocket v1.5.3` — BSD-3-Clause（纯 Go，用于 WebSocket 聊天服务）。
- 其余仅使用 Go 标准库。

本项目代码基于 AstrBot 对应适配器行为移植（AstrBot 为 AGPL-3.0），遵循仓库 `AGPL-3.0-or-later` 许可。
