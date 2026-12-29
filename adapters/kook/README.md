# kook — KOOK OpenAPI + Gateway WebSocket 外置适配器

移植自 AstrBot `astrbot/core/platform/sources/kook`，作为 wzai 外置适配器插件（Go c-shared）运行，实现 KOOK 机器人核心收发路径。

## 功能

- **认证与连接**：
  - `GET /api/v3/user/me`（`Authorization: Bot <token>`）获取机器人 `id/username/nickname` 并上报 `bot_connected`。
  - `GET /api/v3/gateway/index` 获取 Gateway WebSocket 地址，支持 `resume/sn/session_id` 参数；也可通过 `gateway_url` 固定地址。
  - Gateway 文本帧 JSON 与二进制帧 zlib 解压；处理信令 `0 MESSAGE`、`1 HELLO`、`2/3 PING/PONG`、`4 RESUME_ACK`、`5 RECONNECT`。
  - 心跳发送 `{"s":2,"sn":...}`；断线指数退避重连（`reconnect_delay` → `max_reconnect_delay`）。
- **入站消息转 wzai 事件**：
  - `channel_type=GROUP` → `message_type=group`（`group_id=target_id`、`group_name=extra.channel_name`）；`PERSON` → `private`；`BROADCAST` 按群处理。
  - 过滤机器人自身消息（`author_id == bot_id`）与普通系统消息（type 255；按钮回调除外）。
  - KMarkdown/Text：解析 `(met)id(met)`、`(met)all(met)`、`(rol)name(rol)` 为 `at` 段，结合 `extra.kmarkdown.mention_part` 补全昵称；其余为 `text` 段。
  - Card（type 10）：递归提取卡片文本/标题与图片 `src`（支持 content 为 JSON 字符串）。
  - Image（type 2）保留图片 URL 为 `image` 段；Video/File/Audio 转为 `[video]`/`[file]`/`[audio]` 文本占位。
  - 按钮交互：type 255 且 `extra.type=message_btn_click`（或 content/extra.body 携带 type/value/msg_id/user_id）转为 `kind=notice`、`notice_type=message_btn_click`，`text` 为按钮 value，并填充 `message_id`/`operator_id`/`group_id`。
  - 支持 `quote` 字段生成 `reply` 段；消息时间由 `msg_timestamp` 毫秒归一化为秒。
  - `sender.role` 取 `extra.role`（缺失时为 `member`，群角色规范化为 `owner/admin/member`）。
- **出站发送（`adapter.send`）**：
  - 群聊：`POST /api/v3/message/create`；私聊：`POST /api/v3/direct-message/create`，支持 `target.chat_code`（可仅提供 `chat_code` 而无需 `user_id`）。
  - KMarkdown 类型 9；`text` 原样拼接，`at` 转为 `(met)<qq>(met)`，`image` 输出 `![image](url)`，`file/audio/video` 输出文件链接，`reply` 写入 `quote`/`reply_msg_id`。
  - 媒体上传：`image/file/audio/video` 支持 `attachment.data`、`base64://`、`data:`、本地文件路径（受 `max_upload_bytes` 限制）或 HTTP(S) URL；需要上传时 multipart 调用 `POST /api/v3/asset/create`（字段 `file`）获取资源 URL 后再发送。
  - Card 消息：消息对象带 `card` 字段、`{"type":"card","card":...}` 或段 `{"type":"card","data":{"card":"<JSON>"}}` 时以 `type=10` 发送 Card JSON content（支持引用）。
  - 返回 KOOK 响应的 `data.msg_id`。
- **管理 API（`adapter.api`）**：`get_status`、`get_login_info`、`delete_msg`（`POST /api/v3/message/delete`，参数 `message_id`/`msg_id`）、`get_guild_roles`（`GET /api/v3/guild/role/list`，带 `role_cache_ttl` TTL 缓存）、`get_guild_member`（`GET /api/v3/guild/user-list`，返回 `role_names`）。
- **实例与队列**：`adapter.instances` 返回实例状态；`adapter.poll` 排空有界线程安全队列（上限 4096，满时丢弃最旧），`adapter.start` 的同步 `host` 数组返回启动阶段产生的事件/连接状态。

## 配置

```yaml
adapters:
  kook:
    instances:
      - name: "kook-main"
        token: "你的 KOOK Bot Token"
        # 可选：
        api_base_url: "https://www.kookapp.cn"
        gateway_url: ""            # 留空则通过 /gateway/index 自动发现
        reconnect_delay: 1
        max_reconnect_delay: 60
        heartbeat_interval: 30
        heartbeat_timeout: 6
        max_upload_bytes: 10485760
        role_cache_ttl: 300
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 否 | `kook` | 实例唯一名；同时作为 `bot_id` 兜底 |
| `token` | 是 | | KOOK 机器人 Token（兼容 AstrBot 字段 `kook_bot_token`） |
| `api_base_url` | 否 | `https://www.kookapp.cn` | OpenAPI 地址 |
| `gateway_url` | 否 | | 固定 Gateway WS 地址（调试/代理用） |
| `reconnect_delay` / `max_reconnect_delay` | 否 | `1` / `60` | 重连退避（秒） |
| `heartbeat_interval` / `heartbeat_timeout` | 否 | `30` / `6` | 心跳周期/超时（秒） |
| `max_upload_bytes` | 否 | `10485760` | 本地/附件媒体上传上限（字节，最大 64 MiB） |
| `role_cache_ttl` | 否 | `300` | 群角色列表缓存时间（秒） |

兼容 AstrBot 配置键：`kook_bot_token`、`kook_reconnect_delay`、`kook_max_reconnect_delay`、`kook_heartbeat_interval`、`kook_heartbeat_timeout`。

### 权限

声明 `["adapter", "events", "log", "send_message", "network"]`。`network` 为敏感权限，需管理员在 wzai 中批准后适配器才会启动。

## 移植范围与未实现项

已实现：
- 机器人信息查询、Gateway 发现/连接/心跳/重连/Resume 核心流程（zlib 压缩帧解压）。
- 文本/KMarkdown/Card/图片/文件/音频/视频入站消息转换与自身消息过滤。
- 群聊/私聊 KMarkdown 文本发送、@ 与引用回复；`get_status`/`get_login_info`/`delete_msg`。
- 本地/bytes 媒体经 `/api/v3/asset/create` 上传并发送图片/文件链接；出站 Card JSON（type 10）。
- 按钮回调 `message_btn_click` 解析为 notice 事件。
- 群角色列表 TTL 缓存查询（`get_guild_roles`）与群成员角色名解析（`get_guild_member`）。
- 私聊 `chat_code` 目标支持。

未实现 / 限制：
- 入站媒体不自动下载/转码，仍保留文本占位；出站音频/视频以文件链接发送，不转码。
- Card 构造仅接受宿主提供/配置的 Card JSON，不提供可视化卡片编辑器或模块 DSL。
- `(rol)` 角色 @ 的“机器人是否拥有该角色”缓存校验未移植，保留为带 `role_id` 的 `at` 段。
- 入站发送者群角色仅读取 `extra.role`（缺失按 `member`），未在入站路径自动查询 `guild/user-list`（查询能力通过 `adapter.api` 提供）。
- `get_guild_member` 固定使用 `GET /api/v3/guild/user-list` 过滤本地结果，不调用单个成员端点；角色缓存仅驻留内存。
- 心跳超时失败计数未单独强制重连（依赖 WebSocket 写失败/连接关闭触发重连）。

## 构建与测试

```bash
cd adapters/kook
go test ./...
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "-s -w" -o kook.dll .
# Linux: kook.so | macOS: kook.dylib
```

`CGO_ENABLED=0 go test ./...` 同样可运行；c-shared 构建需要 cgo 与 C 工具链（Windows 用 MinGW-w64 gcc）。

## 第三方依赖与许可

- `github.com/gorilla/websocket v1.5.3` — BSD-3-Clause（纯 Go，用于 KOOK Gateway WebSocket）。
- 其余仅使用 Go 标准库。

本项目代码基于 AstrBot 对应适配器行为移植（AstrBot 为 AGPL-3.0），遵循仓库 `AGPL-3.0-or-later` 许可。
