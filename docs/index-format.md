# index.json 格式、索引脚本与发布流程

仓库根目录的 `index.json` 是官方外置插件的索引（schema 1）。它记录每个已发布插件的元数据与各平台原生库的下载地址、SHA-256 和字节大小。

## 1. Schema（schema 1）

```json
{
  "schema": 1,
  "generated_at": "2026-12-29T00:00:00Z",
  "repository": "https://github.com/wzaidev/wzai-official-extras",
  "plugins": [
    {
      "id": "telegram",
      "name": "Telegram Adapter",
      "description": "Telegram Bot API adapter ...",
      "version": "1.0.0",
      "kind": "adapter",
      "license": "AGPL-3.0-or-later",
      "permissions": ["network", "events", "send_message", "adapter"],
      "tags": ["adapter", "telegram", "bot-api", "chat"],
      "homepage": "https://github.com/wzaidev/wzai-official-extras/tree/main/adapters/telegram",
      "platforms": {
        "windows-amd64": {
          "url": "https://github.com/wzaidev/wzai-official-extras/releases/download/v1.0.0/telegram-windows-amd64.dll",
          "sha256": "64 位小写十六进制",
          "size": 7090176
        },
        "linux-amd64": {
          "url": "https://github.com/wzaidev/wzai-official-extras/releases/download/v1.0.0/telegram-linux-amd64.so",
          "sha256": "...",
          "size": 1234567
        }
      }
    }
  ]
}
```

### 顶层字段

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| `schema` | integer | 固定为 `1` |
| `generated_at` | string | 生成时间（RFC3339 UTC，`--generated-at` 可覆盖） |
| `repository` | string | 仓库 URL（`--repository` 可覆盖） |
| `plugins` | array | 插件条目，按 `id` 排序；仓库骨架阶段为空数组，不列出未实现的插件 |

### 插件条目字段

| 字段 | 类型 | 来源 / 说明 |
| --- | --- | --- |
| `id` | string | `plugin.json.id`，唯一；也是 `adapters.<id>` 与 `dist/<id>/` 的名字 |
| `name` | string | `plugin.json.name`（缺省为 `id`） |
| `description` | string | `plugin.json.description`（可为空串） |
| `version` | string | `plugin.json.version` |
| `kind` | string | `plugin.json.kind`（缺省 `"adapter"`） |
| `license` | string | `plugin.json.license`（缺省 `"AGPL-3.0-or-later"`） |
| `permissions` | string[] | 权限白名单内的小写名称 |
| `tags` | string[] | 标签 |
| `homepage` | string | `plugin.json.homepage`，缺省为 `<repository>/tree/main/adapters/<dir>` |
| `author` / `repo` / `events` | 可选 | 仅在 `plugin.json` 提供时输出 |
| `platforms` | object | 平台键 → `{url, sha256, size}`；只包含已构建的平台 |

平台键固定为：`windows-amd64`、`linux-amd64`、`linux-arm64`、`linux-musl-amd64`、`linux-musl-arm64`、`darwin-amd64`、`darwin-arm64`。发布资产默认是 all-in-one bundle（id `official-extras`，`kind: "bundle"`）；单个适配器元数据仍保留在 `adapters/<id>/plugin.json`。核心市场会校验 `kind` 为 `plugin`/`adapter`/`bundle`，Linux 上检测到 musl libc 时自动选择 `linux-musl-<arch>`。

### 约定产物路径

```
dist/<id>/<platform>/<id>.<ext>     # windows: .dll  linux: .so  darwin: .dylib
```

扁平发布资产（release 附件）命名：

```
<id>-<platform>.<ext>               # 例如 telegram-windows-amd64.dll
```

`scripts/build-index.py --release-dir <dir>` / `scripts/build-adapters.py --release-dir <dir>` 会按此命名复制。

## 2. `scripts/build-index.py`

纯 Python 3 标准库实现，无第三方依赖。

### 生成

```sh
# 默认：扫描 adapters/*/plugin.json 与 dist/<id>/<platform>/，写入 index.json
python scripts/build-index.py

# 指定输出与基础 URL
python scripts/build-index.py --output index.json \
  --base-url "https://github.com/wzaidev/wzai-official-extras/releases/download/v{version}/{id}-{platform}.{ext}" \
  --release-dir release-assets

# 输出到标准输出（不写文件）
python scripts/build-index.py --stdout

# 固定 generated_at 以便可复现
python scripts/build-index.py --generated-at 2026-12-29T00:00:00Z

# 列出尚未构建任何产物的适配器（platforms 为空对象）；默认会跳过并提示
python scripts/build-index.py --include-unbuilt
```

- 默认只包含至少在 `dist/<id>/<platform>/` 下有一个产物的插件，因此生成的索引不会列出没有下载地址的条目。
- `dist/<id>/<platform>/` 中优先使用 `<id>.<ext>`；如果该文件不存在且目录下恰好只有一个同扩展名文件，则使用该文件；多个候选会报错。
- 每个产物流式计算 SHA-256 与大小；空文件报错。
- 输出为 UTF-8、2 空格缩进、末尾换行，先写临时文件再原子替换。
- `plugin.json` 校验：`id` 必填且符合 `^[a-z0-9][a-z0-9._-]*$`，`version` 必填，`permissions` 只能使用白名单内的权限名（`events`、`send_message`、`log`、`config`、`service`、`adapter`、`terminal`、`network`、`filesystem`），重复 `id` 报错。
- 以 `_` 或 `.` 开头的目录（如 `_template`）自动跳过。

### `--base-url`

带 `{...}` 占位符时按模板展开：

| 占位符 | 值 |
| --- | --- |
| `{version}` | 插件 `plugin.json.version`（不含 `v` 前缀） |
| `{tag}` | `v` + version |
| `{id}` | 插件 id |
| `{platform}` | 平台键，如 `linux-amd64` |
| `{ext}` | 扩展名，不含点：`dll` / `so` / `dylib` |
| `{filename}` | 本地产物文件名 |

默认模板：

```
https://github.com/wzaidev/wzai-official-extras/releases/download/v{version}/{id}-{platform}.{ext}
```

不带占位符时视为基础目录，按 raw 目录布局拼接 `<base>/<id>/<platform>/<filename>`，例如：

```sh
python scripts/build-index.py --base-url https://raw.githubusercontent.com/wzaidev/wzai-official-extras/main/dist
```

### 校验

```sh
python scripts/build-index.py --check
```

`--check` 不写文件，出错时退出码非 0，检查：

1. JSON 合法、无重复键（同一对象内重复键也会报错）；`schema == 1`；`plugins` 为数组；`id` 唯一。
2. 每个条目的必填字段与类型；`permissions`/`tags` 无重复；权限名在白名单内。
3. 每个 `id` 都能在 `adapters/*/plugin.json` 找到对应插件，且 `name`/`description`/`version`/`kind`/`license`/`permissions`/`tags` 与 `plugin.json` 一致（`homepage` 在 `plugin.json` 显式提供时也必须一致；可选的 `author`/`repo`/`events` 同理）。因此修改 `plugin.json` 后必须重新生成索引。
4. 平台键合法；每个平台条目有 http(s) `url`、64 位小写十六进制 `sha256`、正整数 `size`。
5. 若本地 `dist/<id>/<platform>/` 存在产物，则其 SHA-256 与大小必须与索引一致；本地存在但索引未列出的产物给出 warning。
6. 尚未出现在索引中的适配器给出 warning（骨架阶段或尚未构建时不会失败）。

> 在 CI 中没有 `dist/` 时，`--check` 只校验结构、元数据一致性和格式；发布 job 中会下载全部平台的 `dist/` 后再运行生成/校验，确保哈希与大小正确。

## 3. 添加到 wzai 插件市场索引源

wzai 核心插件市场（WebUI `/control/market`）把索引源配置保存在部署目录的 `data/plugin_market.json`，首次启动默认包含官方源 `https://raw.githubusercontent.com/wzaidev/wzai-official-extras/main/index.json`。索引本身是 `schema: 1` 的 JSON（本仓库 [`index.json`](../index.json)），市场解析 `plugins[].id/name/description/version/kind/license/permissions/tags/homepage` 以及 `platforms.<platform>`（`url`、`sha256`、`size`）。

通过 WebUI 添加索引源，或调用 API（需要 `plugins` 权限 + root/admin）：

```http
POST /api/plugins/market/sources
{"url": "https://raw.githubusercontent.com/wzaidev/wzai-official-extras/main/index.json", "name": "wzai 官方外置适配器"}
```

其他相关 API：`GET /api/plugins/market/sources`、`DELETE /api/plugins/market/sources/{id}`、`GET /api/plugins/market/catalog?refresh=1`、`GET /api/plugins/market/installed`、`POST /api/plugins/market/install`、`POST /api/plugins/market/update`、`POST /api/plugins/market/uninstall`。

安装流程会按当前平台挑选 `platforms.<platform>`，强制校验 http/https URL、扩展名（`.dll`/`.so`/`.dylib`）、大小上限与 SHA-256，随后原子写入 `plugins_ext/<id><ext>`、记录到 `data/plugin_market.json` 并调用重载。声明了敏感权限（如 `network`）的插件需要 root/admin 在 `/control/plugins` 批准后才会启动。

固定版本源可使用 release 附件中的索引：`https://github.com/wzaidev/wzai-official-extras/releases/download/v1.0.0/index.json`。

## 4. 构建、发布与维护流程

### CI（`.github/workflows/ci.yml`）

- 触发：push 到 `main`、pull request、`workflow_dispatch`。
- `index`：`python scripts/build-index.py --check` 校验 `index.json`。
- `sdk`：`sdk/` 下 `go vet ./...` 与 `go test ./...`。
- `adapters`（ubuntu）：对 `adapters/*/` 中每个含 `go.mod` 与 `plugin.json` 的适配器运行 `go test ./...`，再用 `scripts/build-adapters.py --platform linux-amd64` 构建，并用 `build-index.py` 生成临时索引，确认产物可被索引；同时以 `--include-template` 冒烟构建 `_template` 并运行其测试。
- `adapters-windows`：`CGO_ENABLED=0 go test ./...`（协议逻辑的无 cgo 测试）。
- 所有官方适配器均提供 `plugin.json`、独立 `go.mod` 与单元测试，会被 CI 自动纳入测试、构建与索引校验。

### 发布（`.github/workflows/release.yml`）

- 触发：推送 tag `v*`（例如 `v1.0.0`）。
- 构建矩阵：`linux-amd64`（ubuntu-latest + gcc）、`linux-arm64`（ubuntu-latest + `aarch64-linux-gnu-gcc` 交叉编译）、`windows-amd64`（windows-latest + MSYS2 MinGW-w64 gcc）。
- macOS 构建默认以注释形式保留：Go c-shared 需要匹配的 macOS SDK 与 clang；可在 `macos-14`（arm64）上启用 `darwin-arm64` 原生构建，`darwin-amd64` 需要带 x86_64 SDK 的交叉/Intel runner，验证后再取消注释。
- 发布 job 会：
  1. 校验 tag 版本与各适配器 `plugin.json.version` 一致（单版本发布约定，使默认 URL 模板 `v{version}` 与 release tag 一致）；
  2. 下载各平台 `dist/` 并合并；
  3. 运行 `build-index.py --release-dir release-assets --base-url "https://github.com/<repo>/releases/download/<tag>/{id}-{platform}.{ext}"` 生成扁平资产和该版本的 `index.json`；
  4. 用 `gh release create/upload` 上传 release 资产（包括 `index.json`）。
- 仓库根 `index.json` 在骨架阶段为空；维护者在发布后（或合并适配器并本地构建全部平台后）运行：

```sh
python scripts/build-index.py --output index.json
# 或从 release 下载 dist 布局的产物后重新生成
git add index.json
```

并提交到 `main`。本地没有全部平台构建环境时，可先下载 release 中对应平台的产物或使用 `--base-url` 指向 release 目录生成索引。

### 本地完整校验

```sh
python scripts/build-index.py --check
cd sdk && go test ./...
cd ../adapters/_template && CGO_ENABLED=0 go test ./...
cd ../.. && python scripts/build-adapters.py --platform linux-amd64 --include-template --out-dir /tmp/wzai-dist
```
