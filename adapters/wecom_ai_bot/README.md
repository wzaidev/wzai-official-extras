# wecom_ai_bot — 企业微信智能机器人适配器（wzai 外置适配器）

从 AstrBot `astrbot/core/platform/sources/wecom_ai_bot` 移植的企业微信智能机器人适配器，支持 **WebSocket 长连接** 与 **加密 JSON Webhook 回调** 两种接入模式，以及消息推送 Webhook 发送。

## 功能与移植范围

- **长连接模式（`connection_mode: long_connection`）**：
  - 连接 `ws_url`（默认 `wss://openws.work.weixin.qq.com`），发送 `aibot_subscribe`（`body: {bot_id, secret}`），校验首次响应 `errcode == 0`。
  - 后台读循环处理 `aibot_msg_callback` / `aibot_event_callback`，按 `heartbeat_interval`（最小 5s，默认 30s）发送 `ping`，断线指数退避重连（1s→30s，可关闭 `reconnect`）。
  - 收到消息时记录 `(req_id, stream_id)` 上下文（按会话：私聊 userid / 群聊 chatid，TTL 10 分钟）；`adapter.send` 优先以 `aibot_respond_msg` + `stream{finish:true,content,msg_item}` 回复，返回 `message_id = stream_id`。
- **Webhook 模式（`connection_mode: webhook`，默认）**：
  - `GET {webhook_path}`：验证 `msg_signature` 并解密 `echostr`；`POST {webhook_path}`：解析 JSON `{"encrypt":"..."}`、验证签名并 AES 解密（`receiveid` 为空，同 AstrBot `WXBizJsonMsgCrypt`）。
  - 回调入站消息异步转为 `adapter.emit event` 并立即返回 `success`；配置 `passive_reply_text` 时同步返回加密 JSON 流式响应（`encrypt`/`msgsignature`/`msg_signature`/`timestamp`/`nonce` 包裹 `{"msgtype":"stream","stream":{"id","finish":true,"content"}}`）。
- **长连接发送重试**：`aibot_respond_msg` 等命令遇到 `errcode=6000`（系统繁忙）时自动重试最多 3 次（短退避），其他错误/超时立即返回。
- **消息推送/主动发送**：配置 `msg_push_webhook_url`（企业微信群机器人 Webhook，含 `key` 参数）时，长连接无可用 `req_id` 或 webhook 模式下通过该地址发送 `markdown_v2`（按 4096 字节分片）、`image`（base64 + md5）、`voice`（base64 + md5）、`file`/`video`（先经 `webhook/upload_media` 上传取 `media_id`）。长连接 stream 回复仅支持图片，含语音/文件/视频或回复失败时回退到该 Webhook（未启用 `only_use_webhook_url_to_send` 时）。
- **消息转换**：`text`（支持剥离 `@bot_name` 并生成 `at` 段）、`image`/`file`/`voice`/`video`（URL + aeskey + 名称/媒体元数据）、`mixed`（文本 + 图片）、`event`（模板卡片 `template_card_event` 提取 `event_key`/`task_id`/`card_type`/`button_key`；按钮回调支持 `button:`/`button_`/`btn:` 前缀与 base64(JSON/`key|value`) 解码；`welcome_msg` 提取欢迎语文本）；群聊 `chattype=group` 映射为 `message.group` + `group_id=chatid`；过滤 `from.userid == bot_id/name` 的自身消息；按 `msgid` 2 分钟去重。
- **入站媒体下载/解密**：`download_inbound_media: true` 时下载 `image`/`file`/`voice`/`video` 段 URL（≤10 MiB），按 `aeskey`（16/32 字节 hex 或 base64）AES-CBC 解密后写入 segment attachment（保留 `data`/`mime`/`name`/`size`），失败仅记录日志不影响事件。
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
        passive_reply_text: ""                  # 可选，Webhook 模式同步加密 stream 回复内容
        download_inbound_media: false           # 可选，下载/解密入站图片/文件
```

`msg_push_webhook_url` 必须是 http(s) URL 且包含非空 `key` 查询参数；`only_use_webhook_url_to_send: true` 时必须配置该字段。兼容 AstrBot 别名：`wecom_ai_bot_connection_mode`、`callback_server_host`、`wecom_ai_bot_name`、`wecomaibot_heartbeat_interval` 等。

### 权限

声明权限：`adapter`、`log`、`events`、`network`。`network` 为敏感权限，需管理员在 `data/plugin_permissions.json`/WebUI 批准后才加载与启动。

## 未实现 / 限制

- 长连接 `aibot_respond_welcome_msg` 自动发送欢迎语、`aibot_respond_update_msg` 模板卡片更新、`initial_respond_text` 初始流式占位尚未实现（欢迎语/模板卡片/按钮回调仅完成解析并转为事件）。
- Webhook 被动流式响应为单条 `finish:true` 完整回复，不含分片队列/断点续传（AstrBot `WecomAIQueueMgr` 未移植）；未配置 `passive_reply_text` 时仍返回 `success`。
- 模板卡片发送（`template_card`）未实现；长连接 stream 的 `msg_item` 仅支持图片，语音/视频/文件发送仅支持 Webhook 群机器人路径。
- `errcode=6000` 重试仅作用于带等待响应的命令（`aibot_respond_msg`/`ping` 等），重试次数上限 3。
- 入站媒体 `aeskey` 仅支持 16/32 字节 hex/base64 的 AES-CBC；若需落盘请由宿主处理 attachment bytes。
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
