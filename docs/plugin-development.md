# 外置插件 / 适配器开发指南（ABI v1）

本文档说明 wzai 官方外置插件（尤其 `kind:"adapter"` 外置适配器）的原生动态库 ABI、JSON-RPC 协议、`adapter.poll` 异步事件协议、权限声明与审批、事件 payload、配置 schema，以及各平台构建命令。

参考实现：

- 本仓库模板：`adapters/_template/`（Go c-shared，复制即用）
- 共享 SDK：`sdk/`（协议常量、wire 类型、队列、Mux、`plugin.json` 解析）
- wzai 核心源码：`wzai/pluginabi/`、`wzai/pluginhost/`、`wzai/adapterhost.go`、`wzai/plugin_permissions.go`

## 1. 总体架构

外置插件是一个动态库：

| 平台 | 扩展名 |
| --- | --- |
| Windows | `.dll` |
| Linux | `.so` |
| macOS | `.dylib` |

wzai 启动时扫描 `external_dir`（默认 `plugins_ext/`，在 `wzai.yaml` 中配置），加载每一个动态库并调用：

```c
int wzai_plugin_init(const host_api_t *host, plugin_api_t **out);
const char *plugin_call(const char *method, const char *payload);
void plugin_shutdown(void);
```

- `wzai_plugin_init` 返回 `0` 表示成功，并把 `plugin_api_t` 通过 `out` 返回；`abi` 必须等于 `1`（`pluginabi.ABIVersion`），否则宿主拒绝加载。
- `plugin_call` 是宿主调用插件的唯一入口：`method` 为方法名，`payload` 为 JSON 字符串（可能为空串），返回 JSON 字符串（由插件持有，在下一次 `plugin_call` 前有效）。
- `plugin_shutdown` 清理资源；宿主通常通过 `plugin.shutdown` RPC 方法调用清理，同时也会解析该导出符号。

`plugin_api_t` 的 `callFn` / `shutFn` 可以留 0（Go c-shared 就是这样，宿主按导出符号名 `plugin_call` / `plugin_shutdown` 解析），也可以由 C 插件直接填入函数指针。

### 结构体布局（必须逐字段一致）

```c
typedef struct {
    uint64_t abi;        // 宿主 ABI 版本，当前为 1
    uintptr_t call_fn;   // cgo 宿主的同步回调入口；0 表示需要走 host.call 兜底
    uint64_t slot;       // 本插件的宿主槽位号
} host_api_t;

typedef struct {
    uint64_t abi;        // 插件声明的 ABI 版本，必须为 1
    uintptr_t call_fn;   // plugin_call 指针，可为 0（宿主按符号名解析）
    uintptr_t shut_fn;   // plugin_shutdown 指针，可为 0
} plugin_api_t;
```

> `host_api_t.call_fn` 在当前版本中不作为插件直接调用宿主的主路径：外置适配器统一通过**响应信封的 `host` 数组**（同步）或 **`adapter.poll`**（异步）把宿主调用交回给 wzai。C 插件因此无需理解 Go 函数指针。

### 最小 C 插件

```c
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#if defined(_WIN32)
#define WZAI_EXPORT __declspec(dllexport)
#else
#define WZAI_EXPORT __attribute__((visibility("default")))
#endif

typedef struct { uint64_t abi; uintptr_t call_fn; uint64_t slot; } host_api_t;
typedef struct { uint64_t abi; uintptr_t call_fn; uintptr_t shut_fn; } plugin_api_t;

WZAI_EXPORT const char *plugin_call(const char *method, const char *payload);
WZAI_EXPORT void plugin_shutdown(void);

WZAI_EXPORT int wzai_plugin_init(const host_api_t *host, plugin_api_t **out) {
    plugin_api_t *api = (plugin_api_t *)calloc(1, sizeof(plugin_api_t));
    if (!api) return 1;
    api->abi = 1;
    api->call_fn = (uintptr_t)plugin_call;
    api->shut_fn = (uintptr_t)plugin_shutdown;
    *out = api;
    return 0;
}

WZAI_EXPORT const char *plugin_call(const char *method, const char *payload) {
    if (strcmp(method, "plugin.register") == 0) {
        return "{\"name\":\"echo\",\"version\":\"1.0.0\",\"kind\":\"plugin\","
               "\"permissions\":[\"events\",\"send_message\"]}";
    }
    if (strcmp(method, "plugin.setup") == 0) return "{\"ok\":true}";
    if (strcmp(method, "plugin.shutdown") == 0) return "{\"ok\":true}";
    return "{\"error\":\"unknown method\"}";
}

WZAI_EXPORT void plugin_shutdown(void) { /* cleanup */ }
```

C 插件返回字符串的生命周期由插件自己管理（静态缓冲区 / 每次调用覆盖上一次的缓冲区），宿主会立即复制。

### Go c-shared 插件

Go 的 `//export` 只能出现在 `package main`，因此：

- 协议逻辑放在普通 `.go` 文件（**不 import "C"**），`CGO_ENABLED=0` 时也能 `go test ./...`；
- 导出符号放在 `//go:build cgo` 的 `cgo_main.go`；
- 另提供 `//go:build !cgo` 的空 `func main() {}` 以便无 cgo 工具链时编译测试。

`adapters/_template/` 已按此拆分：

- `main.go`：`handleCall(method, payload)` 与 `sdk.Mux` 方法分派；
- `cgo_main.go`：`wzai_plugin_init` / `plugin_call` / `plugin_shutdown`，并复用上一响应缓冲区（避免每 50ms 的 poll 泄漏内存）；
- `nocgo_main.go`：无 cgo 占位。

Go c-shared 注意事项：

- 需要 C 编译器：Linux `gcc`，macOS `clang`，Windows 需要 **MinGW-w64 gcc**（MSVC 不支持 Go c-shared）。
- 插件 panic 若跨过 cgo 边界会直接终止整个 wzai 进程；`sdk.Mux.Dispatch` 会 recover 并把 panic 转成 `{"error":...}`，协议处理中请使用 Mux 或自行 recover。
- 宿主不会 `FreeLibrary`/卸载 Go c-shared 动态库（Go 运行时线程/回调会失效），模块会保持映射到进程退出；这是宿主有意为之。

## 2. 方法协议

### 2.1 公共方法（所有外置插件）

| 方法 | 方向 | payload | 响应 |
| --- | --- | --- | --- |
| `plugin.register` | 宿主 → 插件 | 空 | 插件信息对象（见下） |
| `plugin.setup` | 宿主 → 插件 | 插件配置 JSON | `{"ok":true}` 或 `{"error":"..."}` |
| `plugin.shutdown` | 宿主 → 插件 | 空 | `{"ok":true}`（可带 `host` 数组） |
| `event.dispatch` | 宿主 → 插件 | 事件 JSON | `{"result":...}` **可带 `host` 数组** |

`plugin.register` 返回对象字段（`pluginhost.PluginInfo`）：

```json
{
  "name": "gooq",
  "kind": "adapter",
  "version": "1.0.0",
  "description": "gooq QQ PC protocol adapter",
  "events": ["message"],
  "permissions": ["adapter", "log", "events", "network"],
  "schema": {
    "adapter_fields": [],
    "instance_fields": [],
    "instance_default": {}
  }
}
```

- `kind:"adapter"` 表示外置适配器；缺省或其它值为普通插件。
- `name` 必填且不能与内置/已注册适配器重名。
- `schema` 是 WebUI 配置表单 schema，详见第 6 节。
- `permissions` 声明需要的权限，详见第 4 节。

### 2.2 外置适配器方法（`kind:"adapter"`）

| 方法 | payload | 语义 / 成功响应 |
| --- | --- | --- |
| `adapter.validate` | 适配器配置 map（`adapters.<name>` 的完整配置，含 `instances`） | 配置合法返回 `{"ok":true}` / 任意非 error 响应；非法返回 `{"error":"..."}`，宿主把它作为校验错误 |
| `adapter.start` | 适配器配置 map | 连接后端、启动后台 goroutine；返回 `{"result":"ok","host":[...]}`，可在 `host` 中同步 `adapter.emit bot_connected` |
| `adapter.stop` | `{"reason":"..."}` | 停止连接；返回 `{"result":"ok","host":[...]}`，通常在 `host` 中 `adapter.emit bot_disconnected` |
| `adapter.instances` | 空 | 返回**裸 JSON 数组** `AdapterInstanceInfo[]`（宿主也兼容 `{"result":[...]}` 包装） |
| `adapter.send` | `{"bot_id":"...","target":{...},"message":{...}}` | 发送消息；返回 `{"result":{"message_id":"..."}}`（`SentMessage`） |
| `adapter.api` | `{"bot_id":"...","action":"...","params":{...}}` | 自定义 API；返回 `{"result": ...}` |
| `adapter.poll` | `{}`（或空） | 排空后台异步宿主调用；返回 `{"host":[...]}` 或 `{"host":[],"result":...}` |
| `plugin.setup` | 插件配置（`plugin_configs.<name>`） | `{"ok":true}` |
| `plugin.shutdown` | 空 | 停掉所有实例并返回 `{"result":{"ok":true},"host":[bot_disconnected...]}` |

宿主对每个已加载句柄的调用是串行化的（所有实例共享同一调用锁），所以 `adapter.poll` 不会与 `adapter.start` / `adapter.send` / `adapter.stop` 并发执行；但插件内部的 goroutine 会与这些调用并发，共享状态必须加锁。

#### 响应信封

所有方法的响应都按统一信封解析（`pluginhost.Handle.processPluginResponse`）：

```json
{
  "result": { "...": "..." },
  "host": [
    {"id": "h1", "method": "adapter.emit", "payload": {"action": "log", "msg": "hi"}},
    {"id": "h2", "method": "adapter.emit", "payload": {"action": "bot_connected", "bot_id": "bot-1", "nickname": "Main"}}
  ],
  "error": ""
}
```

- `host` 数组中的每个请求都会被宿主**同步**执行（按顺序），任何方法（包括 `adapter.start/stop/send/api/instances`、`plugin.setup/shutdown`、`event.dispatch`）的响应都可以携带 `host`。
- 顶层非空 `error` 被宿主视为调用失败（返回 Go error）。
- 非空 `result` 会被解包后交给调用方；没有 `result` 时保留原始响应。
- 非对象响应（例如 `adapter.instances` 直接返回 `[...]`）原样透传。
- `plugin.register` 可以返回裸对象，也可以返回 `{"result":{...}}`（模板/SDK 返回裸对象）。

#### `adapter.poll` 异步事件协议（重点）

后台 goroutine（网络线程、长轮询循环等）**不能**直接调用宿主。它们把 `adapter.emit` 调用放入线程安全队列；wzai 在 `adapter.start` 成功后启动 poll 循环：

1. 默认每 **50ms** 调用一次 `adapter.poll`，单次调用超时 **2s**。
2. 插件应立即返回 `{"host":[...]}`（排空当前队列，通常为空数组 `[]`），**不要做长轮询/阻塞等待**——阻塞超过 2s 会让宿主停止 poll 循环并记录警告。
3. 宿主会同步处理返回的 `host` 数组（`adapter.emit` 等）。
4. 如果 `adapter.poll` 返回 `"unknown method"` / `"unsupported"` / `"not implemented"` 等终止性错误，宿主**永久停止**该适配器的 poll 循环（兼容旧适配器）。
5. 其他错误会让宿主按指数退避重试（最大 1s）。
6. `adapter.stop` 时宿主先停止 poll 循环并等待其退出，再调用 `adapter.stop`；因此停止后的异步 emit 不会被处理，`adapter.stop` 应清空队列并把 `bot_disconnected` 放在**同步响应的 `host` 数组**里返回。

poll 行为可通过适配器配置调整（`adapters.<name>` 顶层键）：

| 配置键 | 说明 |
| --- | --- |
| `poll` / `poll_enabled` / `enable_poll` | 设为 `false` 关闭 poll 循环 |
| `poll_interval_ms` / `poll_interval` | 轮询间隔（毫秒数字或 Go duration 字符串如 `"100ms"`），默认 50ms |
| `poll_timeout_ms` / `poll_timeout` | 单次 `adapter.poll` 调用超时，默认 2s |

SDK 的 `sdk.HostCallQueue` 提供 `EmitLog` / `EmitBotConnected` / `EmitBotDisconnected` / `EmitEvent` 与 `Drain()`，队列默认上限 8192，满时丢最旧并计数（`Dropped()`），避免宿主不 poll 时无限增长。

> 注意：`adapter.start` / `adapter.stop` 返回的 `host` 数组只用于当次同步要处理的调用（如 `bot_connected`、`bot_disconnected`）。后台 goroutine 产生的事件必须进队列由 `adapter.poll` 取出；在 `adapter.start` 期间就绪的事件可以先返回在 start 的 `host` 中或留给 poll。

### 2.3 `adapter.emit` payload（插件 → 宿主）

```json
{"action":"bot_connected","bot_id":"bot-1","nickname":"Main","uin":10001}
{"action":"bot_disconnected","bot_id":"bot-1","reason":"connection closed"}
{"action":"event","event":{"kind":"message","type":"message.group","bot_id":"bot-1","..."}}
{"action":"log","msg":"connected"}
```

| action | 字段 | 行为 |
| --- | --- | --- |
| `bot_connected` | `bot_id`（必填）、`nickname`、`uin`（数字或字符串） | 宿主注册 Bot，之后才能对其 `adapter.send`；可重复报告同一 `bot_id` 更新昵称等 |
| `bot_disconnected` | `bot_id`、`reason` | 从适配器注销 Bot 并向上游派发断连事件 |
| `event` | `event` 对象（见第 5 节） | 构造 `core.Event` 并投递到事件总线 |
| `log` | `msg`、可选 `level`（`debug|info|warn|error`） | 输出适配器日志 |

## 3. 宿主方法与权限

插件 → 宿主的调用统一放在响应 `host` 数组或 `adapter.poll` 结果中；`method` 为宿主方法名。普通插件也可使用 `host.reply` / `host.send` / `host.log` / `host.getConfig` 等。敏感方法按下表检查权限；未授权时返回 `{"error":"permission denied: ..."}` 而不执行。

| 宿主方法 | 需要权限 | payload / 结果 |
| --- | --- | --- |
| `host.log` | `log`（基础） | `{"level":"info","msg":"..."}` |
| `host.reply` / `host.send` | `send_message`（基础） | 见 `pluginabi` / 示例 `echo_c` |
| `host.exec` / `host.terminal` | `terminal`（敏感） | `{"command":"echo","args":["hi"],"cwd":".","timeout_ms":2000}` → `{"stdout":"...","stderr":"","exit_code":0,"truncated":false}`；禁 shell、cwd 限于插件工作目录、超时最多 60s |
| `host.http` / `host.network` | `network`（敏感） | `{"method":"GET","url":"https://...","headers":{},"body":"","timeout_ms":5000}` → `{"status":200,"headers":{},"body":"..."}`；仅 http/https、禁止 URL 内凭证、默认拦截私网/链路本地地址（`127.0.0.1` 默认允许），响应上限 1 MiB |
| `host.readFile` / `host.writeFile` / `host.fs` | `filesystem`（敏感） | 路径限制在 `data/plugins/<sanitized-name>/` 内，拒绝 `..` 和符号链接逃逸，单文件默认上限 4 MiB |

> 适配器如果需要直接访问网络（例如用 Go 的 `net/http` 连接 Telegram/QQ 服务器），在 `plugin.register`/`plugin.json` 中声明 `network` 即可——这是**声明与审批**层面的要求，并不是 OS 级网络隔离。声明了敏感权限的适配器在管理员批准前处于 pending，`adapter.start` 不会被调用。

## 4. 权限声明与审批

权限名（大小写不敏感，规范化后去重）：

| 权限 | 类型 | 含义 |
| --- | --- | --- |
| `events` | 基础 | 接收事件 |
| `send_message` | 基础 | `host.reply` / `host.send` |
| `log` | 基础 | `host.log` |
| `config` | 基础 | 读取配置 |
| `service` | 基础 | 访问宿主服务 |
| `adapter` | 基础 | 适配器协议（`adapter.*`、`adapter.emit`） |
| `terminal` | **敏感** | `host.exec` / `host.terminal` |
| `network` | **敏感** | `host.http` / `host.network` |
| `filesystem` | **敏感** | `host.readFile` / `host.writeFile` / `host.fs` |

规则：

- 基础权限是信息性的，不阻塞加载；旧插件省略 `permissions` 也能使用非敏感宿主 API。
- 敏感权限（`terminal`/`network`/`filesystem`）必须在 wzai 中**显式批准**，持久化在部署目录的 `data/plugin_permissions.json`（带 `approved_by`/`approved_at`/`history` 审计字段）。
- 声明了未批准敏感权限的插件会被宿主观测为 `pending`，不加载/不调用 `plugin.setup`；外置适配器定义仍会注册，但 `Start` 在发送 `adapter.start` 之前直接失败（日志提示 `pending_permissions` / `permission blocked`）。
- 批准入口：WebUI 的「外部插件权限管理」（需要 root 或 admin 权限授予敏感权限），或直接写 `data/plugin_permissions.json`（建议用宿主提供的 `GrantPluginPermissions` / `RevokePluginPermissions`）。批准后触发重扫/重载（`Runtime.ReloadExternalPlugins()` 或重启 wzai）。
- 权限文件损坏时宿主 fail-closed：所有敏感权限视为未授予，且不会覆盖损坏的审计文件。
- `plugin.json` 的 `permissions` 应与 `plugin.register` 返回的权限一致（`build-index.py` 会按白名单校验未知权限名）。

```json
{
  "version": 1,
  "plugins": {
    "telegram": {
      "permissions": ["network"],
      "approved_by": "admin",
      "approved_at": "2026-12-29T00:00:00Z",
      "updated_at": "2026-12-29T00:00:00Z",
      "history": [
        {"action": "grant", "permissions": ["network"], "actor": "admin", "time": "2026-12-29T00:00:00Z"}
      ]
    }
  }
}
```

**安全边界**：权限检查只发生在 wzai 宿主 API 边界与加载/启动阶段，不是 OS 沙箱。原生插件与 wzai 同进程运行，可以直接调用 OS API。只授权给可信插件。

## 5. 事件 payload（`adapter.emit event`）

`adapter.emit` 的 `event` 字段会被 `externalAdapter.dispatchEvent` 转成 `core.Event` 投递到事件总线。字段（`sdk.EventPayload`）：

| 字段 | 说明 |
| --- | --- |
| `kind` | `message`（缺省） / `notice` / `request` / `meta_event` |
| `type` | 例如 `message.group`、`message.private`、`notice.group.poke`；缺省时由 `kind` + `message_type` 推导 |
| `adapter` | 适配器名（可省略，宿主使用当前适配器） |
| `bot_id` | 发出事件的 Bot ID（必须已通过 `bot_connected` 注册；找不到时宿主回退到该适配器第一个 Bot） |
| `time` | Unix 秒（数字或字符串） |
| `message_type` | `private` / `group` |
| `sub_type` | 子类型（可选） |
| `user_id` / `group_id` / `group_name` | 会话与发送者信息 |
| `message_id` | 消息 ID |
| `raw_message` / `text` | 文本原文（`raw_message` 为空时宿主用 `text`） |
| `quote_id` | 引用消息 ID（可选） |
| `sender` | `{"user_id","nickname","card","role"}`，`role` 为 `owner|admin|member`（群权限判断需要） |
| `message` | `{"segments":[{"type":"text","data":{"text":"hi"}}],"raw_message":"hi"}`；`segment.type` 常见值：`text`、`at`（`data.qq`）、`image`、`face`、`reply`（`data.id`）、`record`、`video`，可带 `attachment`（`url`/`file`/`data`/`mime`/`name`/`size`） |
| `is_to_me` / `at` | 是否 @ 机器人 / 被 @ 的 ID 列表 |
| `notice_type` / `request_type` / `operator_id` / `flag` / `comment` | 通知/请求事件字段 |
| `meta_type`（JSON：`meta_type`→ 宿主 `MetaType` 读取 `meta_event_type`） | 元事件类型；JSON 字段名为 `meta_event_type` |

发送消息时宿主调用 `adapter.send` 的 payload：

```json
{
  "bot_id": "bot-1",
  "target": {"type": "group", "group_id": "12345", "user_id": ""},
  "message": {
    "segments": [
      {"type": "reply", "data": {"id": "msg-42"}},
      {"type": "text", "data": {"text": "hello"}},
      {"type": "at", "data": {"qq": "10001"}}
    ],
    "raw_message": "hello"
  }
}
```

- 成功返回 `{"result":{"message_id":"..."}}`。
- `target.type` 为 `private` 或 `group`；私聊用 `user_id`，群聊用 `group_id`。
- 推荐同时解析 `message`（结构化 segments）与字符串兜底形式（参考 `gooq_adapter` 的 `parseOutgoingMessage`）。
- `adapter.instances` 返回 `AdapterInstanceInfo[]`：`name`、`bot_id`、`nickname`、`uin`、`protocol`、`url`（例如扫码登录 URL）、`online`。

## 6. 配置 schema（WebUI 表单）

`plugin.register` 返回的 `schema` 是 `core.AdapterSchema` JSON：

```json
{
  "adapter_fields": [],
  "instance_fields": [
    {
      "key": "name",
      "label": "实例名称",
      "type": "text",
      "required": true,
      "default": "main",
      "description": "实例唯一名称",
      "placeholder": "qq-main"
    },
    {
      "key": "endpoint",
      "label": "服务地址",
      "type": "text",
      "required": true,
      "default": "https://api.example.com"
    },
    {
      "key": "token",
      "label": "Token",
      "type": "secret",
      "description": "留空时读取环境变量"
    },
    {
      "key": "mode",
      "label": "模式",
      "type": "select",
      "options": ["poll", "webhook"],
      "default": "poll"
    },
    {
      "key": "reconnect",
      "label": "断线重连",
      "type": "switch",
      "default": true
    },
    {
      "key": "interval",
      "label": "间隔（秒）",
      "type": "number",
      "default": 3
    }
  ],
  "instance_default": {"name": "main", "mode": "poll", "reconnect": true}
}
```

- `instance_fields` 描述 `adapters.<id>.instances[]` 的每个实例字段；`adapter_fields` 描述 `adapters.<id>` 顶层字段（很少用）。
- `type` 取值：`text` | `secret` | `number` | `switch` | `select` | `textarea`。
- `select` 的选项放在 `options`。
- `plugin.json` 可携带同一份 `schema`；模板通过 `//go:embed plugin.json` 在 `plugin.register` 中原样返回，避免注册信息与索引元数据漂移。
- `adapter.validate` 接收的是 `adapters.<id>` 的完整配置 map（通常形如 `{"instances":[...], "poll_interval_ms": 50}`），需要自行校验必填项、重复实例名、路径逃逸等。

## 7. `plugin.json` 元数据与 `sdk.Metadata`

每个官方适配器目录（`adapters/<dir>/`，目录名以 `_` 开头会被索引/构建脚本跳过）必须包含 `plugin.json`：

```json
{
  "id": "my-adapter",
  "name": "My Adapter",
  "description": "What this adapter does",
  "version": "1.0.0",
  "kind": "adapter",
  "license": "AGPL-3.0-or-later",
  "permissions": ["adapter", "log", "events", "network"],
  "tags": ["adapter", "chat"],
  "homepage": "https://github.com/wzaidev/wzai-official-extras/tree/main/adapters/my-adapter",
  "author": "wzaidev",
  "events": [],
  "schema": {"adapter_fields": [], "instance_fields": [], "instance_default": {}},
  "build_package": "."
}
```

| 字段 | 必填 | 说明 |
| --- | --- | --- |
| `id` | 是 | 小写字母/数字/`-`/`_`/`.`，以字母或数字开头；作为 `adapters.<id>`、`dist/<id>/`、索引条目 ID |
| `version` | 是 | 插件版本（semver）；发布 tag `v<version>` 需与发布内容一致 |
| `name` | 否 | 显示名，缺省等于 `id` |
| `description` | 否 | 简介 |
| `kind` | 否 | 缺省 `"adapter"` |
| `license` | 否 | 缺省 `AGPL-3.0-or-later`；独立许可证的适配器在目录内放自己的 `LICENSE` 并在此声明（如 `AGPL-3.0-only`、`MIT`） |
| `permissions` | 否 | 权限名数组，必须在白名单内；省略为 `[]` |
| `tags` | 否 | 标签数组，用于市场筛选 |
| `homepage` | 否 | 缺省指向仓库内 `adapters/<dir>` 页面 |
| `author` / `repo` | 否 | 索引中可选携带 |
| `events` | 否 | 普通插件声明接收的事件类型（适配器可省略） |
| `schema` | 否 | 同 `plugin.register.schema` |
| `build` / `build_package` | 否 | 可选构建提示：`build.package` 或 `build_package` 指定 `go build` 的包路径（缺省 `.`）；`build-adapters.py` 只读取包路径 |

`id` 可以与目录名不同（例如目录 `adapters/wecom` 的 `id` 为 `wzai-official-wecom`），但 `dist/<id>/...` 与索引都使用 `id`。新适配器推荐目录名与 `id` 一致。

## 8. 构建命令与平台扩展名

### 约定输出路径

```
dist/<id>/<platform>/<id>.<ext>
```

`<platform>` 取值（索引支持的全部平台）：

| 平台 | GOOS/GOARCH | 扩展名 | 产物路径示例 |
| --- | --- | --- | --- |
| `windows-amd64` | windows/amd64 | `.dll` | `dist/telegram/windows-amd64/telegram.dll` |
| `linux-amd64` | linux/amd64 | `.so` | `dist/telegram/linux-amd64/telegram.so` |
| `linux-arm64` | linux/arm64 | `.so` | `dist/telegram/linux-arm64/telegram.so` |
| `darwin-amd64` | darwin/amd64 | `.dylib` | `dist/telegram/darwin-amd64/telegram.dylib` |
| `darwin-arm64` | darwin/arm64 | `.dylib` | `dist/telegram/darwin-arm64/telegram.dylib` |

### 手动构建

```sh
# 在适配器目录内执行（例：adapters/my-adapter，id=my-adapter）
cd adapters/my-adapter

# Linux amd64（需要 gcc）
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 \
  go build -buildmode=c-shared -trimpath -ldflags "-s -w" \
  -o ../../dist/my-adapter/linux-amd64/my-adapter.so .

# Linux arm64 交叉编译（需要 aarch64-linux-gnu-gcc）
CGO_ENABLED=1 GOOS=linux GOARCH=arm64 CC=aarch64-linux-gnu-gcc \
  go build -buildmode=c-shared -trimpath -ldflags "-s -w" \
  -o ../../dist/my-adapter/linux-arm64/my-adapter.so .

# Windows amd64（需要 MinGW-w64 gcc，PowerShell）
$env:CGO_ENABLED="1"; go build -buildmode=c-shared -trimpath -ldflags "-s -w" `
  -o ..\..\dist\my-adapter\windows-amd64\my-adapter.dll .

# macOS arm64（需要 Xcode command line tools / clang）
CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 \
  go build -buildmode=c-shared -trimpath -ldflags "-s -w" \
  -o ../../dist/my-adapter/darwin-arm64/my-adapter.dylib .
```

### 使用仓库脚本（推荐）

```sh
# 构建全部适配器到 dist/<id>/<platform>/<id>.<ext>，同时输出扁平 release 资产 <id>-<platform>.<ext>
python scripts/build-adapters.py --platform linux-amd64 --out-dir dist --release-dir release-assets

# 只构建某个适配器
python scripts/build-adapters.py --platform windows-amd64 --only telegram

# 构建模板做冒烟测试（_template 默认被跳过）
python scripts/build-adapters.py --platform linux-amd64 --include-template --out-dir dist

# 仅构建 linux-arm64 时在环境里指定 CC
CC=aarch64-linux-gnu-gcc python scripts/build-adapters.py --platform linux-arm64 --out-dir dist
```

脚本会设置 `GOOS`/`GOARCH`/`CGO_ENABLED=1`，并在每个适配器目录执行：
`go build -buildmode=c-shared -trimpath -ldflags "-s -w" -o <abs dist path> <build.package>`。

### 本地测试

```sh
# 协议逻辑测试（不需要 C 编译器）
cd adapters/_template && CGO_ENABLED=0 go test ./...

# SDK 测试
cd sdk && go test ./...
```

### 在本地 wzai 中加载

1. 将产物复制到部署目录的 `plugins_ext/`（或 `wzai.yaml` 中 `external_dir` 指定的目录），文件名建议为 `<name>.dll|.so|.dylib`（例如 `telegram.dll`）。
   - 也可保留 `dist/<id>/<platform>/` 目录结构：宿主扫描 `external_dir` 顶层文件，因此需要把库文件复制到 `plugins_ext/` 根下。
2. 在 `wzai.yaml` 配置适配器（键为 `plugin.register` 返回的 `name`，即 `plugin.json.id`）：

```yaml
external_dir: plugins_ext
adapters:
  telegram:
    instances:
      - name: main
        token: "123456:ABC..."
```

3. 启动 wzai。若插件声明了敏感权限（如 `network`），首次会被挂起为 pending：在 WebUI 插件权限页由 root/admin 批准，或编辑 `data/plugin_permissions.json` 后重载/重启。
4. 在 WebUI 查看适配器实例（`adapter.instances`）与日志（`adapter.emit log`）。

## 9. 常见坑

- **`adapter.poll` 阻塞**：不要在 poll 里等待新事件，超过 2s 宿主会停止轮询并警告。poll 应只做队列排空。
- **忘记 `bot_connected`**：未注册 Bot 时 `adapter.send` 无法路由，事件也会找不到 Bot。
- **在 goroutine 里直接调用 C 回主机的 `call_fn`**：不要这么做；统一走队列 + `adapter.poll`。
- **`adapter.stop` 依赖 poll 发送 `bot_disconnected`**：停止时 poll 已先停，断连必须放在 `adapter.stop` 的同步响应 `host` 里返回。
- **`plugin.register` 漏声明 `network`**：运行时宿主仍会拒绝 `host.http`；适配器自己用 Go `net/http` 不走 `host.http`，但仍应在 manifest 中声明 `network` 以便管理员审批知情（插件市场/权限页会展示）。
- **在响应中返回空字符串**：宿主把 nil/空串当作无响应；每个方法都应返回至少 `{}` 或 `{"ok":true}` / `{"error":"..."}`。
- **跨平台 cgo**：linux-arm64 需要交叉 gcc，Windows 需要 MinGW-w64 gcc，macOS 需要匹配的 clang/SDK；没有工具链时可只跑 `CGO_ENABLED=0 go test ./...`。
- **AK/SK、Token 等密钥**：schema 用 `secret` 类型，避免在日志/索引中输出。
