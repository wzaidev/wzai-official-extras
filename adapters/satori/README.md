# satori — Satori 协议外置适配器

移植自 AstrBot `astrbot/core/platform/sources/satori`，作为 wzai 外置适配器插件（Go c-shared）运行，连接 Satori 实现的事件 WebSocket 并通过 HTTP API 发送消息。

## 功能

- **WebSocket 事件连接**：
  - 连接 `endpoint`（`ws://`/`wss://`），携带 Bearer Token（如已配置）并发送 `op=3 IDENTIFY`（`body.token`，有序列号时附带 `body.sn`）。
  - 处理 `op=4 READY`：读取 `body.logins`（可多个登录账号），为每个 `login.user.id` 上报 `bot_connected`；无 `logins` 时以实例名为 bot。
  - 处理 `op=0 EVENT`：`message-created` 转为 wzai 事件，更新 `sn`；`interaction/button` 按钮交互转为 `kind=notice`、`notice_type=interaction/button`、`type=notice.interaction.button`（`message_id` 为按钮 id，`text` 含按钮 id/arguments，保留 guild/channel/operator 信息）。
  - 处理 `op=5 META` 更新序列号，服务器 `op=1 PING` 回复 `op=2 PONG`；周期发送 `op=1 PING` 心跳（`heartbeat_interval`）。
  - 自动重连：`auto_reconnect`（默认 `true`），指数退避（`reconnect_delay` 起步、上限 60s、最多 10 次连续失败）。
- **入站消息**：
  - 有 `guild.id` → `message_type=group`（`group_id=channel.id`、`group_name=guild.name`，便于发送时直接作为 `channel_id`）；否则 `private`。
  - 过滤自身消息（`user.id == login.user.id`）。
  - Satori XML 内容解析：文本、`<at id="" name=""/>`、`<img/image src=""/>`、`<quote id="">`/`message.quote` → `reply` 段，`<br/>` 换行；`<file src name size mime>`、`<audio>/<record src>`、`<video src>` 生成带元数据的 `file/audio/video` 段，`<face id name>` 生成 `face` 段；解析失败降级为去标签文本。
  - `sender.role` 取 `member.role`（缺失为 `member`，群角色规范化为 `owner/admin/member`）。
  - 记录私聊 `user_id → channel_id` 映射（私聊收到的 `channel.id`），供发送私聊时使用；未命中缓存时回退调用 `POST /user.channel.create` 查询并缓存，仍失败才回退 `user_id`。
- **出站发送（`adapter.send`）**：
  - `POST {api_base_url}/message.create`，body `{"channel_id": "...", "content": "...", "resources": [...]}`；请求头 `Authorization: Bearer <token>`、`satori-platform`、`satori-user-id`（来自对应登录账号）。
  - 消息段转 Satori XML：文本转义、`at` → `<at id="..."/>`（或 `name`）、`image` → `<img src="..."/>`、`file/audio/video` → 对应 XML 元素、`face` 输出文本占位、`reply` → `<reply id="..."/>`。
  - 媒体上传：`image/file/audio/video` 的 `attachment.data`、`base64://`、`data:`、本地文件路径（受 `max_upload_bytes` 限制）或 HTTP(S) URL；需要上传时 multipart 调用 `POST {api_base_url}/upload`（字段 `file`），将返回的 `url`/`id` 写入内容并在 `message.create` 附带 `resources` 元数据。
  - 响应兼容 `{code,data}` 包装与裸对象；提取 `data.id`/`message_id` 返回，缺失时生成本地 ID。
- **管理 API（`adapter.api`）**：`get_status`、`get_login_info`、`delete_msg`（`POST {api_base_url}/message.delete`）、`get_guild`（`POST /guild.get`，带 TTL 缓存）、`get_guild_members`（`POST /guild.member.list`，带 TTL 缓存）、`get_guild_member`（从缓存/成员列表按 `user_id` 查找）。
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
        max_upload_bytes: 10485760
        cache_ttl: 300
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
| `max_upload_bytes` | 否 | `10485760` | `/upload` 媒体上传大小上限（字节，最大 64 MiB） |
| `cache_ttl` | 否 | `300` | `guild.get`/`guild.member.list` 缓存时间（秒） |

兼容 AstrBot 配置键：`satori_endpoint`、`satori_api_base_url`、`satori_token`、`satori_auto_reconnect`、`satori_heartbeat_interval`、`satori_reconnect_delay`。

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限，需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- Satori WebSocket 事件握手/心跳/READY/EVENT 核心流程及自动重连。
- `message-created` 入站消息（文本/at/图片/引用/文件/音频/视频/face 元数据）转换与自身消息过滤。
- `interaction/button` 按钮交互事件转为 notice 事件。
- `message.create` 文本/at/图片/文件/音频/视频/reply 发送、媒体 `/upload` 与 `resources` 元数据、`message.delete`、`get_status`/`get_login_info`。
- `guild.get`/`guild.member.list`/`guild.member.get`（基于成员列表缓存）查询与 `get_guild`/`get_guild_members`/`get_guild_member` API；私聊 `user.channel.create` 兜底映射。

未实现 / 限制：
- 入站媒体只保留 XML 属性元数据与 URL，不自动下载转码或保存附件字节。
- `/upload` 具体响应格式因 Satori 实现而异，目前兼容 `{code,data}` 包装的 `id`/`url`；`resources` 字段可能被不支持的实现忽略。
- 未实现好友/群列表等其余 Satori HTTP API；仅提供上述查询动作。
- 多登录账号共享一个实例连接；`adapter.send` 按 `bot_id` 匹配登录账号，匹配不到时使用该实例首个登录账号。
- 群/成员缓存仅驻留内存，且未在入站消息中自动回填缺失的 sender.role（仅使用事件 `member.role`）。
- 私聊发送依赖入站缓存或 `user.channel.create`；两者都不可用时回退使用 `user_id` 作为 `channel_id`。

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
