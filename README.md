# wzai-official-extras

wzai 官方外置插件 / 协议适配器仓库：以原生动态库（`.dll` / `.so` / `.dylib`）形式发布符合 wzai 插件 ABI（v1）的适配器与插件，并提供共享 SDK、模板、索引与构建/发布工具。

**发布形态（v1.1.0+）**：Releases 与 `index.json` 发布 **all-in-one adapters bundle**（`official-extras`）以及独立功能插件 `yenai`；前者（`official-extras-<platform>.<ext>`，id `official-extras`），把全部 19 个适配器合并进同一个动态库、共享一份 Go runtime —— 单平台从约 145MB（19 个独立库）降到约 19MB（约 -87%）。安装后宿主仍把每个适配器作为独立插件注册，各自拥有独立配置 schema、权限审批、启停与状态。单个适配器源码仍保持独立 Go module，可继续单独测试和按需构建。

- 主仓库：[wzaidev/wzai](https://github.com/wzaidev/wzai)
- 插件索引：[`index.json`](index.json)（schema 1）
- 开发指南：[`docs/plugin-development.md`](docs/plugin-development.md)
- 索引格式与发布：[`docs/index-format.md`](docs/index-format.md)

## 仓库结构

```
.
├─ adapters/
│  ├─ _template/         # 最小 Go c-shared 外置适配器模板（复制即用，索引/构建默认跳过）
│  └─ <adapter>/         # 各官方适配器：plugin.json + go.mod + main.go（+ 自己的 LICENSE）
├─ sdk/                  # 共享 Go SDK（ABI 常量、wire 类型、HostCallQueue、Mux、plugin.json 解析）
├─ scripts/
│  ├─ plugin_common.py   # 平台表、plugin.json 校验、产物发现等共享逻辑
│  ├─ build-index.py     # 扫描 adapters/*/plugin.json + dist/ 生成/校验 index.json
│  ├─ build-adapters.py  # 按平台单独构建各适配器（开发/按需）
│  └─ build-bundle.py    # 把全部适配器合并为一个 bundle 动态库（发布用）
├─ adapters/bundle/      # bundle 元数据（id: official-extras，kind: bundle）
├─ docs/
│  ├─ plugin-development.md  # ABI、adapter.poll、权限、事件 payload、schema、构建
│  └─ index-format.md        # index.json schema、脚本用法、插件市场源、发布流程
├─ index.json            # 插件索引（schema 1，列出已构建产物的官方适配器）
├─ LICENSE               # AGPL-3.0-or-later（各插件目录可有自己的 LICENSE）
└─ .github/workflows/    # ci.yml + release.yml
```

## 官方插件清单

官方仓库包含 **19 个适配器插件**：AstrBot 的 18 个协议适配器移植（Go c-shared 动态库）+ `gooq`（QQ PC 协议，AGPL-3.0-only）。单个适配器元数据在 `adapters/<id>/plugin.json`；发布时打包为 `official-extras` bundle（`adapters/bundle/plugin.json`），宿主通过 bundle ABI 将其中每个适配器分别注册、授权和启停。

| 插件 ID | 类型 | 说明 | 声明权限 | 许可证 |
| --- | --- | --- | --- | --- |
| `telegram` | adapter | Telegram Bot API（getUpdates 长轮询；文本/@/引用/图片） | `network`, `events`, `send_message`, `adapter` | AGPL-3.0-or-later |
| `discord` | adapter | Discord Gateway v10 + REST（文本/@/引用/图片；角色缓存） | `network`, `events`, `send_message`, `adapter` | AGPL-3.0-or-later |
| `slack` | adapter | Slack Socket Mode / Webhook + Web API（文本/@/引用/图片） | `network`, `events`, `send_message`, `adapter` | AGPL-3.0-or-later |
| `mattermost` | adapter | Mattermost REST + WebSocket（文本/@/引用/图片） | `network`, `events`, `send_message`, `adapter` | AGPL-3.0-or-later |
| `misskey` | adapter | Misskey Streaming API + REST（通知/私聊/房间/图片） | `network`, `events`, `send_message`, `adapter` | AGPL-3.0-or-later |
| `kook` | adapter | KOOK OpenAPI + Gateway WebSocket（KMarkdown/卡片/图片/撤回） | `adapter`, `events`, `log`, `send_message`, `network` | AGPL-3.0-or-later |
| `satori` | adapter | Satori 协议 WebSocket 事件 + HTTP API | `adapter`, `events`, `log`, `send_message`, `network` | AGPL-3.0-or-later |
| `line` | adapter | LINE Messaging API Webhook + reply/push REST | `adapter`, `events`, `log`, `send_message`, `network` | AGPL-3.0-or-later |
| `webchat` | adapter | 独立 HTTP/WebSocket 聊天服务（内置页面与历史广播） | `adapter`, `events`, `log`, `send_message`, `network` | AGPL-3.0-or-later |
| `aiocqhttp` | adapter | OneBot v11（正向/反向 WS、HTTP 事件与 API） | `adapter`, `events`, `log`, `send_message`, `network` | AGPL-3.0-or-later |
| `qqofficial` | adapter | QQ 官方机器人 WebSocket Gateway + OpenAPI | `adapter`, `events`, `send_message`, `log`, `network` | AGPL-3.0-or-later |
| `qqofficial_webhook` | adapter | QQ 官方机器人 Webhook 回调（Ed25519 验签） | `adapter`, `events`, `send_message`, `log`, `network` | AGPL-3.0-or-later |
| `dingtalk` | adapter | 钉钉 Stream 模式 WebSocket + 机器人 REST | `adapter`, `events`, `send_message`, `log`, `network` | AGPL-3.0-or-later |
| `lark` | adapter | 飞书/Lark Webhook 回调（验签/AES 解密）+ OpenAPI | `adapter`, `events`, `send_message`, `log`, `network` | AGPL-3.0-or-later |
| `wecom` | adapter | 企业微信自建应用回调（验签/AES 解密）+ REST | `adapter`, `log`, `events`, `network` | AGPL-3.0-or-later |
| `wecom_ai_bot` | adapter | 企业微信智能机器人长连接 + Webhook | `adapter`, `log`, `events`, `network` | AGPL-3.0-or-later |
| `weixin_oc` | adapter | 个人微信 OpenClaw/iLink 长轮询 + 媒体加密上传 | `adapter`, `log`, `events`, `network` | AGPL-3.0-or-later |
| `weixin_official_account` | adapter | 微信公众号回调（验签/AES 解密）+ 客服消息 REST | `adapter`, `log`, `events`, `network` | AGPL-3.0-or-later |
| `gooq` | adapter | QQ PC 协议适配器（基于 [`github.com/wzaidev/gooq`](https://github.com/wzaidev/gooq)，独立 AGPL-3.0-only） | `adapter`, `log`, `events` | **AGPL-3.0-only** |

各适配器 README 说明了从 AstrBot 对应源码移植的范围、未实现项与配置字段；`index.json` 由构建产物自动生成（`scripts/build-index.py`）。

### 外置功能插件 `yenai`

`plugins/yenai/` 是从 [Yenai-Plugin v2](https://github.com/yeyang52/yenai-plugin)（GPL-3.0）独立移植的功能插件（独立动态库 `yenai.<ext>`，与 `official-extras` 适配器 bundle 分开发布/安装）：

- **状态面板完整移植**：`#状态` / `#椰奶状态` / `#状态pro` / `#状态debug`、`#椰奶监控`、`#原图`；保留 Bot 卡片、系统/CPU/RAM/SWAP/磁盘/Disk IO/网络图表/网站测试/进程/FastFetch/版权等全部板块与样式，由宿主机截图服务渲染成图片回复。
- **助手**：头像/昵称/签名/状态/群名片/群头像/群名称/退群/删好友/好友群列表/撤回/发私聊/发群聊/发群列表/获取直链/取 face/OCR/查看头像/黑白名单/拉黑拉白等。
- **群助手/群管**：禁言/解禁/全体禁言/踢人/设管理/头衔/禁言列表/清理解禁/不活跃排行/最近入群/发通知/定时禁言/加精/违禁词/入群验证/投票/白名单自动解禁/群公告/私聊群管等。
- 通过宿主 `host.screenshot` / `host.api` / `host.runtimeInfo` 与 `plugin.poll` 异步桥工作，需要批准 `network`、`filesystem` 敏感权限。
- 详细命令、配置（`external.yenai.config`）、支持范围/限制与 GPL-3.0 许可说明见 [`plugins/yenai/README.md`](plugins/yenai/README.md)。
- 构建：`python scripts/build-plugins.py --platform windows-amd64 --out-dir dist`（其他平台同理，或 Release 资产 `yenai-<platform>.<ext>`）；安装到 `plugins_ext/yenai.<ext>` 后重启或在 `/control/plugins` 批准权限。

## 如何使用（在 wzai 中加载）

### 方式一：WebUI 插件市场一键安装（推荐）

wzai 管理界面提供 `/control/market`（插件市场），首次启动自动附带官方索引源：

`https://raw.githubusercontent.com/wzaidev/wzai-official-extras/main/index.json`

1. 用 root 或具有 `plugins` + `admin` 权限的账号登录 WebUI，打开 **插件市场**。
2. 刷新目录，选择 `Official Extras Adapter Bundle`（`official-extras`）点击 **安装**。市场会按当前平台（含 Alpine/musl 自动识别）下载 `official-extras-<platform>.<ext>`、校验 `sha256` 并原子安装到 `plugins_ext/`，写入 `data/plugin_market.json`，随后触发热重载。一个 bundle 即包含全部 19 个适配器。
3. bundle 内的适配器按各自 `plugin.register` 权限独立展示：声明敏感权限（如 `network`）的适配器会进入 **pending**，在 WebUI 的外部插件权限页（`/control/plugins`）分别批准后才会启动；未配置/未批准的适配器不会占用连接。
4. 可在插件市场添加其他索引源（`POST /api/plugins/market/sources`，body `{"url":"https://.../index.json"}`），目录会合并展示。

### 方式二：手动下载安装

1. 从 [Releases](https://github.com/wzaidev/wzai-official-extras/releases) 下载 `official-extras-<platform>.<ext>`（或按 [`index.json`](index.json) 中 `platforms.<platform>.url` 下载并校验 `sha256`），放入部署目录的 `plugins_ext/`（或 `wzai.yaml` 中 `external_dir` 指定的目录），文件名保持 `official-extras.<ext>`。
2. 在 `wzai.yaml` 中配置 `adapters.<id>`，例如：

   ```yaml
   external_dir: plugins_ext
   adapters:
     telegram:
       instances:
         - name: main
           token: "123456:ABC..."
   ```

3. 启动 wzai，并在 WebUI 批准敏感权限后启用。
4. 在 WebUI 查看实例状态与日志；`adapter.poll` 默认每 50ms 轮询一次，用于把后台事件（消息、连接/断连、日志）交给宿主。

协议细节、权限表、事件 payload、配置 schema 与手写 C 插件示例见 [`docs/plugin-development.md`](docs/plugin-development.md)。

## 添加一个新适配器

1. 复制模板：

   ```sh
   cp -r adapters/_template adapters/my-adapter
   ```

2. 修改 `adapters/my-adapter/plugin.json`：`id`（小写，建议与目录名一致）、`name`、`description`、`version`、`license`、`permissions`（必须在 `events`/`send_message`/`log`/`config`/`service`/`adapter`/`terminal`/`network`/`filesystem` 白名单内）、`tags`、`homepage`、`schema`。
3. 修改 `adapters/my-adapter/go.mod` 的 module 路径；保留对 SDK 的引用：

   ```
   require github.com/wzaidev/wzai-official-extras/sdk v0.0.0

   replace github.com/wzaidev/wzai-official-extras/sdk => ../../sdk
   ```

4. 在 `main.go` 中实现 `adapter.validate` / `adapter.start` / `adapter.stop` / `adapter.instances` / `adapter.send` / `adapter.api` / `adapter.poll`（模板已用 `sdk.Mux` + `sdk.HostCallQueue` 接好全部方法）。后台 goroutine 只向 `HostCallQueue` 推送 `EmitEvent`/`EmitLog`/`EmitBotConnected`/`EmitBotDisconnected`，由 `adapter.poll` 统一交给宿主。
5. 保留 `cgo_main.go`（`//go:build cgo`，导出 `wzai_plugin_init` / `plugin_call` / `plugin_shutdown`）与 `nocgo_main.go`。
6. 写测试（`CGO_ENABLED=0 go test ./...` 可运行），并确保 `plugin.json` 的 `permissions` 与 `plugin.register` 返回的一致。
7. 构建并更新索引：

   ```sh
   python scripts/build-adapters.py --platform linux-amd64 --out-dir dist
   python scripts/build-index.py --output index.json
   python scripts/build-index.py --check
   ```

约定：`adapters/<dir>/plugin.json` 提供元数据；`adapters/<dir>/go.mod` 为独立 Go module，`package main` 位于模块根（或 `plugin.json` 的 `build.package` / `build_package` 指定包路径）；产物路径 `dist/<id>/<platform>/<id>.<ext>`。`scripts/build-index.py` 会跳过以 `_` 或 `.` 开头的目录（如 `_template`）。

## 共享 SDK 与模板

- `sdk/`：独立 Go module `github.com/wzaidev/wzai-official-extras/sdk`，无第三方依赖。提供 ABI/方法/权限常量，wire 类型（`Info`、`AdapterSchema`、`InstanceInfo`、`SendRequest`、`APIRequest`、`Message`、`EventPayload`、`EmitPayload`、`HostCall`），响应构造器（`JSON`/`ResultJSON`/`ResultHostJSON`/`HostJSON`/`ErrorJSON`/`OK`），线程安全有界队列 `HostCallQueue`，带 panic 兜底的方法分派 `Mux`，以及解析 `plugin.json` 的 `Metadata`。
- `adapters/_template/`：最小可运行示例，实现全部适配器方法与 `adapter.poll` 空队列排空；`main_test.go` 覆盖协议流程；`go build -buildmode=c-shared` 可直接产出动态库。

## 构建

```sh
# 发布 build：所有适配器合成一个 bundle，产出 dist/official-extras/<platform>/official-extras.<ext>
python scripts/build-bundle.py --platform linux-amd64 --out-dir dist --release-dir release-assets
python scripts/build-bundle.py --platform linux-amd64 --out-dir dist
python scripts/build-bundle.py --platform windows-amd64 --out-dir dist   # MinGW-w64 gcc
python scripts/build-bundle.py --platform darwin-arm64 --out-dir dist    # clang / Xcode CLT
# Alpine/musl 需在 Alpine 容器（build-base）内构建，平台键为 linux-musl-amd64/arm64

# 开发/按需单独构建某个适配器：dist/<id>/<platform>/<id>.<ext>
python scripts/build-adapters.py --platform linux-amd64 --out-dir dist --release-dir release-assets
python scripts/build-adapters.py --platform linux-arm64 --out-dir dist      # 需设置 CC=aarch64-linux-gnu-gcc
python scripts/build-adapters.py --platform windows-amd64 --out-dir dist    # 需 MinGW-w64 gcc
python scripts/build-adapters.py --platform darwin-arm64 --out-dir dist     # 需 clang / Xcode CLT
python scripts/build-adapters.py --platform linux-amd64 --include-template --out-dir dist   # 模板冒烟构建
python scripts/build-adapters.py --platform linux-amd64 --only telegram --out-dir dist
```

或在适配器目录内手动构建：

```sh
CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -ldflags "-s -w" \
  -o ../../dist/<id>/<platform>/<id>.<ext> .
```

| 平台 | 扩展名 | 工具链 |
| --- | --- | --- |
| `windows-amd64` | `.dll` | Go + MinGW-w64 gcc |
| `linux-amd64` | `.so` | Go + gcc |
| `linux-arm64` | `.so` | Go + `aarch64-linux-gnu-gcc`（交叉） |
| `linux-musl-amd64` / `linux-musl-arm64` | `.so` | Alpine 容器 + `build-base`（musl） |
| `darwin-amd64` / `darwin-arm64` | `.dylib` | Go + clang（需 macOS SDK） |

测试：`cd sdk && go test ./...`；`cd adapters/_template && CGO_ENABLED=0 go test ./...`。

## 索引与构建/发布流程

- **生成索引**：`python scripts/build-index.py [--output index.json] [--base-url TEMPLATE] [--release-dir DIR] [--include-unbuilt]`
  - 默认 `--base-url` 为 `https://github.com/wzaidev/wzai-official-extras/releases/download/v{version}/{id}-{platform}.{ext}`；
  - 不带占位符的 `--base-url` 视为 raw 目录基址，拼接 `<id>/<platform>/<filename>`；
  - 默认只包含至少有一个已构建产物的插件；`--include-unbuilt` 可输出空 `platforms` 的条目。
- **校验索引**：`python scripts/build-index.py --check`（校验 schema、元数据一致性、平台键、url/sha256/size；本地存在 `dist/` 时校验哈希与大小）。
- **CI**（`.github/workflows/ci.yml`）：校验 `index.json`、运行 SDK 测试、测试并构建各 Go 适配器（Linux c-shared + 模板冒烟构建）以及 Windows 无 cgo 测试。
- **发布**（`.github/workflows/release.yml`）：推送 `v*` tag 触发；7 平台矩阵并行构建 bundle：`linux-amd64`、`linux-arm64`、`linux-musl-amd64`、`linux-musl-arm64`（Alpine 容器 + QEMU 交叉）、`windows-amd64`（MSYS2 MinGW）、`darwin-arm64`、`darwin-amd64`（macOS clang，`lipo` 校验架构）；校验 tag 与所有 `plugin.json.version` 一致后生成扁平 bundle 资产与 `index.json` 并上传 GitHub Release。
- 详见 [`docs/index-format.md`](docs/index-format.md)。

## 插件市场索引源

wzai 插件市场状态保存在部署目录的 `data/plugin_market.json`，首次初始化会写入官方源（本仓库 `index.json`）。可在 WebUI `/control/market` 添加/删除索引源，或调用 API：

```http
POST /api/plugins/market/sources
Content-Type: application/json

{"url": "https://raw.githubusercontent.com/wzaidev/wzai-official-extras/main/index.json", "name": "wzai 官方外置适配器"}
```

索引格式（schema 1）与校验规则见 [`docs/index-format.md`](docs/index-format.md)；`platforms` 按 `windows-amd64`、`linux-amd64`、`linux-arm64`、`linux-musl-amd64`、`linux-musl-arm64`、`darwin-amd64`、`darwin-arm64` 提供 `url`/`sha256`/`size`，市场会在安装前校验平台、扩展名、大小与 SHA-256；Linux 上检测到 musl（Alpine 等）会自动选择 `linux-musl-*` 资产。

## 许可证

- 本仓库根目录及共享代码（`sdk/`、`scripts/`、`docs/`、模板）默认采用 **AGPL-3.0-or-later**（GNU Affero General Public License v3.0 or later），见根目录 [`LICENSE`](LICENSE)。
- **各插件独立许可证**：每个 `adapters/<id>/` 可以有自己的 `LICENSE` 文件，并在 `plugin.json` 的 `license` 字段与 `index.json` 中声明；以该目录的 `LICENSE` 为准。
  - `gooq` 适配器：**AGPL-3.0-only**。
  - 其余官方适配器：默认 **AGPL-3.0-or-later**，除非其目录内 `LICENSE` / `plugin.json.license` 另有声明（例如已采用其它许可证的适配器）。
- 第三方依赖保留其原始许可证；分发二进制时请同时遵守对应依赖的许可条款。
