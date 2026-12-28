# satori — Satori 协议外置适配器

移植自 AstrBot `astrbot/core/platform/sources/satori`，作为 wzai 外置适配器插件（Go c-shared）运行，连接 Satori 实现的事件 WebSocket 并通过 HTTP API 发送消息。

## 功能

- **WebSocket 事件连接**：
  - 连接 `endpoint`（`ws://`/`wss://`），携带 Bearer Token（如已配置）并发送 `op=3 IDENTIFY`（`body.token`，有序列号时附带 `body.sn`）。
  - 处理 `op=4 READY`：读取 `body.logins`（可多个登录账号），为每个 `login.user.id` 上报 `bot_connected`；无 `logins` 时以实例名为 bot。
  - 处理 `op=0 EVENT`：`message-created` 转为 wzai 事件，更新 `sn`；`interaction/button` 忽略。
  - 处理 `op=5 META` 更新序列号，服务器 `op=1 PING` 回复 `op=2 PONG`；周期发送 `op=1 PING` 心跳（`heartbeat_interval`）。
  - 自动重连：`auto_reconnect`（默认 `true`），指数退避（`reconnect_delay` 起步、上限 60s、最多 10 次连续失败）。
- **入站消息**：
  - 有 `guild.id` → `message_type=group`（`group_id=channel.id`、`group_name=guild.name`，便于发送时直接作为 `channel_id`）；否则 `private`。
  - 过滤自身消息（`user.id == login.user.id`）。
  - Satori XML 内容解析：文本、`<at id="" name=""/>`、`<img/image src=""/>`、`<quote id="">`/`message.quote` → `reply` 段，`<br/>` 换行，`file/audio/video/face` 转为文本占位；解析失败降级为去标签文本。
  - `sender.role` 取 `member.role`（缺失为 `member`，群角色规范化为 `owner/admin/member`）。
  - 记录私聊 `user_id → channel_id` 映射（私聊收到的 `channel.id`），供发送私聊时使用；未知时回退 `user_id`。
- **出站发送（`adapter.send`）**：
  - `POST {api_base_url}/message.create`，body `{"channel_id": "...", "content": "..."}`；请求头 `Authorization: Bearer <token>`、`satori-platform`、`satori-user-id`（来自对应登录账号）。
  - 消息段转 Satori XML：文本转义、`at` → `<at id="..."/>`（或 `name`）、`image` → `<img src="..."/>`（支持 `attachment.data` 生成 data URL）、`reply` → `<reply id="..."/>`。
  - 响应兼容 `{code,data}` 包装与裸对象；提取 `data.id`/`message_id` 返回，缺失时生成本地 ID。
- **管理 API（`adapter.api`）**：`get_status`、`get_login_info`、`delete_msg`（`POST {api_base_url}/message.delete`）。
- **实例与队列**：`adapter.instances` 返回实例/登录状态；`adapter.poll` 排空有界队列（上限 4096）。

## 配置

```yaml
adapters:
  satori:
    instances:
      - name: "satori-main"
        endpoint: "ws://localhost:5140/satori/v1/events"
        api_base_url: "http://localhost:5140/satori/v1"
        token: ""
        auto_reconnect: true
        heartbeat_interval: 10
        reconnect_delay: 5
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 否 | `satori` | 实例唯一名 |
| `endpoint` | 是 | `ws://localhost:5140/satori/v1/events` | 事件 WebSocket 地址 |
| `api_base_url` | 否 | `http://localhost:5140/satori/v1` | HTTP API 根地址 |
| `token` | 否 | | Satori Token |
| `auto_reconnect` | 否 | `true` | 断线自动重连 |
| `heartbeat_interval` | 否 | `10` | 心跳间隔（秒） |
| `reconnect_delay` | 否 | `5` | 重连基础延迟（秒） |

兼容 AstrBot 配置键：`satori_endpoint`、`satori_api_base_url`、`satori_token`、`satori_auto_reconnect`、`satori_heartbeat_interval`、`satori_reconnect_delay`。

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限，需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- Satori WebSocket 事件握手/心跳/READY/EVENT 核心流程及自动重连。
- `message-created` 入站消息（文本/at/图片/引用）转换与自身消息过滤。
- `message.create` 文本/at/图片(reference)/reply 发送、`message.delete`、`get_status`/`get_login_info`。

未实现 / 限制：
- 按钮交互事件（`interaction/button`）与交互回调解码未实现，直接忽略。
- 入站媒体不下载/转码：`file/audio/record/video` 仅生成占位文本，不生成附件段；`img` 仅保留 URL。
- 出站不支持本地文件读取/上传；`image` 仅支持 URL 或 `attachment.data` data URL，`file/record/video` 等段不发送。
- 未实现 `guild.get`/`guild.member.list`/好友/群列表等 Satori HTTP API 的自动查询；`adapter.api` 仅支持 `get_status`/`get_login_info`/`delete_msg`。
- 多登录账号共享一个实例连接；`adapter.send` 按 `bot_id` 匹配登录账号，匹配不到时使用该实例首个登录账号。
- 私聊发送依赖入站缓存 `channel_id`；未收到过该用户消息时回退使用 `user_id` 作为 `channel_id`（部分 Satori 实现可能需要真实私聊 channel id）。

## 构建与测试

```bash
cd adapters/satori
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "-s -w" -o satori.dll .
# Linux: satori.so | macOS: satori.dylib
```

## 第三方依赖与许可

- `github.com/gorilla/websocket v1.5.3` — BSD-3-Clause（纯 Go，用于 Satori 事件 WebSocket）。
- 其余仅使用 Go 标准库。

本项目代码基于 AstrBot 对应适配器行为移植（AstrBot 为 AGPL-3.0），遵循仓库 `AGPL-3.0-or-later` 许可。
