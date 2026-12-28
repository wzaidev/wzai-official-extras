# wecom_ai_bot — 企业微信智能机器人适配器（wzai 外置适配器）

从 AstrBot `astrbot/core/platform/sources/wecom_ai_bot` 移植的企业微信智能机器人适配器，支持 **WebSocket 长连接** 与 **加密 JSON Webhook 回调** 两种接入模式，以及消息推送 Webhook 发送。

## 功能与移植范围

- **长连接模式（`connection_mode: long_connection`）**：
  - 连接 `ws_url`（默认 `wss://openws.work.weixin.qq.com`），发送 `aibot_subscribe`（`body: {bot_id, secret}`），校验首次响应 `errcode == 0`。
  - 后台读循环处理 `aibot_msg_callback` / `aibot_event_callback`，按 `heartbeat_interval`（最小 5s，默认 30s）发送 `ping`，断线指数退避重连（1s→30s，可关闭 `reconnect`）。
  - 收到消息时记录 `(req_id, stream_id)` 上下文（按会话：私聊 userid / 群聊 chatid，TTL 10 分钟）；`adapter.send` 优先以 `aibot_respond_msg` + `stream{finish:true,content,msg_item}` 回复，返回 `message_id = stream_id`。
- **Webhook 模式（`connection_mode: webhook`，默认）**：
  - `GET {webhook_path}`：验证 `msg_signature` 并解密 `echostr`；`POST {webhook_path}`：解析 JSON `{"encrypt":"..."}`、验证签名并 AES 解密（`receiveid` 为空，同 AstrBot `WXBizJsonMsgCrypt`）。
  - 回调入站消息异步转为 `adapter.emit event` 并立即返回 `success`。
- **消息推送/主动发送**：配置 `msg_push_webhook_url`（企业微信群机器人 Webhook，含 `key` 参数）时，长连接无可用 `req_id` 或 webhook 模式下通过该地址发送 `markdown_v2`（按 4096 字节分片）和 `image`（base64 + md5）。长连接回复失败也会回退到该 Webhook（未启用 `only_use_webhook_url_to_send` 时）。
- **消息转换**：`text`（支持剥离 `@bot_name` 并生成 `at` 段）、`image`（URL + aeskey 元数据）、`mixed`（文本 + 图片）、`event`（`[eventtype事件]`，模板卡片事件取 `event_key`）；群聊 `chattype=group` 映射为 `message.group` + `group_id=chatid`；过滤 `from.userid == bot_id/name` 的自身消息；按 `msgid` 2 分钟去重。
- **安全**：webhook body 上限 1 MiB；AES 解密校验 PKCS7；不记录 secret/token/Webhook key；HTTP 超时控制。
- **`adapter.api`**：`get_status`、`get_login_info`。

## 配置

```yaml
adapters:
  wecom_ai_bot:
    instances:
      # 长连接模式示例
      - name: ai-long
        connection_mode: long_connection
        ws_bot_id: "bot-id"           # 必填（别名: bot_id / wecomaibot_ws_bot_id / long_connection_bot_id）
        ws_secret: "bot-secret"       # 必填（别名: bot_secret / wecomaibot_ws_secret / long_connection_secret）
        ws_url: wss://openws.work.weixin.qq.com
        heartbeat_interval: 30
        reconnect: true
        reconnect_interval_seconds: 3
        msg_push_webhook_url: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx" # 可选，主动/回退发送
        bot_name: ""                  # 可选，用于剥离 @bot_name
        only_use_webhook_url_to_send: false

      # Webhook 模式示例
      - name: ai-webhook
        connection_mode: webhook
        token: "callback-token"                 # webhook 模式必填（别名: wecomaibot_token）
        encoding_aes_key: "43位base64EncodingAESKey" # webhook 模式必填（别名: wecomaibot_encoding_aes_key）
        port: 8649
        callback_host: 0.0.0.0
        webhook_path: /webhook/wecom-ai-bot
        msg_push_webhook_url: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=xxx" # 建议配置，用于回复
```

`msg_push_webhook_url` 必须是 http(s) URL 且包含非空 `key` 查询参数；`only_use_webhook_url_to_send: true` 时必须配置该字段。兼容 AstrBot 别名：`wecom_ai_bot_connection_mode`、`callback_server_host`、`wecom_ai_bot_name`、`wecomaibot_heartbeat_interval` 等。

### 权限

声明权限：`adapter`、`log`、`events`、`network`。`network` 为敏感权限，需管理员在 `data/plugin_permissions.json`/WebUI 批准后才加载与启动。

## 未实现 / 限制

- **Webhook 模式的被动加密流式响应**未实现：插件对回调直接返回 `success`，回复依赖 `msg_push_webhook_url`；若未配置该 URL，webhook 模式下 `adapter.send` 会报错（AstrBot 的 HTTP 回调 `stream` 轮询加密响应协议未移植）。
- 长连接 `aibot_respond_welcome_msg`（进会话欢迎语）、`aibot_respond_update_msg`（模板卡片更新）、按钮回调 `encode/decode_button_callback`、`initial_respond_text` 初始流式占位未实现。
- 长连接发送失败未做 AstrBot 的 `errcode=6000` 重试；模板卡片发送（`template_card`）未实现。
- 入站图片不下载/解密（仅保留 URL 与 aeskey 元数据）；出站图片支持 `attachment.data` 或 http(s) URL（≤10 MB），经 base64+md5 发送。非图片多媒体（语音/视频/文件）发送未实现。
- AstrBot 的 HTTP webhook 流式分片队列（`WecomAIQueueMgr` 累积/断点）未移植。

## 第三方依赖与许可

- `github.com/gorilla/websocket` v1.5.3 — **BSD-3-Clause**（Copyright (c) 2013 The Gorilla WebSocket Authors；见 <https://github.com/gorilla/websocket/blob/master/LICENSE>）。用于长连接 WebSocket 客户端。
- 其余仅使用 Go 标准库。插件自身许可：MIT。

## 构建与测试

```sh
go test ./...
go build -buildmode=c-shared -o wecom_ai_bot.dll .          # Windows (MinGW-w64 gcc)
GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o wecom_ai_bot.so .
GOOS=darwin GOARCH=amd64 go build -buildmode=c-shared -o wecom_ai_bot.dylib .
```
