# weixin_official_account — 微信公众号适配器（wzai 外置适配器）

从 AstrBot `astrbot/core/platform/sources/weixin_official_account` 移植的微信公众号适配器，实现回调验签解密（加密模式）与客服消息 REST 发送。

## 功能与移植范围

- **回调验签与解密**：
  - `GET {webhook_path}`：使用 `signature`、`timestamp`、`nonce` 计算 `sha1(sort(token,timestamp,nonce))` 校验并返回 `echostr`。
  - `POST {webhook_path}`：解析 XML `<xml><Encrypt>...</Encrypt></xml>`，按 `msg_signature` 验签（`sha1(sort(token,timestamp,nonce,encrypt))`），AES-256-CBC + PKCS7(32) 解密，校验 `receiveid == app_id`，再解析内部消息 XML。
- **入站消息转换**：`text`、`image`（`PicUrl` / `MediaId`）、`voice`（优先 `Recognition` 识别文本）、`video`/`shortvideo`、`location`、`link` 转为 `adapter.emit event`（`message.private`）。过滤 `FromUserName == app_id` 自身消息，按 `MsgId` 2 分钟去重；事件消息（`subscribe` / `CLICK` 等）忽略。
- **主动发送（客服消息接口，对应 AstrBot `active_send_mode` 的 `client.message.send_text/send_image`）**：
  - `gettoken?grant_type=client_credential&appid=...&secret=...` 缓存 access_token；
  - 文本 `message/custom/send`（`msgtype: text`，按 2000 字节分片）；
  - 图片：`media/upload?type=image`（multipart）→ `message/custom/send`（`msgtype: image`）。支持 `text`、`at`（转为文本 `@xxx`）、`image` 段（`attachment.data` 或 http(s) URL，≤10 MB）。
- **生命周期/协议**：`plugin.register`、`plugin.setup`/`shutdown`、`adapter.validate/start/stop/instances/send/api/poll`；`adapter.start` 同步绑定端口后快速返回，后台 goroutine 运行 HTTP 服务；后台事件进入有界队列（4096），由 `adapter.poll` 返回 `{"host":[...]}`。
- **安全**：webhook body 上限 1 MiB；HTTP 服务读写超时；不记录 secret/token/access_token；错误只含 errcode/errmsg。
- **`adapter.api`**：`get_status`、`get_login_info`。

## 配置

```yaml
adapters:
  weixin_official_account:
    instances:
      - name: wxoa-main
        app_id: "wx1234567890abcdef"          # 必填（别名: appid）
        app_secret: "app-secret"              # 必填（别名: secret）
        token: "callback-token"               # 必填，回调 Token
        encoding_aes_key: "43位base64EncodingAESKey" # 必填，解码后必须为 32 字节
        port: 8650                            # 默认 8650
        callback_host: 0.0.0.0                # 默认 0.0.0.0
        webhook_path: /callback/command       # 默认 /callback/command
        api_base_url: https://api.weixin.qq.com/cgi-bin/ # 可改测试/代理地址
        active_send_mode: true                # 兼容字段；本插件始终走客服消息接口主动发送
```

兼容 AstrBot 别名：`appid`、`secret`、`callback_server_host`、`path`。配置可包裹在 `{"config":{...}}`、`{"weixin_official_account":{...}}`、`{"adapters":{"weixin_official_account":{...}}}` 中，或直接传数组/单实例对象。

### 权限

声明权限：`adapter`、`log`、`events`、`network`。`network` 为敏感权限，需管理员在 `data/plugin_permissions.json`/WebUI 批准后才加载与启动。

## 未实现 / 限制

- **被动回复 XML**（微信公众号 5 秒内被动响应、`create_reply` 加密回复）未实现：wzai 的事件分发/回复是异步的，`adapter.send` 统一通过客服消息接口（`message/custom/send`，需 48 小时交互窗口）主动发送；`active_send_mode` 仅作兼容字段保留。
- **群发接口**（`message/mass/sendall` 等）未实现：AstrBot 源码本身也只使用客服消息 `message/custom/send`；如需群发请用公众号后台或其他工具（群发受认证服务号与配额限制）。
- 模板消息、自定义菜单、素材管理、草稿/发布接口未实现。
- 语音/视频/文件消息发送未实现（仅文本与图片）；入站图片/语音不下载转码（保留 PicUrl/MediaId/识别文本）。
- 事件消息不产生事件；明文模式回调（无 `Encrypt`）不支持；统一 webhook 模式（`unified_webhook_mode`）未实现。

## 构建与测试

```sh
go test ./...
go build -buildmode=c-shared -o weixin_official_account.dll .          # Windows (MinGW-w64 gcc)
GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o weixin_official_account.so .
GOOS=darwin GOARCH=amd64 go build -buildmode=c-shared -o weixin_official_account.dylib .
```

仅使用 Go 标准库，无第三方依赖；许可：MIT。
