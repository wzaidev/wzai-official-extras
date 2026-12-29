# wecom — 企业微信自建应用适配器（wzai 外置适配器）

从 AstrBot `astrbot/core/platform/sources/wecom` 移植的企业微信自建应用适配器，编译为 wzai 原生 c-shared 插件（`.dll` / `.so` / `.dylib`）。

## 功能与移植范围

- **回调验签与解密**：`GET /callback/command` URL 验证（`msg_signature` + `echostr` 解密）、`POST /callback/command` 加密 XML 回调解密；SHA1 签名常量时间比较，AES-256-CBC + PKCS7(32)，校验 `receiveid == corp_id`。
- **入站消息转换**：文本、图片（`PicUrl` / `MediaId`）、语音（识别文本 + voice 段）、视频、文件、位置、链接转为 `adapter.emit event`（`message.private`）。过滤自身消息（`bot_user_id`）并按 `MsgId` 2 分钟去重；可选 `download_inbound_media: true` 时通过 `media/get` 下载图片/语音/视频/文件字节（≤10 MiB）并附加到 segment attachment。
- **模板卡片/按钮事件**：`event=template_card_event` / `button_event` / `click` / `view` 等回调转为 `notice.<event>`（`notice_type`/`sub_type`、`event_key`/`button_key`/`card_type`/`task_id` 保留在 segment data）。
- **微信客服（KF）模式**：配置 `kf_name`（open_kfid）后，回调 `kf_msg_or_event` 触发 `kf/sync_msg` 分页拉取并转换为普通消息/事件（按 msgid 去重，游标按 open_kfid 保存在内存），发送走 `kf/send_msg`（支持 text/image/voice/video/file）；`kf/send_msg` 与 `media/upload` 复用 `gettoken`。
- **主动消息 REST 发送**：`gettoken`（缓存 access_token）、`message/send` 文本消息（自动按 2048 字节分片）、`media/upload` + `message/send` 图片/语音/视频/文件消息。支持 `text`、`at`（转为文本 `@xxx`）、`image`/`voice`/`video`/`file` 段（`attachment.data` 或 http(s) URL，≤10 MB）。`target.type=group` 时走 `appchat/send`（appchat 需企业微信后台创建群会话）。
- **被动同步回复**：配置 `passive_reply_text` 时，回调在响应中同步返回明文或加密 XML（`passive_reply_encrypt` 默认 `true`，响应 `<Encrypt>/<MsgSignature>/<TimeStamp>/<Nonce>` 信封）。
- **AgentID 自动学习**：`agent_id` 可省略，从入站回调的 `AgentID` 学习。
- **生命周期/协议**：`plugin.register`、`plugin.setup`/`shutdown`、`adapter.validate/start/stop/instances/send/api/poll`；`adapter.start` 同步绑定端口后立即返回，HTTP 服务在后台 goroutine 运行；后台事件进入有界队列（4096），由 `adapter.poll` 以 `{"host":[adapter.emit...]}` 排空。
- **安全**：webhook 请求体上限 1 MiB；HTTP 服务设置读/写超时；不记录 token/secret/access_token；错误信息只暴露 errcode/errmsg；AES/SHA1 验签逻辑保持不变。
- **`adapter.api`**：`get_status`、`get_login_info`（含 `kf_name`）、`download_media`/`get_media`（`params.media_id`，返回 base64/size/mime）。
## 配置

`wzai.yaml` 示例：

```yaml
adapters:
  wecom:
    instances:
      - name: wecom-main          # 必填，唯一；同时作为 bot_id
        corp_id: ww1234567890abcd # 必填，企业 CorpID
        agent_id: "1000002"       # 可选，自建应用 AgentID（可从回调学习）
        secret: "app-secret"      # 必填，自建应用 Secret
        token: "callback-token"   # 必填，回调 Token
        encoding_aes_key: "43位base64EncodingAESKey" # 必填，解码后必须为 32 字节
        port: 8648                # 默认 8648
        callback_host: 0.0.0.0    # 默认 0.0.0.0
        webhook_path: /callback/command # 默认 /callback/command
        api_base_url: https://qyapi.weixin.qq.com/cgi-bin/ # 可改私有化/测试地址
        bot_user_id: ""           # 可选，来自该 userid 的消息视为自身消息丢弃
        kf_name: ""               # 可选，微信客服 open_kfid；设置后启用 KF 模式
        passive_reply_text: ""    # 可选，配置后回调同步返回被动回复
        passive_reply_encrypt: true # 被动回复是否加密（默认 true）
        download_inbound_media: false # 可选，入站媒体通过 media/get 下载并附加字节
```

兼容 AstrBot 别名：`corpid`、`agentid`、`aes_key`、`callback_server_host`、`path`。配置可包裹在 `{"config":{...}}`、`{"wecom":{...}}`、`{"adapters":{"wecom":{...}}}` 中，或直接传实例数组；也接受无 `instances` 的单个实例对象。

### 权限

声明权限：`adapter`、`log`、`events`、`network`。`network` 属于敏感权限，管理员需在 `data/plugin_permissions.json` 或 WebUI 中批准 `network` 后插件才会被加载/启动：

```json
{
  "version": 1,
  "plugins": {
    "wecom": { "permissions": ["network"], "approved_by": "admin", "approved_at": "2026-01-01T00:00:00Z" }
  }
}
```

## 未实现 / 限制

- KF 同步游标/回调 token 仅保存在内存（进程重启后从空游标重新同步；依赖企微 `kf/sync_msg` 服务端去重/历史保留）；KF 媒体上传复用应用 `media/upload`，若企微要求客服专属素材接口需按平台调整。
- 被动同步回复当前仅按配置的固定文本回复（构建函数支持 text/image/voice/video/file/link XML）；事件路由仍为异步 `adapter.poll`，无法等待宿主在 5 秒内生成动态回复。
- 视频消息未上传缩略图（不发送 `thumb_media_id`）；`appchat/send` 媒体消息依赖 `media/upload` 返回的 `media_id` 权限。
- 入站群聊消息未做专门转换（企业微信自建应用回调为单聊）；统一 webhook 模式（`unified_webhook_mode`）未实现。
## 构建与测试

```sh
# 测试（不依赖 C 编译器）
go test ./...

# Windows (MinGW-w64 gcc)
go build -buildmode=c-shared -o wecom.dll .
# Linux
GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o wecom.so .
# macOS
GOOS=darwin GOARCH=amd64 go build -buildmode=c-shared -o wecom.dylib .
```

仅使用 Go 标准库，无第三方依赖；许可：MIT。
