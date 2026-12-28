# lark — 飞书 / Lark 机器人官方 API（Webhook）

移植自 AstrBot `astrbot/core/platform/sources/lark`，作为 wzai 外置适配器插件运行，实现 **Webhook 事件订阅** 路径。

## 功能

- **入站（Webhook HTTP 服务）**：默认监听 `0.0.0.0:8080`，路径 `/lark/webhook`（均可配置）。
  - URL 验证：`type == "url_verification"` 返回 `{"challenge": ...}`。
  - `encrypt_key` 配置后：强制校验 `X-Lark-Request-Timestamp` / `X-Lark-Request-Nonce` / `X-Lark-Signature`（`sha256(timestamp + nonce + encrypt_key + body)`），解密 `encrypt` 字段（AES-256-CBC，key = `sha256(encrypt_key)`，PKCS#7），缺签名/签名错误返回 401。
  - `verification_token` 配置后：校验 `header.token`（或顶层 `token`），不匹配返回 401。
  - `event_id` 去重（30 分钟 TTL）。
  - 请求体限制 1 MiB，仅允许 POST。
- **事件转换**：`im.message.receive_v1`：
  - `message_type`：`text`、`post`（标题、段落、文本、at、链接、图片、媒体）、`image`/`sticker`、`file`、`audio`、`media`；`interactive` 等以空文本占位。
  - 文本中的 `@_user_N` 与 `<at user_id="...">` 提及转为 at 段；前导机器人自身提及从正文去除；`parent_id` 转为 reply 段；过滤自身（`bot_open_id`）与 `sender_type == "app"` 的消息。
  - 私聊会记住 `chat_id`，用于 `open_id` 发送失败时回退。
- **登录/身份**：后台获取 `tenant_access_token` 并调用 `/open-apis/bot/v3/info` 获取机器人名称与 `open_id`（也可通过 `bot_open_id` 配置）。
- **出站（REST）**：
  - 获取 token：`POST /open-apis/auth/v3/tenant_access_token/internal`。
  - 文本/@：`POST /open-apis/im/v1/messages?receive_id_type=chat_id|open_id`（群用 `chat_id`，私聊用 `open_id` 并支持 `chat_id` 回退）；`reply` 段走 `POST /open-apis/im/v1/messages/{message_id}/reply`。
  - 图片：支持 `image_key` 直发，或 http(s) 图片 URL 下载后上传 `/open-apis/im/v1/images` 再发送（单图上限 10 MiB）。
- **API**：`get_status`、`get_login_info`（别名 `get_bot_info`）、`delete_msg`（调用 `DELETE /open-apis/im/v1/messages/{message_id}` 撤回）。

## 配置

```yaml
adapters:
  lark:
    instances:
      - name: "lark-main"
        app_id: "cli_xxxxx"
        app_secret: "你的 AppSecret"
        verification_token: ""   # 可选，配置后校验
        encrypt_key: ""          # 可选，配置后验签 + 解密
        domain: "https://open.feishu.cn"   # Lark 国际版: https://open.larksuite.com
        host: "0.0.0.0"
        port: 8080
        path: "/lark/webhook"
        bot_open_id: ""          # 可选，默认启动后自动查询
```

| 字段 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `name` | 是 | | 实例唯一名 |
| `app_id` | 是 | | 飞书/Lark 应用 App ID（兼容 `appid`） |
| `app_secret` | 是 | | 应用 App Secret（兼容 `secret`） |
| `verification_token` | 否 | 空 | Event Verification Token（兼容 `lark_verification_token`） |
| `encrypt_key` | 否 | 空 | Encrypt Key（兼容 `lark_encrypt_key`）；启用后强制验签 + 解密 |
| `domain` | 否 | `https://open.feishu.cn` | 开放平台域名 |
| `host` | 否 | `0.0.0.0` | Webhook 监听地址 |
| `port` | 否 | `8080` | Webhook 监听端口；`0` 表示系统分配临时端口 |
| `path` | 否 | `/lark/webhook` | Webhook 回调路径 |
| `bot_id` | 否 | `app_id` | 宿主侧 `bot_id` |
| `bot_open_id` | 否 | 自动获取 | 机器人 `open_id`，用于过滤自身提及/消息 |

飞书开放平台后台的事件订阅请求地址需指向 `http(s)://<你的域名或公网地址>:<port><path>`。

### 权限

声明 `["adapter","events","send_message","log","network"]`；`network` 为敏感权限，需管理员批准后才会启动。

## 移植范围与未实现项

已实现：
- Webhook 回调服务、challenge、verification token 校验、AES-256-CBC 解密与签名校验、去重、事件转换。
- 文本/@/引用、图片（URL 上传 / image_key）发送；`delete_msg` 撤回。
- 私聊 `open_id` 失败时按已记住的 p2p `chat_id` 回退重试。

未实现 / 限制：
- **长连接（WebSocket）模式未实现**：仅支持 Webhook 接收；AstrBot 的 `lark_connection_mode: socket` 需改为在飞书后台配置事件订阅 Webhook 地址。
- 入站富媒体下载：图片/文件/音频/视频仅保留 `file_key`（不调用 message resource API 下载/转码），AstrBot 的 base64/媒体转换未实现。
- 发送文件/音频/视频（仅文本/@/图片）；发送本地文件路径被忽略（需要 http(s) URL 或 image_key）。
- 群成员/用户昵称查询：入站昵称使用 `open_id` 前 8 位（与 AstrBot 回退逻辑一致），未调用通讯录接口。
- 卡片回调（`card.action.trigger`）转按钮事件、交互卡片构建、流式更新、折叠面板/推理卡片未实现。
- 签名策略：配置 `encrypt_key` 时要求请求必须带签名头（否则 401），比 AstrBot “仅在三个头都存在时校验”的方式更严格（fail-closed）。

## 构建与测试

```bash
cd adapters/lark
go test ./...
go build -buildmode=c-shared -o lark.dll .
# Linux: -o lark.so  | macOS: -o lark.dylib
```

仅使用 Go 标准库（AES/签名/HTTP 均为标准库实现）。c-shared 构建需要 cgo + C 工具链；`CGO_ENABLED=0 go test ./...` 也可运行。

## 许可

`AGPL-3.0-or-later`（仓库许可）。行为移植自 AstrBot `lark`（上游 AGPL-3.0）。
