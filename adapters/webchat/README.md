# webchat — 独立 WebChat HTTP/WebSocket 外置适配器

移植自 AstrBot `astrbot/core/platform/sources/webchat`，作为 wzai 外置适配器插件（Go c-shared）运行。适配器自带一个轻量独立聊天服务（HTTP + WebSocket），不依赖 / 不占用 wzai 宿主 WebUI 端口。

## 功能

- **独立 HTTP/WebSocket 服务**（监听 `host:port`）：
  - `GET /`：简单聊天页面（含 WebSocket 客户端）。
  - `GET /api/health`：健康检查（`ok`、实例名、在线状态、WebSocket 客户端数）。
  - `POST /api/message`（别名 `/api/send`）：接收 JSON `{"conversation_id","user_id","username","nickname","text","message"}`；`message` 可为字符串、段数组、`{"segments":[...]}` 或 `{"text":"..."}`，转为入站事件。
  - `GET /api/history?conversation_id=...`：返回最近消息历史（内存保存最近 200 条，含用户消息与 bot 回复）。
  - `WS /ws`：双向 WebSocket 聊天；客户端可发 JSON 消息（或纯文本），支持查询参数 `conversation_id`、`user_id`、`username` 作为默认值；服务端推送用户消息 `user_message`、bot 回复 `message`（`from:"bot"`）与 `ack`。
  - 可选 `token` 鉴权：配置后 `/api/*` 与 `/ws` 需要 `Authorization: Bearer <token>`、`X-Webchat-Token` 或 `?token=`（`GET /` 页面本身不拦截）。
- **入站事件**：
  - 所有消息为 `message_type=private`，`adapter=webchat`，`bot_id=实例名`，`message_id` 自动生成（`wc-...`，也可由请求传入）。
  - 字段包含 `text`、`user_id`、`sender{user_id,nickname,role:"member"}`、`message`（`{segments,raw_message}`，规范化保留 `text/at/image/reply`）、`time`（秒）、`raw_message`，并记录 `user_id → conversation_id` 映射。
- **出站发送（`adapter.send`）**：
  - 解析消息段，生成广播对象 `{"type":"message","from":"bot","conversation_id","user_id","message_id","text","message":{segments,raw_message},"time","sender"}`，广播给所有 WebSocket 客户端并写入历史。
  - `conversation_id` 优先取目标 `group_id`，否则按目标 `user_id` 查入站映射；返回 `message_id`（`wb-...`）。
- **管理 API（`adapter.api`）**：`get_status`、`get_login_info`；`delete_msg` 不支持。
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
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 否 | `webchat` | 实例唯一名，同时作为 `bot_id` |
| `host` | 否 | `127.0.0.1` | 监听地址；对外提供可设 `0.0.0.0` |
| `port` | 是 | `18080` | 监听端口，需避开 wzai WebUI 默认端口 `6185` |
| `token` | 否 | | 可选 Bearer Token；为空表示不鉴权 |

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限（监听端口与 WebSocket 服务），需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- 独立 HTTP/WS 聊天服务、入站事件转换、出站广播与内存历史。
- 文本/at/image/reply 段保留；WebSocket 多客户端广播；可选 token 鉴权。

未实现 / 限制：
- 未接入 AstrBot WebUI / 数据库会话历史 / 附件存储：历史仅保存在内存（最多 200 条，重启清空），不提供图片/语音/文件上传下载端点。
- AstrBot WebChat 的流式输出、`reasoning`/`complete`/`ui_action_result`/交互视图/按钮（ActionRow）等事件类型未实现；`adapter.send` 一次性广播完整消息。
- 不支持多轮流式增量队列（`WebChatQueueMgr` 的 request/back-queue 语义）；HTTP 客户端需通过 `/api/history` 或 WebSocket 获取回复。
- 入站图片/at 等仅保留为消息段元数据，不下载或校验媒体内容。
- `delete_msg` 不支持。
- 不校验消息长度上限；生产对外暴露时建议配置 `token` 并置于反向代理/防火墙之后。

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
