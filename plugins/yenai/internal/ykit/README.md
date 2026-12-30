# internal/ykit — yenai 插件共享宿主桥

`ykit` 是 `plugins/yenai` 内部所有功能模块共用的包：把宿主协议细节（`plugin.poll` 双向轮询、`host.*` 调用、事件 JSON、配置别名、命令分发、统计缓存）封装成同步风格的 Go API。后续 `assistant` / `groupAdmin` 模块请直接 import：

```go
import "github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
```

## 模块接入

在 `plugin.go` 的 `registerExtraRoutes(rt, engine)` 中注册：

```go
func registerExtraRoutes(rt *ykit.Runtime, engine *state.Engine) {
    engine.Register(rt)
    assistant.Register(rt)
    groupAdmin.Register(rt)
}
```

每个模块导出一个 `Register(rt *ykit.Runtime)`，可把共享状态 / 数据库放入 `rt.SetService("name", v)`，其他模块通过 `rt.Service("name")` 或 `ctx.Service("name")` 读取。

## HostClient（`host.go`）

宿主对普通插件每 ~50ms 调用一次 `plugin.poll`。`HostClient` 把需要等待宿主结果的调用排队（带唯一 id `rN`）并阻塞调用方 goroutine，等宿主在后续 `plugin.poll` 的 `{"responses":[...]}` 中送回结果。**不要在事件匹配函数 / 处理器里同步调用**——命令处理器由 Dispatcher 放到后台 goroutine 中，天然适合这种阻塞式调用。

```go
// 同步风格，返回宿主结果 JSON（失败、超时、关闭均返回 error）
raw, err := ctx.Host.Request("host.getConfig", map[string]any{})
raw, err = ctx.Host.RequestTimeout("host.api", payload, 3*time.Second)

// 不等结果（host 不保存空 id 调用的响应）
ctx.Host.Notify("host.log", map[string]any{"level": "info", "msg": "hi"})
ctx.Host.Log("warn", "message")

// 常用封装
cfgRaw, err := ctx.Host.GetConfig()
pluginCfgRaw, err := ctx.Host.GetPluginConfig()
apiData, err := ctx.Host.APICall(adapter, botID, "get_group_list", map[string]any{})
apiData, err = ctx.Host.APICallTimeout(adapter, botID, "set_group_ban", params, 5*time.Second)
shot, err := ctx.Host.Screenshot(ykit.ScreenshotRequest{HTML: html, Width: 800, FullPage: true, Type: "jpeg", Quality: 90, WaitUntil: "load", TimeoutSeconds: 30})
png, err := shot.Decode()
info, err := ctx.Host.RuntimeInfo()
msgID, err := ctx.Host.Reply(ev, ykit.ImageMessage(bytes, "image/jpeg", "a.jpg"))
msgID, err = ctx.Host.ReplyText(ev, "hello")
msgID, err = ctx.Host.SendTo("onebotv11", "123", target, ykit.TextMessage("hi"))
```

- `APICall` 会自动解包 `{"result": <OneBot data>}` 包装（无包装则原样返回）。
- `ScreenshotResult.Decode()` 支持标准 / 无填充 base64 与 `data:...;base64,` 前缀。
- 协议实现由 `Poll(raw)` 完成：先投递 responses，再 drain 出站队列，返回 `{"host":[...],"result":"ok"}`；永不阻塞。`Drain()` / `DispatchResponses()` 可用于测试。默认单次请求超时 30s，最多 256 个 pending、4096 条队列；`Close()` 会唤醒所有等待者。
- `host.*` 的敏感方法（如 `host.exec` / `host.http` / `host.readFile` / `host.writeFile`）需要插件 manifest 声明并在 WebUI 批准对应权限，否则宿主返回 error。

## Event（`event.go`）

```go
ev, err := ykit.ParseEvent(raw) // raw 即 event.dispatch payload

ev.Kind            // message / notice / request / meta_event
ev.Type            // e.g. message.group
ev.Adapter, ev.BotID, ev.GroupID, ev.UserID, ev.MessageID, ev.QuoteID
ev.Text            // 顶层 text
ev.RawMessage      // 原始文本
ev.Sender          // {UserID, Nickname, Card, Role}
ev.Message         // *Message{Segments []Segment}，Segment.Attach.Data 已 base64 解码为 []byte
ev.At, ev.IsToMe
ev.NoticeType, ev.RequestType, ev.OperatorID, ev.Flag, ev.Comment

ev.IsMessage() / IsNotice() / IsRequest() / IsMeta()
ev.IsGroup() / IsPrivate()
ev.PlainText() / TrimmedText()       // text 字段 → text 段拼接 → RawMessage
ev.IsAtMe() / HasAt(qq)
ev.SenderName() / IsOwnerOrAdmin()
ev.SessionKey()                      // onebotv11:bot:group:999 / onebotv11:bot:private:200
ev.Target()                          // {"type":"group","group_id":"..."} / {"type":"private","user_id":"..."}
ev.ReplyPayload(msg) / TextReplyPayload(text)  // host.reply payload
```

发送消息：

```go
msg := ykit.TextMessage("hello")
msg = ykit.ImageMessage(pngBytes, "image/png", "a.png")
msg = ykit.TextImageMessage("说明", pngBytes, "image/jpeg", "a.jpg")
msg = &ykit.OutMessage{Segments: []ykit.OutSegment{
    ykit.TextSegment("hi "),
    ykit.AtSegment("123"),
    ykit.ReplyRefSegment(ev.MessageID),
    ykit.ImageSegment(pngBytes, "image/jpeg", "a.jpg"),
}}
```

`OutMessage` 序列化为 `{"segments":[{"type":"text","data":{"text":"hi"}},{"type":"image","data":{},"attachment":{"data":"<base64>","mime":"image/jpeg","name":"..."}}]}`（`Attachment.Data` 为 `[]byte`，由 `encoding/json` 自动 base64 编码）。

## Config（`config.go`）

`ykit.Config` 对 JSON map 的每层键名同时匹配 `camelCase`、`snake_case`、`kebab-case`（`default_state` == `defaultState`）：

```go
cfg := ctx.Config() // *ykit.Config，当前插件配置（external.yenai.config）
cfg.String("ps_test_sites", "show")
cfg.StringOr("default", "style", "backdrop_default")
cfg.Bool("default_state") / cfg.BoolOr(true, "no_pro")
cfg.Int("monitor", "get_data_interval") / cfg.IntOr(60000, "timeout")
cfg.Float64 / cfg.Float64Or
cfg.StringList("process_load", "list")
cfg.MapAt("ps_test_sites") / cfg.Sub("monitor")
cfg.Get(path...) / cfg.Any(path...) / cfg.Has(path...)
ykit.ParseConfig(raw)       // 从 JSON 解析；空 / null 返回空配置
ykit.NewConfig(m)           // 包装已有 map
ykit.EmptyConfig()
```

`Bool` 接受 bool、0/1、`"true"/"false"/"yes"/"no"/"on"/"off"`；`Int` / `Float64` 接受数字与数字字符串；`StringList` 接受数组或逗号 / 换行分隔字符串。

## Dispatcher / Runtime / Context（`dispatch.go`）

```go
rt.Host        // *ykit.HostClient
rt.Stats       // *ykit.Stats
rt.Dispatcher  // *ykit.Dispatcher
rt.Config()    // *ykit.Config
rt.SetService(name, v) / rt.Service(name)
rt.NewContext(ev) // *ykit.Context

ctx.Event, ctx.Host, ctx.Stats, ctx.Runtime
ctx.Config() / ctx.Service(name)
ctx.Log(level, format, args...)            // host.log 通知
ctx.ReplyMessage(msg) (msgID string, err error) // host.reply，成功时自动 Sent++
ctx.ReplyText(text) / ctx.ReplyImage(data, mime, name)
```

路由注册（按注册顺序匹配，`event.dispatch` 同步执行 `Match`，命中后 `Handle` 按 `Async` 在 goroutine 中执行并隔离 panic）：

```go
// 命令：命中即返回 {"handled":true}，Handle 异步执行
rt.Dispatcher.RegisterCommand("cmd.name",
    func(ev *ykit.Event) bool { return ev.IsMessage() && strings.HasPrefix(ev.TrimmedText(), "#foo") },
    func(ctx *ykit.Context) { /* 可安全调用 ctx.Host.Request / Reply ... */ })

// 被动事件（notice / request / meta 或任意监听）
// claim=false：处理器异步执行但 event.dispatch 返回 handled:false，继续传播
// claim=true ：命中返回 handled:true，终止后续传播
rt.Dispatcher.RegisterPassive("notice.recall",
    func(ev *ykit.Event) bool { return ev.IsNotice() && ev.NoticeType == "group_recall" },
    func(ctx *ykit.Context) { /* ... */ },
    true)

// 完全自定义（可指定 sync 执行，慎用阻塞调用）
rt.Dispatcher.RegisterRoute(ykit.Route{
    Name: "custom", Description: "desc",
    Match: func(ev *ykit.Event) bool { return true },
    Handle: func(ctx *ykit.Context) {},
    Handled: true, Async: true,
})

rt.Dispatcher.Routes() // 已注册路由名
```

**约定**：

- `Match` 必须快速、无副作用，不要调用会阻塞的 `Host.Request` / 网络 / 磁盘；需要外部数据请在 `Handle` 中处理。
- `RegisterCommand` 的 `Match` 返回 true 即意味着 `handled:true`，所以配置开关（如 `default_state` / `no_pro`）需要在 `Match` 中判断。
- 处理器 panic 会被 recover 并写 `host.log` error，不会影响插件。
- 主插件 `event.dispatch` 在分发前会调用 `Stats.IncRecv(ev)`；命中 `Handled=true` 的路由时自动 `Stats.IncHit(ev)`。

## Stats（`stats.go`）

```go
ctx.Stats.IncSent(botID)        // 成功发送一条消息（Context.ReplyMessage 已自动调用）
ctx.Stats.IncScreenshot(botID)  // 渲染并发送一张截图
snap := ctx.Stats.Snapshot()    // Recv/Sent/Screenshot/Users/Groups/Bots/UniqueUsers/UniqueGroups ...
friends, groups, members := ctx.Stats.ObservedContacts(botID)
```

`Snapshot()` 返回深拷贝，可安全用于渲染 / 响应。

## Cache（`cache.go`）

线程安全的 TTL 缓存，满时先清过期再淘汰最旧条目：

```go
c := ykit.NewCache(128) // max <=0 默认 128
c.Set("k", v, 15*time.Second)
if v, ok := c.Get("k"); ok { _ = v }
c.Delete("k"); c.Clear(); c.Len()
```

适合缓存 `host.api` 查询结果、API token、限频状态等临时数据。需要跨重启持久化时可在模块内自行用 `host.readFile` / `host.writeFile` 或 `host.fs`（需 `filesystem` 权限）。

## 测试建议

- 用 `ykit.NewHostClient(ykit.HostClientOptions{DefaultTimeout: ...})` + 自己的假 poll 循环（参考 `internal/ykit/ykit_test.go` 的 `startFakeHost`）构造假的 `host.*` 响应（`host.reply` 返回 `{"message_id":"..."}`，`host.api` 返回 `{"result": ...}` 或 error）。
- 用 `ykit.NewRuntime(host)` 创建运行时，调用模块的 `Register(rt)`，再通过 `rt.Dispatcher.Dispatch(ev, rt.NewContext(ev))` 驱动测试。
- 假宿主需对带 `id` 的调用在后续 `plugin.poll` 中回传 `{"responses":[{"id":"...","result":...}]}`；`Notify` 的 `host.log` 调用 `id` 为空。
