# weixin_oc — 个人微信 OpenClaw / iLink 适配器（wzai 外置适配器）

从 AstrBot `astrbot/core/platform/sources/weixin_oc` 移植的个人微信 iLink（ilinkai）协议适配器，支持长轮询收消息、`sendmessage` 回复、CDN 媒体上传与 AES 加解密。

## 功能与移植范围

- **iLink HTTP 客户端**：请求头按源码构造：`iLink-App-Id: bot`、`iLink-App-ClientVersion: 132106`（协议版本 2.4.10 → `(2<<16)|(4<<8)|10`）、`Content-Type: application/json`、`AuthorizationType: ilink_bot_token`、`X-WECHAT-UIN`（随机 32 位十进制数的 base64）、`Authorization: Bearer <token>`；请求体带 `base_info: {channel_version: "2.4.10", bot_agent: "wzai"}`。
- **长轮询收消息**：后台 goroutine 循环 `POST ilink/bot/getupdates`，携带并推进 `get_updates_buf`；`ret/errcode` 非 0 时记录错误并退避重试；`errcode=-14`（session timeout）时清空内存中的 context token。指数退避（1s→30s）并支持 `reconnect: false`。
- **状态持久化**：配置 `state_file` 时启动加载并在 `sync_buf` / `context_token` 变化时原子回写 JSON（临时文件 + fsync + rename，文件权限 `0600`、目录 `0700`，上限 1 MiB）；重启后可恢复同步游标与 context token。
- **扫码登录/验证码流程**：`adapter.api` 提供 `login_qr_get`（`ilink/bot/get_bot_qrcode?bot_type=3`）与 `login_qr_poll`（`ilink/bot/get_qrcode_status`，支持 `verify_code`），本地维护 `idle→waiting→scanned→need_verify_code→confirmed/expired/error` 状态机；校验返回的 `base_url`/`redirect_host` 主机必须为 `base_url` 主机或 `allowed_login_hosts`，否则拒绝；`login_state` 查看状态（`bot_token` 仅在 confirmed 的 poll 结果返回，不写日志）。
- **入站消息转换**：`text`、`image`（保留 `encrypt_query_param`、`aes_key` 及 CDN 下载 URL 元数据）、`voice`（优先 `voice_item.text`，否则 `[语音]`，保留媒体元数据）、`file`（名称/大小/媒体元数据）、`video`（媒体元数据）、`ref_msg` 引用（生成 `reply` 段与 `quote_id`）。过滤自身消息（`from_user_id == account_id`），按 message_id 2 分钟去重，记录每个会话（及群聊 `group_id`/`chat_id`）的 `context_token`。
- **入站媒体下载/解密**：`download_inbound_media: true` 时按 `encrypt_query_param`/URL 下载 CDN 媒体（≤20 MiB），用 `aes_key` AES-128-ECB 解密，写入 segment attachment（`data`/`mime`/`name`/`size`）；若配置 `media_dir` 则以 `0600` 权限原子落盘并填 `file`。`adapter.api` 的 `download_media` 可按 URL/`encrypt_query_param`+`aes_key` 单独下载并返回 base64。
- **打字状态**：`get_config` 调用 `ilink/bot/getconfig` 获取/缓存 `typing_ticket`；`send_typing`（`ilink/bot/sendtyping`）支持 `status=1/2`（输入中/取消）并附带 `context_token`。
- **群聊与引用回复**：`chattype=group` 或含 `group_id`/`chat_id`/`room_id` 的入站消息映射为 `message.group`；`target.type=group` 使用 `group_id` 作为 `to_user_id` 并使用该会话 context token；出站 `reply` 段尽力写入 `msg.ref_msg`（`message_id` 与引用文本 `message_item`，需服务端支持）。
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
        state_file: ""                           # 可选，sync_buf/context_token 持久化文件（0600 原子写）
        media_dir: ""                            # 可选，入站媒体落盘目录（文件 0600）
        download_inbound_media: false            # 可选，下载并解密入站媒体
        allowed_login_hosts: []                  # 可选，登录返回的 base_url/redirect_host 额外允许主机
        # 可选：初始 context_token 映射（别名 weixin_oc_context_tokens），一般无需配置
        context_tokens:
          user_id_1: context_token_1
```

兼容 AstrBot 别名：`weixin_oc_base_url`、`weixin_oc_token`、`weixin_oc_account_id`、`weixin_oc_cdn_base_url`、`weixin_oc_sync_buf`、`weixin_oc_context_tokens`、`weixin_oc_api_timeout_ms`、`weixin_oc_long_poll_timeout_ms`。

### 权限

声明权限：`adapter`、`log`、`events`、`network`。`network` 为敏感权限，需管理员在 `data/plugin_permissions.json`/WebUI 批准。

## 未实现 / 限制

- 扫码登录/验证码接口与状态机已封装为 `adapter.api`（不自动替换运行配置中的 token），仍需用户把 confirmed 返回的 `bot_token`/`account_id` 填回配置（或后续由宿主界面更新）；未实现真实网络联调测试，仅用 httptest 模拟协议。
- `sync_buf`/`context_token` 持久化需显式配置 `state_file`（未配置时仅保存在内存）；`media_dir` 落盘文件名经过清洗并截断，Windows 上 Go 的 0600 权限语义受 ACL 限制。
- 入站语音不转 WAV、视频/文件不自动转码；群聊发送依赖 iLink 服务端对 `to_user_id=group_id` 的支持，出站引用回复 `ref_msg` 为尽力而为、可能被旧服务端忽略。
- 出站 `reply` 的精细引用缓存（AstrBot recent message cache）与统一 webhook 模式（`unified_webhook_mode`）未实现。
## 构建与测试

```sh
go test ./...
go build -buildmode=c-shared -o weixin_oc.dll .          # Windows (MinGW-w64 gcc)
GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o weixin_oc.so .
GOOS=darwin GOARCH=amd64 go build -buildmode=c-shared -o weixin_oc.dylib .
```

仅使用 Go 标准库，无第三方依赖；许可：MIT。
