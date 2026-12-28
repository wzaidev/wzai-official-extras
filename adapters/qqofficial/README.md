# qqofficial — QQ 机器人官方 API（WebSocket Gateway）

移植自 AstrBot `astrbot/core/platform/sources/qqofficial`，作为 wzai 外置适配器插件（Go c-shared 动态库）运行。

## 功能

- **入站**：使用 QQ 官方 WebSocket Gateway（`/gateway` + `op 10 Hello` / `op 2 Identify` / 心跳 / 重连 / `op 9` token 刷新）。订阅 `PUBLIC_MESSAGES`、`PUBLIC_GUILD_MESSAGES`、`INTERACTION`，可选 `DIRECT_MESSAGE`。
- **消息事件**：`GROUP_AT_MESSAGE_CREATE`、`GROUP_MESSAGE_CREATE`、`AT_MESSAGE_CREATE`、`MESSAGE_CREATE`、`C2C_MESSAGE_CREATE`、`DIRECT_MESSAGE_CREATE`。
- **消息转换**：文本、`<@!id>` / `<qqbot-at-user>` @ 段、引用回复（`message_reference` / `msg_elements`）、附件（图片/语音/视频/文件）、`<faceType=...>` 表情解码；过滤机器人自身消息。群/频道场景会被记住，用于后续发送路由。
- **出站**：`adapter.send` 支持文本、@、引用（`reply` 段作为 `msg_id`）、图片 URL（群/C2C 通过 `/v2/{groups,users}/{id}/files` 上传后以 `msg_type: 7` 发送；频道使用 `image` 字段）。REST 端点：
  - `POST /v2/groups/{group_openid}/messages`
  - `POST /v2/users/{user_openid}/messages`
  - `POST /channels/{channel_id}/messages`
- **API**：`get_status`、`get_login_info`；`delete_msg` 返回不支持（QQ 官方 API 未提供撤回接口）。
- **Token**：`POST https://bots.qq.com/app/getAppAccessToken`，自动缓存并在 HTTP 401 时刷新重试一次。
- **安全**：不记录 `app_secret` / access token；鉴权头仅在请求内使用。
- `adapter.start` 快速返回，Gateway 连接与重连在后台 goroutine 中进行；异步事件/日志通过 `adapter.poll` 队列批量返回（容量 4096，满时丢弃最旧项）。

## 配置

```yaml
adapters:
  qqofficial:
    instances:
      - name: "qq-main"
        app_id: "102xxxxx"
        app_secret: "你的 AppSecret"
        sandbox: false
        enable_group_c2c: true
        enable_guild_direct_message: false
        reconnect: true
        reconnect_interval_seconds: 5
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 是 | | 实例唯一名（仅用于展示和日志） |
| `app_id` | 是 | | QQ 开放平台机器人 AppID（兼容 AstrBot 别名 `appid`） |
| `app_secret` | 是 | | QQ 开放平台机器人 AppSecret（兼容别名 `secret`） |
| `sandbox` | 否 | `false` | 使用沙箱 API 域名 `https://sandbox.api.sgroup.qq.com` |
| `enable_group_c2c` | 否 | `true` | 订阅群/C2C 事件（`PUBLIC_MESSAGES` intent） |
| `enable_guild_direct_message` | 否 | `false` | 订阅频道私信（`DIRECT_MESSAGE` intent） |
| `bot_id` | 否 | `app_id` | 宿主侧 `bot_id` |
| `reconnect` | 否 | `true` | 断线自动重连（指数退避，最大 60s） |
| `reconnect_interval_seconds` | 否 | `5` | 初始重连间隔（秒） |

`adapter.start` 同时接受裸 `instances` 数组或 `config` / `qqofficial` / `adapters.qqofficial` 包裹。

### 权限

`plugin.register` 声明 `["adapter","events","send_message","log","network"]`。其中 `network` 属于 wzai 敏感权限，首次加载会处于 pending，需管理员在 WebUI 或 `data/plugin_permissions.json` 中批准后 `adapter.start` 才会放行。

## 移植范围与未实现项

已实现：
- Gateway 登录、心跳、Identify、重连、`READY` 后上报 `bot_connected`，停止/断线上报 `bot_disconnected`。
- 群/C2C/频道/频道私信消息转 wzai `adapter.emit event`（`bot_id`、`message_type`、`group_id`、`user_id`、`sender`、`message_id`、`text`、`message.segments`、`time`、`raw_message`）。
- 文本/@/引用/图片 URL 发送。

未实现 / 限制：
- 本地文件/Base64 图片、语音、视频、文件上传与发送；富媒体消息段仅支持 http(s) 图片 URL。
- 原生 Markdown / 按钮键盘交互（`interaction`）、交互事件转事件、主动群发限制处理（AstrBot 的 `_allow_group_proactive_send` 逻辑）、分片上传（chunked upload）。
- 用户/群资料富化查询（`/v2/users/{openid}/info`、群信息缓存）。
- `delete_msg`（平台不支持）。
- 频道消息的 `@` 使用 `<@!id>` 文本形式；群/C2C 的 `@` 同样以 `<@!id>` 写入 `content`（与 QQ 官方文本消息格式一致）。

## 构建与测试

```bash
cd adapters/qqofficial
go test ./...
# Windows (c-shared)
go build -buildmode=c-shared -o qqofficial.dll .
# Linux
go build -buildmode=c-shared -o qqofficial.so .
# macOS
go build -buildmode=c-shared -o qqofficial.dylib .
```

需要 cgo + C 工具链（gcc/clang/mingw）才能产出 `c-shared` 动态库；`CGO_ENABLED=0 go test ./...` 也可运行（此时 `nocgo_main.go` 提供空 `main`，导出符号不可用）。

## 第三方依赖与许可

- `github.com/gorilla/websocket v1.5.3` — BSD-3-Clause（纯 Go，用于 QQ Gateway WebSocket）。
- 其余仅使用 Go 标准库。

本项目代码基于 AstrBot 对应适配器的行为移植（AstrBot 为 AGPL-3.0），遵循仓库 `AGPL-3.0-or-later` 许可。
