# weixin_oc — 个人微信 OpenClaw / iLink 适配器（wzai 外置适配器）

从 AstrBot `astrbot/core/platform/sources/weixin_oc` 移植的个人微信 iLink（ilinkai）协议适配器，支持长轮询收消息、`sendmessage` 回复、CDN 媒体上传与 AES 加解密。

## 功能与移植范围

- **iLink HTTP 客户端**：请求头按源码构造：`iLink-App-Id: bot`、`iLink-App-ClientVersion: 132106`（协议版本 2.4.10 → `(2<<16)|(4<<8)|10`）、`Content-Type: application/json`、`AuthorizationType: ilink_bot_token`、`X-WECHAT-UIN`（随机 32 位十进制数的 base64）、`Authorization: Bearer <token>`；请求体带 `base_info: {channel_version: "2.4.10", bot_agent: "wzai"}`。
- **长轮询收消息**：后台 goroutine 循环 `POST ilink/bot/getupdates`，携带并推进 `get_updates_buf`；`ret/errcode` 非 0 时记录错误并退避重试；`errcode=-14`（session timeout）时清空内存中的 context token。指数退避（1s→30s）并支持 `reconnect: false`。
- **入站消息转换**：`text`、`image`（保留 `encrypt_query_param`、`aes_key` 及 CDN 下载 URL 元数据）、`voice`（优先 `voice_item.text`，否则 `[语音]`）、`file`（`[文件]`）、`video`（`[视频]`）、`ref_msg` 引用（生成 `reply` 段与 `quote_id`）。过滤自身消息（`from_user_id == account_id`），按 message_id 2 分钟去重，记录每个会话的 `context_token`。
- **发送**：
  - 文本/`at` 段合并为 `type: 1` 的 `text_item`。
  - `image`/`video`/`file` 段：`ilink/bot/getuploadurl` → AES-128-ECB + PKCS7(16) 加密 → CDN `upload`（`upload_full_url` 或 `upload_param` + `filekey`，读取响应头 `x-encrypted-param`）→ 组装 `image_item` / `video_item` / `file_item`（`media: {encrypt_query_param, aes_key, encrypt_type: 1}`）。
  - `POST ilink/bot/sendmessage` 必须携带目标用户的 `context_token`；成功但缺少 `message_id` 视为失败（同 AstrBot）；返回 `{"result":{"message_id":"..."}}`。
- **安全**：HTTP 响应体上限 8 MiB、媒体上限 20 MiB；不记录 token/Authorization；错误信息不包含凭据；`adapter.poll` 队列上限 4096。
- **`adapter.api`**：`get_status` / `get_stats`、`get_login_info`。

## 配置

```yaml
adapters:
  weixin_oc:
    instances:
      - name: weixin-main
        base_url: https://ilinkai.weixin.qq.com   # 默认
        token: "ilink-bot-token"                 # 必填（别名: weixin_oc_token）
        account_id: "ilink_bot_id"               # 可选（别名: weixin_oc_account_id），用于过滤自身消息
        cdn_base_url: https://novac2c.cdn.weixin.qq.com/c2c # 默认（别名: weixin_oc_cdn_base_url）
        sync_buf: ""                             # 可选初始 get_updates_buf（别名: weixin_oc_sync_buf）
        api_timeout_ms: 15000                    # 默认 15000，最小 1000
        long_poll_timeout_ms: 35000              # 默认 35000，最小 1000
        reconnect: true
        reconnect_interval_seconds: 3
        # 可选：初始 context_token 映射（别名 weixin_oc_context_tokens），一般无需配置
        context_tokens:
          user_id_1: context_token_1
```

兼容 AstrBot 别名：`weixin_oc_base_url`、`weixin_oc_token`、`weixin_oc_account_id`、`weixin_oc_cdn_base_url`、`weixin_oc_sync_buf`、`weixin_oc_context_tokens`、`weixin_oc_api_timeout_ms`、`weixin_oc_long_poll_timeout_ms`。

### 权限

声明权限：`adapter`、`log`、`events`、`network`。`network` 为敏感权限，需管理员在 `data/plugin_permissions.json`/WebUI 批准。

## 未实现 / 限制

- **扫码登录流程**（`get_bot_qrcode` / `get_qrcode_status`、验证码、redirect_host 校验）未移植：请在外部完成 iLink 登录后把 `token`（及可选 `account_id`/`sync_buf`）填入配置。插件只实现运行期收发。
- **打字状态**（`ilink/bot/getconfig`、`ilink/bot/sendtyping`、keepalive）未实现。
- **入站媒体不下载/解密落盘**：`image` 段只附带 `encrypt_query_param`、`aes_key` 与 CDN 下载 URL；语音不转 WAV；文件/视频不落盘（仅文本占位与名称元数据）。媒体 AES-ECB/密钥解析实现已包含并有单测，便于后续扩展。
- 出站引用回复、群聊目标、`ref_msg` 精细化回复匹配缓存（AstrBot 的 recent message cache）未实现。
- `sync_buf` 与 `context_token` 仅保存在内存（可由配置提供初始值），不会自动回写 `wzai.yaml`；进程重启后需用户再次发消息刷新 context token（除非配置了初始 `context_tokens` 且服务端仍接受）。
- 未实现统一 webhook 模式（AstrBot 的 `unified_webhook_mode`）。

## 构建与测试

```sh
go test ./...
go build -buildmode=c-shared -o weixin_oc.dll .          # Windows (MinGW-w64 gcc)
GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o weixin_oc.so .
GOOS=darwin GOARCH=amd64 go build -buildmode=c-shared -o weixin_oc.dylib .
```

仅使用 Go 标准库，无第三方依赖；许可：MIT。
