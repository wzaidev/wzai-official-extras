# yenai（wzai 外置插件）

独立外置原生插件（Go c-shared `.dll` / `.so` / `.dylib`），把 [Yenai-Plugin v2](https://gitee.com/yeyang52/yenai-plugin.git)（v2.1.1，作者 yeyang，GPL-3.0）的**状态面板、监控页、`#原图`、助手（assistant）与群助手/群管（groupAdmin）**移植到 wzai。

> 许可：本目录是 Yenai-Plugin v2 的独立移植/衍生作品，沿用 **GPL-3.0**（见 [`LICENSE`](LICENSE)，复制自上游仓库）。wzai 核心仓库不包含本目录代码，也不受其许可影响；对外分发本插件动态库时请遵守 GPL-3.0 并提供对应源码。
>
> 资源文件（`resources/state/**`、`resources/common/**`）复制自 Yenai-Plugin v2 的 `resources/state` 与 `resources/common`，版权归上游作者所有，按 GPL-3.0 使用并保留本说明。

## 功能

当前版本实现：

- **状态面板**：`#状态` / `#椰奶状态` / `#状态pro` / `#状态debug` / `#状态prodebug`（`pro` 与 `debug` 可任意组合）
- **监控页**：`#椰奶监控`（CPU / RAM / Network / DiskIO 历史曲线）
- **原图**：`#原图`（返回最近一次状态面板使用的背景原图）
- **助手（assistant）**：主人账号/群头像昵称签名状态/群名片群名/群列表好友列表/撤回/直链/face/OCR/头像/日志等级/发私聊群聊/黑白名单/QQ 空间不支持提示等，含图片与发消息交互等待
- **群管（groupAdmin）**：禁言解禁/全体禁言/踢人踢黑/管理/头衔/禁言列表/清人/活跃排行/入群记录/通知/定时任务/违禁词/入群验证/投票/白名单自动解禁/群公告/私聊群管等，含完整本地状态机与共享黑白名单
- 配置在 `external.yenai.config` 中同时包含状态面板与助手/群管配置（也兼容嵌套在 `groupAdmin` 下），详见下文。

`internal/ykit` 是共享宿主桥，`internal/assistant`、`internal/groupadmin`、`internal/ycommon` 与 `internal/state` 都通过它接入协议入口与事件分发（见 [`internal/ykit/README.md`](internal/ykit/README.md)）。

### 状态面板

完整转换自 `resources/state/index.html`（EJS → Go `html/template`），保留原 `resources/common/layout/default.html` 的结构与全部板块 / class / id / CSS 效果：

- **Bot 卡片**：头像（默认内嵌头像或 `avatar_downloader` 下载）、在线状态图标（`11.png` / `31.png`）、昵称、协议版本（`wzai`）、平台（adapter）、Bot 运行时长、联系人统计（好友 / 群组 / 群员）、消息统计（发 / 收 / 图片）
- **系统信息**：系统 / 发行版、主机名、运行时长与启动时间、插件数与适配器数（来自 `host.runtimeInfo`）
- **硬件资源**：`CPU` / `RAM` / `SWAP` / `GPU` / `Go`（配置写 `Go` 或 `Node` 都显示为 Go 运行时槽位）；圆环 `Circle()` 公式与颜色阈值（`>=90%` high、`>=80%` medium、否则轮换 `low` 配色）完全照搬
- **磁盘使用 + Disk IO**：分区使用率圆环（`perimeter = 3.14 * 54`，`>=90` high / `>=70` medium / low 轮换）、已用 / 未用 / 文件系统；`/` 显示为 `/ (根目录)`；去重；Disk IO 读写速率与总计，空闲时按 `hide_idle_disk_io` 隐藏
- **网络状态 + 流量趋势 ECharts 图 + 网站测试**：上传 / 下载速度（`{size, suffix}` + `/s`）、累计上传 / 下载量、流量趋势图（`chartData`）、网站延迟测试（颜色阈值完全照搬 `Network.js`：延迟 `>2000ms` 红、`>500ms` 橙、否则绿；状态码 `5xx` 紫、`4xx` 红、`3xx` 橙、`2xx` 绿、`1xx` 蓝；失败显示 `Timeout` / `Econnreset` / `Error`，缓存 15s）
- **Redis 区块**：仅当 `show_redis_info` 开启且配置 `redis_addr` 可连接时渲染（无 Redis 时模板不渲染该块，保留完整分支）；内置极简 RESP 客户端读取 `INFO` 与 `CONFIG GET maxmemory`，支持 Keyspace 表
- **进程信息 + 进程列表**：全部 / 运行中 / 阻塞 / 休眠 / 未知统计；Top N（`cpu` / `mem` / `cpu_mem` 含分隔线）与指定进程列表（合并同名进程、`(N)` 子进程编号）
- **FastFetch / 系统信息区块**：不依赖 `fastfetch` 命令，用 Go 采集生成同结构行（操作系统、内核、主机名、处理器、内存、磁盘、终端、插件 / 适配器、Go 运行时、运行时长），含彩色图标样式
- **版权 footer**：含 `Ported from Yenai-Plugin v2.1.1 for wzai`

### 资源内联与截图

- `host.screenshot` 使用 data URL HTML，无法访问相对路径，因此渲染时把 **CSS、@font-face 字体、全部图标、背景图、ECharts 与页面 JS** 全部内联：
  - 图标 / 头像 / 背景 → `data:image/...;base64,...`
  - CSS 中 `url(...)`、`@font-face` → data URI
  - `echarts.min.js`、`style.js`、`chart.js` 直接内联为 `<script>`
- 背景图：`style.backdrop` 远程 URL 由 Go HTTP 客户端 5s 超时拉取，失败 / 为空 / `false` 时回退到 `style.backdrop_default`（`random` 随机内嵌 `resources/state/img/bg/*.jpg`，或指定文件名），内嵌预览会缩放到 1200px JPEG 以控制体积；远程结果缓存 2 分钟。原始字节保留给 `#原图`。
- 宿主 JSON-RPC 单次 payload 上限为 **8 MiB**（`wzai/pluginabi.MaxPayloadBytes`）。`jnt.ttf` 在内联时即时转换为 WOFF（zlib 压缩每个表）；FZB / NZBZ 使用自带 `.woff`；约 2.3MB 的 MapleMono Nerd Font 不内嵌（同名字体仅 `local()` 引用），FastFetch 图标使用主字体可显示的几何符号。完整状态页 HTML 含真实背景时约 **6.5–6.8MB**，截图请求 payload < 8 MiB（测试中有断言）。
- 截图参数：状态页 `width=1050`（5 张硬件卡时 1120，对应 `style.js` 的 750/800px × 1.4 缩放）、`height=800`、`full_page=true`、`type=jpeg`、`quality=90`、`wait_until=load`、`timeout_seconds=30`；监控页 `width=840`。脚本在解析期同步初始化 ECharts SVG，`load` 事件即可完成渲染。
- 同会话防抖：同一会话的状态 / 监控渲染进行中会跳过重复触发（`interval` 等价行为）；不同会话允许并发（`host.screenshot` 由宿主排队）。
- 截图失败 / 超时 / 返回数据无效时，通过 `host.reply` 回复**文本摘要**（Bot 状态、系统、硬件、磁盘、网络、进程 Top、Redis）并写 `host.log` error；状态页渲染出错同样走文本回退。
- `#状态debug` 先额外回复采集耗时报告（格式照搬 `Debug.js`）：采集总耗时、各模块耗时（降序）、进程 CPU 用户 / 系统用时、进程 RSS 及变化，再发送状态图。

### `#原图`

- 每次成功发送状态图时，在内存缓存其背景原图（TTL 2 小时，最多 48 条键），按以下键记录：
  - 触发命令事件的 `message_id`
  - `host.reply` 返回的机器人消息 `message_id`
  - 当前会话（`adapter:bot:group:gid` / `adapter:bot:private:uid`）最近一次
- `#原图` 优先按 `quote_id` 查找（引用机器人状态图或触发命令消息均可）；无引用时取当前会话最近一次背景；找不到（或引用了未知消息）回复 `未找到原图`。

## 助手（assistant）命令

权限语义与原 `common.checkPermission` 对齐：`master` 来自宿主 `owners` / `admins`（`host.getConfig` / `host.runtimeInfo`，首次异步缓存 5 分钟，取不到时主人命令默认拒绝并回复 `❎ 该命令仅限主人可用`）；`owner` = 群主；`admin` = 群主/管理员；`all` = 任何人。Bot 自身需要的 `admin`/`owner` 角色通过 `get_group_member_info` 查询并缓存，查不到时允许尝试 API，由 API 失败给出明确错误。

| 命令 | 权限/角色 | 行为与 API |
| --- | --- | --- |
| `#改头像` / `#换头像` | master | 当前/引用图片或交互等待下一条图片（`取消` 取消）；`set_qq_avatar` |
| `#改昵称` / `#换昵称` | master | `set_qq_profile` |
| `#改签名` | master | `set_self_longnick` |
| `#改状态 <我在线上/离开/隐身/忙碌/Q我吧/请勿打扰>` | master | `set_online_status`（31/41/50/60/70/11 映射同上游） |
| `#改性别 <男/女/无>` | master | `set_qq_profile` |
| `#退群 <群号>` | master | 校验群列表；当前群先提示；`set_group_leave` |
| `#删好友 <QQ>` | master | 校验好友列表；`delete_friend` |
| `#改群名片` | 群内管理/master；私聊 master + `<群号> <名片>` | at 指定人（否则 Bot 自己）；`set_group_card` |
| `#改群头像` / `#换群头像` | 群内管理+Bot管理员；私聊 master + `<群号>` | 图片/引用/交互等待；`set_group_avatar` |
| `#改群昵称` / `#改群名称` | 群主/管理员 + Bot管理员；私聊 master + `<群号> <新名>` | `set_group_name` |
| `#群列表` / `#获取群列表`、`#好友列表` / `#获取好友列表` | master | `get_group_list` / `get_friend_list`，文本列出序号/名称/ID 与使用提示 |
| `#开启戳一戳` / `#关闭戳一戳` | master | 保存本插件内存开关（`pokeEnabled`）并回复成功 |
| `#撤回` / `#撤回`（`#?撤回`） | 引用消息；群内按 `recallMsgPer.bot` / `member`，私聊仅 Bot 消息 | `get_msg` + `delete_msg`，失败回复原提示文案 |
| `#开启好友添加` / `#关闭好友添加`、`#更改好友申请方式[0123]` | master | OneBot 无标准接口，回复当前适配器不支持（保留参数提示） |
| `#设置机型 <型号>` | master | 依次尝试 `_set_model_show` / `set_model_show`，失败 `❎ 设置失败` |
| `#获取直链` / `#取直链` | all | 解析当前/引用消息 `image`/`file` 段 URL、`attachment` 数据；本地 base64 可返回 data URL 或提示本地图片；文件可尝试 `get_group_file_url`/`get_file` |
| `#取face` | all | 遍历 face 段回复 id/描述；无 face 回复 `❎ 表情参数不可为空` |
| `#ocr` / `#提取文字` / `#取文字` | all | 当前/引用图片或交互等待；`ocr_image`，兼容 `data[].text` 与 `wordslist` 返回 |
| `#查看头像` / `#取头像` / `#群头像` / `#查看群头像` | all | 构造 `q1.qlogo.cn` / `p.qlogo.cn` 头像 URL，`取` 返回文本 URL，其余返回图片 URL segment；支持 at/QQ/当前群 |
| `#设置日志等级 <level>` | master | 保存本插件本地日志级别（宿主日志等级不支持动态修改），回复成功/已是该级别 |
| `#发私聊 <QQ> <内容>` / `#<botid> 发私聊 ...`（也兼容 `发好友`） | master | 校验好友列表；`host.send` 到 private，多段消息保留，无内容进入交互等待（`#取消` 取消）；成功 `✅ <qq> 私聊消息已送达` |
| `#发群聊 <群号> <内容>` | master | 校验群列表；`host.send` 到 group，多段消息保留，无内容交互等待 |
| `#发群列表 <序号列表> <内容>` | master | `get_group_list` 序号映射；>3 群拒绝；多群间隔 5 秒逐群发送并报告结果；无内容交互等待 |
| `#拉黑 <QQ/at>`、`#拉白`、`#拉黑群`/`#拉黑群聊`/`#拉白群`、`#拉黑用户` 及 `#取消/删除/移除拉黑|拉白...` | master | 写入共享 `yenai.moderation` 名单（内存，初始来自配置），回复原成功/重复/取消文案 |
| `#获取说说列表`、`#删说说`、`#发说说` | master | 依赖 QQ 空间内部协议，匹配后回复 `❎ 当前适配器不支持 QQ 空间操作` |

被动事件（`assistant` 与 `groupadmin` 均注册，命中即处理并 `handled=true`，未命中不吞事件）：

- `request.group.add` 黑名单用户自动拒绝：`set_group_add_request approve=false`
- `notice.group.increase` 黑名单用户自动踢出：`set_group_kick` + 群提示
- `notice.group.ban` 白名单+`noBan` 开启且操作者非主人、Bot 为管理/群主：`set_group_ban duration=0` + 群提示
- 交互等待（头像/群头像/直链/OCR/发消息补全）仅捕获同一会话同一用户的下一条匹配消息或 `取消`/`#取消`；普通消息与 `#` 命令不会被误吞

## 群管（groupAdmin）命令

中文数字（零一二两三四五六七八九十百千万亿/壹贰，支持阿拉伯数字混写）、时间单位（毫秒/秒/S/分/分钟/M/时/小时/H/天/日/D/周/W/月/年/Y 等）统一由 `ycommon` 解析。

### 基础群管

| 命令 | 权限/角色 | 说明 |
| --- | --- | --- |
| `#禁言 [@/QQ] [数量][时间单位]` | 发送者管理/master，Bot 管理员 | 支持多个 at 逐个禁言；省略时间默认 300 秒；`set_group_ban`；目标主人/群主/管理/白名单校验，中文数字转换 |
| `#解禁 [@/QQ]` | 管理/master，Bot 管理员 | `set_group_ban duration=0` |
| `#全体禁言` / `#全员禁言` / `#全体解禁` / `#全员解禁` | 管理/master，Bot 管理员 | `set_group_whole_ban` |
| `#踢 [@/QQ/多@]`、`#踢黑 ...` | 管理/master，Bot 管理员；踢黑仅 master | `set_group_kick`（踢黑 `reject_add_request=true` 并加入共享黑名单 `blackQQ`） |
| `#设置管理 [@/QQ]` / `#取消管理 [@/QQ]` | master 或群主，Bot 需群主 | `set_group_admin` |
| `#修改头衔` / `#设置头衔 @人 <文本>` | master 或群主，Bot 需群主 | `set_group_special_title` |
| `#申请头衔 <文本>` / `#我要头衔 <文本>` | all，Bot 需群主 | 设置本人头衔；非主人检查头衔屏蔽词（精确/模糊模式） |
| `#禁言列表` / `#获取禁言列表` / `#查看禁言列表` | all | `get_group_member_list` 过滤 `shut_up_timestamp`/`shutup_time`/`shutdown_time`；失败尝试 `get_group_ban_list`，否则明确不支持/空列表 |
| `#解除全部禁言` | 管理/master，Bot 管理员 | 查禁言成员并逐个 `set_group_ban duration=0` |
| `#查看从未发言的人 [第N页]` / `#清理从未发言的人` | 查看所有；清理管理（Bot 需管理员） | 基于 `join_time == last_sent_time` 或本地观测；清理需 `#确认清理`（`#取消` 取消） |
| `#不活跃排行榜 [N]` / `#潜水排行榜 [N]` | all | 基于本地观测消息计数（无本地数据时回退成员 `last_sent_time`）排序输出 |
| `#最近入群情况 [N]` / `#最近入群记录 [N]` | all | `get_group_member_list` 按 `join_time` 倒序 |
| `#查看 N个时间单位没发言的人 [第N页]` / `#清理 ...` | 查看所有；清理管理（Bot 需管理员） | 按成员 `last_sent_time`/本地活跃时间过滤与分页；清理需 `#确认清理` 确认 |
| `#发通知 <内容>` | 管理/master，Bot 管理员 | 发送 `@all` + 内容（保留多段消息） |
| `#定时禁言 HH:MM` / `#定时解禁 HH:MM`（或 5/6 段 cron） | 管理/master，Bot 管理员 | 本地定时任务，到点执行 `set_group_whole_ban`；`#定时禁言任务` 列出、`#取消定时禁言|解禁` 取消本群任务；重复设置拒绝 |
| `#开启加群通知` / `#关闭加群通知` | 管理/master，Bot 管理员 | 更新本地 `groupAddNotice.openGroup` 状态并回复 |
| `#加精` / `#设精` / `#移精` | 管理/master，Bot 管理员 | 引用消息；尝试 `set_essence_msg`/`set_group_essence` 或 `delete_essence_msg`/`remove_essence_msg`/`delete_group_essence`，不支持时明确提示 |
| `#我要自闭 [数量][时间]` / `#我要禅定 ...` | all | Bot 为管理/群主且发起者非群主/master 时禁言发起者（默认 5 分）；否则回复 `别自闭啦~~` |

### 违禁词（本地完整状态）

按群存储在内存，支持模式 `精确`/`模糊`/`正则`，处罚 `踢`/`禁`/`撤`/`踢撤`/`禁撤`/`踢黑`（踢黑会加入共享黑名单），添加人/时间/禁言时长/头衔屏蔽词：

- `#新增[模糊|精确|正则][踢|禁|撤|踢撤|禁撤|踢黑]违禁词<词>`、`#删除违禁词 <词>`、`#查看违禁词 <词>`、`#违禁词列表 [原始|raw]`、`#设置违禁词禁言时间 <秒>`、`#违禁词帮助`
- `#增加头衔屏蔽词 <词,词>`、`#减少头衔屏蔽词 <...>`、`#查看头衔屏蔽词`、`#切换头衔屏蔽词匹配`
- 被动监听群消息：跳过 master/群主/管理员/白名单 `whiteQQ`/机器人自身；命中后执行对应处罚并回复屏蔽后的违规提示（`撤`/`*撤` 撤回原消息；提示 30 秒后尝试撤回；`踢黑` 加入黑名单并踢出）

### 入群验证（本地状态机）

配置字段 `groupVerify.{openGroup, SuccessMsgs, mode, times, remindAtLastMinute, time, range{min,max}, DelayTime}`，`SuccessMsgs` 可按群号覆盖，`0` 为默认。命令：

- `#开启验证` / `#关闭验证`（管理，Bot 管理员）
- `#重新验证 [@/QQ]`、`#重新验证从未发言的人`（管理，Bot 管理员）
- `#绕过验证 [@/QQ]`（管理，Bot 管理员）
- `#切换验证模式`（master，精确/模糊切换）
- `#设置验证超时时间 <秒>`（master，建议 >=60 秒）

流程：`notice.group.increase` 延迟 `DelayTime` 秒后发送欢迎+随机加减算术题；答错撤回用户消息并提示剩余次数，次数耗尽踢出；超时踢出，`time >= 120` 且开启提醒时最后一分钟 @ 提醒；`SuccessMsgs` 按群/默认发送；主动退群取消会话；`#重新验证`/`#绕过验证` 支持 at/QQ；进程 shutdown 清理全部定时器。

### 投票（本地完整状态）

配置默认 `VoteBan=true`、`VoteKick=false`、`outTime=180`、`minNum=4`、`BanTime=3600`、`veto=true`、`voteAdmin=false`（均可在 `external.yenai.config` / `groupAdmin` 下覆盖）。

- `#发起投票禁言 [@/QQ]` / `#投票禁言 ...`、`#发起投票踢人 ...`（Bot 需管理员；目标主人/群主/管理员校验，`voteAdmin` 控制管理员投票）
- `#支持投票 <QQ>` / `#反对投票 <QQ>`（重复、自身、主人校验；`veto` 开启时管理员/群主可一票否决并立即执行/取消；发起人默认 1 票支持）
- `#启用投票禁言` / `#禁用投票禁言` / `#启用投票踢人` / `#禁用投票踢人`（master）
- `#投票设置超时时间|最低票数|禁言时间 <数字>`（master，兼容中文数字；无参数/0 显示帮助）

投票超时自动结算并调用 `set_group_ban` / `set_group_kick`，发送结果；剩余 60 秒时提醒（`outTime > 60`）；状态与定时器在关闭时清理。

### 黑白名单 / 白名单自动解禁

- `#群管加白 <@/QQ>`、`#群管删白 ...`、`#群管加黑 ...`、`#群管删黑 ...`（master），操作共享 `yenai.moderation` 的 `whiteQQ`/`blackQQ`
- `#开启白名单自动解禁` / `#关闭白名单自动解禁`（master）控制 `noBan`
- 被动事件：黑名单用户群消息/入群 / 加群申请自动踢出或拒绝；白名单成员被禁言时按 `noBan` 自动 `set_group_ban duration=0`（操作者为 master/机器人自身时不处理）
- 共享 store 初始值来自配置 `whiteQQ/blackQQ/whiteGroup/blackGroup`（支持 snake/camel 与嵌套 `groupAdmin`）；运行时增删为内存状态，重启后重置

### 私聊群管（master）

- `#禁言 <群号> <QQ> [数量][时间]`、`#解禁 <群号> <QQ>`、`#全体禁言<群号>` / `#全体解禁<群号>`、`#踢 <群号> <QQ>`
- 需 master 且 Bot 在目标群具备管理员/群主权限；目标群主/管理员/白名单同样校验

### 其他 / 扩展命令（依赖适配器扩展，失败时明确提示）

- `#谁是龙王` / `#哪个吊毛是龙王` 等：尝试 `get_group_honor_info`，不支持时提示；`#查看发言榜`/`#发言排行`：尝试 `get_group_honor_info`，否则提示使用 `#不活跃排行榜`
- `#群星级`、`#群数据 [7天]`：尝试 `get_group_info` 可得字段，否则明确提示依赖 QQ 内部接口；`#今日打卡`：明确不支持
- `#发群公告 <内容>`、`#删群公告<序号>`、`#查群公告`：依次尝试 `send_group_notice`/`_send_group_notice`、`delete_group_notice`/`_delete_group_notice`、`get_group_notice`/`_get_group_notice`，失败明确不支持
- 幸运字符 4 条命令（`#字符列表`/`#查幸运字符`、`#抽幸运字符`、`#替换幸运字符<id>`、`#开启/关闭幸运字符`）：权限校验后回复 `当前适配器不支持幸运字符功能`

## 命令与触发规则

| 命令 | 匹配 | 说明 |
| --- | --- | --- |
| `#状态` / `状态` | `^#?(椰奶)?状态(pro|debug)*$` | 纯 `#状态` 受 `default_state` 控制（默认 `true` 可用）；含 `椰奶` 时始终可用 |
| `#椰奶状态` | 同上 | 始终可用 |
| `#状态pro` / `#椰奶状态pro` | 同上 | `no_pro: true` 时**不处理**（返回 `handled:false`）；`pro` 额外显示仅 pro 的栏目（网站测试 / 进程 / FastFetch / Redis 的 `pro` 模式） |
| `#状态debug` / `#状态prodebug` | 同上 | 额外回复采集耗时与内存变化文本 |
| `#椰奶监控` | `^#?椰奶监控$` | 生成监控页截图 |
| `#原图` | `^#?原图$` | 返回最近一次状态图背景原图，未找到回复 `未找到原图` |

- 文本会 `TrimSpace` 后匹配（`#状态 debug` 这种带空格的不匹配，与原正则一致）。
- 任何匹配的 Yenai 命令 `event.dispatch` 立即返回 `{"result":{"handled":true}}`，实际采集 / 截图 / 回复在后台 goroutine 中通过 `plugin.poll` 的异步 `HostClient` 完成，不阻塞宿主事件总线。
- 未匹配返回 `{"result":{"handled":false}}`，事件继续传播给后续插件（例如内置 human）。
- 收到的消息事件会进入统计（总收到 / 发送成功 / 截图 / 命中用户与群 / 观测到的联系人与群成员），用于状态面板的 Bot 卡片。

## 配置

配置位于 `wzai.yaml` 的 `external.yenai.config`（JSON map）。键名同时接受 `snake_case` 与 `camelCase`（如 `default_state` / `defaultState`、`ps_test_sites` / `psTestSites`、`show_max` / `showMax`），也接受嵌套在 `state: {...}` 下。

插件在 `plugin.setup` 后通过 `host.getPluginConfig` 异步加载配置（若 `setup` payload 直接带了配置也会立即应用），之后每 60 秒刷新一次；配置变更实时生效（`monitor` 的间隔 / 网卡 / 开关会重启或停止采样器）。

默认值已调整为“面板默认显示全部板块”：

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `default_state` | `true` | 是否响应纯 `#状态`（上游默认 `false`；设 `false` 后请用 `#椰奶状态`） |
| `no_pro` | `false` | 禁用所有 `pro` 命令 |
| `avatar_downloader` | `false` | `true` 时对纯数字 QQ 号 Bot 用 `https://q1.qlogo.cn/g?b=qq&s=0&nk=<id>` 下载头像（缓存 1h） |
| `ps_test_sites.show` | `"true"` | `true` / `false` / `"pro"` |
| `ps_test_sites.list` | Baidu、Google | 每项 `{name, url, use_proxy}`；显式空数组则不显示 |
| `ps_test_sites.timeout` | `5000` | 单站超时（毫秒） |
| `ps_test_sites.concur_num` | `5` | 并发数 |
| `monitor.open` | `true` | 开启后台采样（启动后立即采一次，此后按间隔采样；请求时样本过期也会补采） |
| `monitor.get_data_interval` | `60000` | 采样间隔（毫秒，最小 500） |
| `monitor.save_data_number` | `60` | 历史点数量上限 |
| `monitor.network_interface` | `""` | 指定网卡名；留空聚合所有非回环网卡；找不到时回退默认并写 debug 日志 |
| `monitor.open_redis_save_data` | `false` | 仅保留配置兼容（历史曲线不写 Redis） |
| `system_resources` | `["CPU","RAM","SWAP","GPU"]` | 可选 `CPU`、`RAM`、`SWAP`、`GPU`、`Go`、`Node`（`Node` 显示为 `Go` 槽） |
| `process_load.show` | `"true"` | `true` / `false` / `"pro"` |
| `process_load.show_cmd` | `false` | 列表 / 合并显示命令行；用于按命令匹配 |
| `process_load.show_max.show` | `true` | 显示 Top 进程 |
| `process_load.show_max.show_num` | `6` | 显示数量 |
| `process_load.show_max.order` | `"mem"` | `cpu` / `mem` / `cpu_mem` |
| `process_load.list` | `["node","redis-server","chromium", <shell>, <当前进程>]` | 指定进程（同名合并，加 `(N)` 后缀） |
| `process_load.filter_list` | `["System Idle Process"]` | 精确过滤的进程名（不计入统计与列表） |
| `charts_cfg.show` | `"true"` | 状态页流量趋势图：`true` / `false` / `"pro"` |
| `charts_cfg.color` | `["#2ec7c9","#b6a2de"]` | 图表调色盘 |
| `style.start_column` | `true` | 允许 `style.js` 的超高页面多列布局 |
| `style.backdrop` | `""` | 远程背景图 URL；`""` / `false` 直接使用默认背景。上游示例为 `https://t.alcy.cc/mp`（离线环境可能等待 5s 超时后回退） |
| `style.backdrop_default` | `"random"` | 回退背景：`random` 或 `resources/state/img/bg/` 下的文件名（如 `1.jpg`） |
| `style.progress_bar_color` | high `#d73403` / medium `#ffa500` / low `["#84A0DF","#2EC272","#8070F9"]` | `low` 可为字符串或数组 |
| `style.redis_info_val_color` | `"#485ab6"` | 兼容原样式配置 |
| `show_fast_fetch` | `"true"` | `true` / `false` / `"pro"` / `"default"`（Windows 非 pro 隐藏） |
| `show_redis_info` | `"false"` | `true` / `false` / `"pro"`；开启后仍需配置 `redis_addr` |
| `redis_addr` | `""` | Redis 地址如 `127.0.0.1:6379`；也接受 `redis.addr` |
| `hide_idle_disk_io` | `true` | 读写速率均为 0 时隐藏 Disk IO 区块 |
| `closed_chart` | `false` | 关闭图表（兼容项） |

### 助手 / 群管配置

助手与群管配置与状态面板共用 `external.yenai.config`，键名兼容 `camelCase` / `snake_case` / `kebab-case`，既可写在顶层（与 `groupAdmin.yaml` 一致），也可嵌套在 `groupAdmin: {...}` 下。`plugin.setup` payload 传入任意 JSON 对象（或 `{"config":{...}}`）会立即应用；之后通过 `host.getPluginConfig` 每 60 秒刷新。**模块运行时修改的开关/列表保存在进程内存覆盖层中，重启后重置为配置文件值**；黑白名单、活跃统计、违禁词、投票、验证会话、定时任务均无持久化。

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `whiteQQ` / `blackQQ` | `[]` | 白名单/黑名单 QQ（助手 blockOne 与群管共享 `yenai.moderation`） |
| `whiteGroup` / `blackGroup` | `[]` | 白/黑名单群（支持查询与增删） |
| `noBan` | `false` | 白名单成员被禁言自动解禁 |
| `VoteBan` / `VoteKick` | `true` / `false` | 投票禁言 / 投票踢人开关 |
| `outTime` / `minNum` / `BanTime` | `180` / `4` / `3600` | 投票超时、最低成功票数、禁言时长（秒） |
| `veto` / `voteAdmin` | `true` / `false` | 管理员一票否决 / 允许投票管理员（Bot 为群主时） |
| `groupVerify.openGroup` | `[]` | 开启入群验证的群号 |
| `groupVerify.SuccessMsgs` | `{"0":"✅ 验证成功，欢迎入群"}` | 按群号的成功提示，`"0"` 为默认 |
| `groupVerify.mode` | `"精确"` | 精确 / 模糊 |
| `groupVerify.times` | `7` | 最多答题次数 |
| `groupVerify.time` | `300` | 验证超时（秒） |
| `groupVerify.range.min` / `.max` | `10` / `100` | 算术题数字范围 |
| `groupVerify.remindAtLastMinute` | `true` | 最后一分钟提醒（`time >= 120` 时生效） |
| `groupVerify.DelayTime` | `2` | 入群通知后延迟发送验证（秒） |
| `groupAddNotice.openGroup` / `.msg` | `[]` / `""` | 开启加群通知的群与提示 |
| `recallMsgPer.bot` / `.member` | `"all"` / `"admin"` | 撤回 Bot 消息 / 群员消息所需权限（all/admin/owner/master） |
| `pokeEnabled` / `logLevel` | `false` / `""` | 助手戳一戳开关 / 插件本地日志等级（命令修改） |

`wzai.yaml` 示例：

```yaml
external:
  yenai:
    enabled: true
    config:
      default_state: true
      no_pro: false
      ps_test_sites:
        show: true
        timeout: 5000
        concur_num: 5
        list:
          - { name: Baidu, url: https://baidu.com, use_proxy: false }
          - { name: Google, url: https://google.com, use_proxy: true }
      monitor:
        open: true
        get_data_interval: 60000
        save_data_number: 60
        network_interface: ""
      system_resources: [CPU, RAM, SWAP, GPU, Go]
      process_load:
        show: true
        show_cmd: false
        show_max:
          show: true
          show_num: 6
          order: mem
        list: [node, redis-server, chromium]
        filter_list: ["System Idle Process"]
      charts_cfg:
        show: true
        color: ["#2ec7c9", "#b6a2de"]
      style:
        backdrop: ""
        backdrop_default: random
        progress_bar_color:
          high: "#d73403"
          medium: "#ffa500"
          low: ["#84A0DF", "#2EC272", "#8070F9"]
        redis_info_val_color: "#485ab6"
        start_column: true
      show_fast_fetch: true
      show_redis_info: false
      redis_addr: ""
      hide_idle_disk_io: true
      # 助手 / 群管（也可整体嵌套在 groupAdmin: {...} 下）
      whiteQQ: []
      blackQQ: []
      whiteGroup: []
      blackGroup: []
      noBan: false
      VoteBan: true
      VoteKick: false
      outTime: 180
      minNum: 4
      BanTime: 3600
      veto: true
      voteAdmin: false
      groupVerify:
        openGroup: []
        SuccessMsgs:
          "254974507": "✅ 验证成功，欢迎入群！"
          "0": "✅ 验证成功，欢迎入群"
        mode: 精确
        times: 7
        remindAtLastMinute: true
        time: 300
        range: { min: 10, max: 100 }
        DelayTime: 2
      groupAddNotice:
        openGroup: []
        msg: 有一个加群通知，管理员快去看看吧~
      recallMsgPer:
        bot: all
        member: admin
```

## 权限

`plugin.register` 声明（与 `plugin.json` 一致）：

```json
{"name":"yenai","kind":"plugin","version":"1.0.0",
 "description":"Yenai assistant, group admin and status panel (ported from yenai-plugin v2)",
 "priority":-1000,
 "permissions":["events","send_message","log","service","network","filesystem"]}
```

- `events` / `send_message` / `log` / `service`：基础权限，用于事件分发、`host.reply`、`host.log`、`host.getService`、`host.screenshot`、`host.api`、`host.runtimeInfo`。
- `network`、`filesystem` 是**敏感权限**，需管理员在 wzai WebUI（或 `data/plugin_permissions.json`）中批准后插件才会加载 / 允许相关宿主能力。`network` 用于远程背景图、网站测试与可选头像下载（这些请求由插件内 Go HTTP 客户端直接发起）；`filesystem` 为后续扩展预留，当前状态面板/助手/群管模块不直接读写磁盘文件（名单、违禁词、验证、投票等为内存状态）。
- `priority: -1000` 使插件先于内置 human（priority 90）处理事件；命中命令或需要处理的被动事件时返回 `handled:true` 终止后续传播。只观察统计（活跃度）的被动监听使用 `claim=false`，不会吞掉普通事件。

## 构建与安装

独立 Go module（`github.com/wzaidev/wzai-official-extras/plugins/yenai`，不依赖 wzai 核心模块；第三方依赖仅 `github.com/shirou/gopsutil/v4`，BSD-3-Clause）。

```bash
cd plugins/yenai

# 无 cgo 测试 / 静态检查
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go vet ./...

# c-shared 原生动态库（需要 C 编译器 / gcc；Go 1.24+，本机用 1.27 验证）
CGO_ENABLED=1 go build -buildmode=c-shared -o ../../dist/yenai/windows-amd64/yenai.dll .
# Linux:   -o .../linux-amd64/yenai.so
# macOS:   -o .../darwin-amd64/yenai.dylib
```

把生成的动态库放到 wzai 的 `plugins_ext/yenai.dll`（Windows）或对应的 `plugins_ext/yenai.so` / `.dylib`，在 WebUI 批准敏感权限并启用即可。

Windows 下 `go.mod` 会通过 `go.sum` 拉取 gopsutil 的间接依赖（`go-ole`、`wmi` 等），`go mod tidy` 可独立成功。

## 目录结构

```
plugins/yenai/
├── plugin.json              # 插件元数据（kind=plugin, license=GPL-3.0-only, build）
├── LICENSE                  # GPL-3.0（复制自 Yenai-Plugin）
├── go.mod / go.sum          # 独立 module（仅 gopsutil + 间接依赖）
├── main.go                  # embed resources、默认插件实例、handleCall
├── cgo_main.go              # wzai_plugin_init / plugin_call / plugin_shutdown（cgo）
├── nocgo_main.go            # CGO_ENABLED=0 占位 main
├── plugin.go                # 协议方法：register/setup/shutdown/poll/event.dispatch、配置加载循环、模块接入
├── internal/ykit/           # 共享宿主桥（供 status / assistant / groupAdmin 复用）
│   ├── config.go            # 配置读取（camelCase/snake_case 别名）
│   ├── event.go             # Event 解析、消息构造、reply payload
│   ├── host.go              # HostClient：plugin.poll 异步 Request/Notify
│   ├── dispatch.go          # Runtime / Context / Dispatcher（命令与被动事件）
│   ├── stats.go             # 统计计数
│   ├── cache.go             # TTL Cache
│   └── README.md            # 公开 API 与扩展示例
├── internal/ycommon/        # 助手/群管共享：可变配置覆盖、权限检查、中文数字/时间、ModerationStore、生命周期/定时器
│   ├── config.go            # Cfg（顶层/groupAdmin 回退 + 运行时覆盖）
│   ├── perm.go              # master/owner/admin/all 与 Bot 角色缓存
│   ├── moderation.go        # yenai.moderation 共享黑白名单与 noBan
│   ├── parse.go             # translateChinaNum、时间单位与时长解析
│   ├── api.go               # OneBot 扩展调用、get_msg/CQ 解析、成员/列表解析
│   ├── lifecycle.go         # shutdown 回调与 TimerManager
│   └── parse_test.go
├── internal/assistant/      # 助手模块：命令 + 交互等待 + 黑白名单/被动事件
│   ├── module.go / commands.go / other.go / sendmsg.go / blockone.go / qzone.go
│   └── assistant_test.go
├── internal/groupadmin/     # 群管模块：基础群管、违禁词、验证、投票、白名单、公告、定时任务、私聊群管
│   ├── module.go / base.go / bannedwords.go / verify.go / vote.go / cron.go
│   ├── whitelist.go / announce.go / other.go / lucky.go / private.go
│   └── groupadmin_test.go
├── internal/state/          # 状态面板实现
│   ├── config.go            # state.yaml 兼容解析与默认值
│   ├── format.go            # getFileSize / formatDuration / Circle / 颜色阈值
│   ├── monitor.go           # 后台采样 + ECharts 历史
│   ├── resources.go         # CPU/RAM/SWAP/Go 卡片、磁盘、OtherInfo、版权
│   ├── fastfetch.go         # Bot 卡片、联系人（host.api 缓存）、FastFetch 行
│   ├── network.go           # 网站测试与颜色 span
│   ├── process.go           # 进程统计、Top 与指定进程
│   ├── redis.go             # 极简 RESP 客户端与 INFO 解析
│   ├── background.go        # 背景图拉取 / 回退 / 缩放
│   ├── woff.go              # TTF → WOFF 编码（压缩内联字体）
│   ├── image.go             # 下采样、data URI
│   ├── assets.go            # 资源访问、CSS/JS 内联、模板解析
│   ├── render.go            # RenderStatusHTML / RenderMonitorHTML / 文本回退
│   ├── commands.go          # 命令匹配、渲染流程、#原图缓存、Debug 报告
│   ├── model.go             # 模板数据结构
│   └── templates/
│       ├── status.html.tmpl # index.html 的 Go html/template 完整转换
│       └── monitor.html.tmpl# monitor.html 的 Go html/template 完整转换
└── resources/               # 复制自 Yenai-Plugin v2（GPL-3.0）
    ├── state/               # index.html/monitor.html(原始 EJS 留档)、css、js(echarts)、icon、img、fastfetch
    └── common/              # common.css、layout/default.html、font/*
```

## 数据采集实现与差异说明（Go 宿主 vs Node/Yunzai）

| 项目 | 实现 | 与上游差异 |
| --- | --- | --- |
| CPU | `gopsutil/cpu.Info()` + `cpu.Times` 差值（首次采样用 120ms `cpu.Percent`），型号清洗与 `N核 M线程 XGHz` 照搬 `CPU.js` | 无实质差异 |
| RAM | `mem.VirtualMemory()` 的 `Active`（0 时回退 `Used`） | 未读取内存频率（上游为 best effort，读取不到时本来就隐藏该行） |
| SWAP | `mem.SwapMemory()`，无 swap 时返回 false 隐藏 | 一致 |
| GPU | best effort：当前实现不调用 `nvidia-smi` 也不解析平台 GPU 驱动，直接返回 false 隐藏该卡 | 无 GPU 利用率采集；需要时可在 `buildResourceCard("GPU")` 扩展 |
| Go/Node 槽 | 标题 `Go`；显示 Go 版本与 RSS / 堆总量 / 堆已用及“占系统已用内存比” | 上游为 Node 进程内存；字段与样式一致 |
| 磁盘 | `disk.Partitions(false)` + `disk.Usage`，去重、隐藏挂载过滤、Windows 盘符过滤、`/` 加 `(根目录)` | 一致 |
| Disk IO | `disk.IOCounters()` 两次采样差值求读写速率（聚合所有磁盘） | 上游 `fsStats` 是全局读写速率 |
| 网络 | `net.IOCounters(true)` 两次采样差值；默认聚合非回环网卡，可用 `network_interface` 指定；历史点 `[timestamp_ms, value]` 存入 `chartData` | 上游默认取 `si.networkStats()[0]`；本插件聚合更贴近系统总流量 |
| 网站测试 | Go HTTP GET（5s 可配超时、并发控制、15s 缓存） | `use_proxy` 字段仅保留兼容，不经过上游代理配置（插件无 Node 代理链） |
| 进程 | `gopsutil/process` 并发探测进程名 / 状态 / CPU% / RSS / 父 PID / 命令行；8 并发 worker | `CPUPercent` 首次取值为进程生命周期平均值（gopsutil 语义），可能偏离瞬时占用；Top 与指定列表合并同名逻辑保留，`cpu_mem` 两段间不去重；不 eval 配置里的 `$...` 表达式（默认列表由 Go 动态计算 shell / 当前进程名） |
| Bot 状态 | 优先 `host.runtimeInfo` 的 `bots`（无则用当前事件 Bot 兜底）；联系人优先 `host.api` 的 `get_friend_list` / `get_group_list`（单群时再查 `get_group_member_list`），每个 Bot 缓存 60s；失败回退到事件观测统计；消息数来自插件统计 | 不读取 ICQQ / 协议端内部对象；头像默认使用内嵌默认头像（可选下载 QQ 头像） |
| 系统信息 / 插件数 | `gopsutil/host`；插件数 / 适配器数来自 `host.runtimeInfo`（失败回退 0） | 不扫描 `./plugins` 目录 |
| FastFetch | Go 采集生成同结构 `{icon:{color,icon}, key, value}` 行 | 不执行 `fastfetch` 命令；省略了主板 / 显卡 / 屏幕 / 包管理器等无法可靠获取的行；图标使用几何字符（MapleMono 字体未内嵌） |
| Redis | 内置 RESP over TCP 读取 `INFO` 与 `CONFIG GET maxmemory`，解析 Keyspace 并按 db 编号排序 | 仅支持配置 `redis_addr` 的独立 Redis；不依赖宿主 Redis 客户端 |
| 历史曲线持久化 | 仅内存环形历史（`save_data_number`） | 不写入 Redis（`monitor.open_redis_save_data` 仅兼容保留） |
| 字体 | FZB.woff / NZBZ.woff 内联；jnt.ttf 内联时转为 WOFF；MapleMono 不内联（`local()`） | 受宿主 8 MiB 单次 payload 上限约束；页面正文 / 标题字体保持原样 |
| 背景图 | 远程拉取 5s 超时，预览缩放到 1200px JPEG 内联，原图留给 `#原图`；缓存 2 分钟 | 提高稳定性并控制 payload |

`WZAI` 宿主未提供或调用失败的 `host.runtimeInfo` / `host.api` / `host.getPluginConfig` 都会被降级处理，不会阻塞状态页其他板块。

## ykit 共享 API（供后续 assistant / groupAdmin 使用）

`internal/ykit` 封装了本插件全部宿主协议细节，后续模块只需：

```go
package assistant

import (
    "github.com/wzaidev/wzai-official-extras/plugins/yenai/internal/ykit"
)

func Register(rt *ykit.Runtime) {
    rt.Dispatcher.RegisterCommand("assistant.example",
        func(ev *ykit.Event) bool {
            return ev.IsMessage() && ev.TrimmedText() == "#示例"
        },
        func(ctx *ykit.Context) {
            ev := ctx.Event
            cfg := ctx.Config()
            _ = cfg.String("some_key")
            data, err := ctx.Host.APICall(ev.Adapter, ev.BotID, "get_group_member_list", map[string]any{"group_id": ev.GroupID})
            if err != nil {
                ctx.Log("warn", "api failed: %v", err)
                return
            }
            _, _ = ctx.ReplyMessage(ykit.TextImageMessage("结果", []byte{1, 2, 3}, "image/jpeg", "x.jpg"))
            _ = data
        })
    rt.Dispatcher.RegisterPassive("assistant.recall",
        func(ev *ykit.Event) bool { return ev.IsNotice() && ev.NoticeType == "group_recall" },
        func(ctx *ykit.Context) { /* ... */ },
        true) // claim=true 时命中返回 handled:true
}
```

然后在 `plugin.go` 的 `registerExtraRoutes(rt, engine)` 中调用 `assistant.Register(rt)`。完整 API 清单与异步协议说明见 [`internal/ykit/README.md`](internal/ykit/README.md)。

## 测试

`CGO_ENABLED=0 go test ./...` 覆盖（不依赖真实 Chrome / 外网）：

- `internal/ykit`：配置别名与类型转换；Event 解析 / 辅助方法与消息构造（base64 附件编码）；Dispatcher 命令 / 被动 / 拦截 / panic 隔离；Stats 与 TTL Cache；HostClient 通过假 poll 循环完成异步 `Request`/`Notify`/response 往返、超时清理、pending 上限、关闭唤醒与 20 并发请求。
- `internal/state`：文件大小 / 时长 / 逗号 / Circle 颜色阈值；配置默认与 snake/camel/嵌套解析；TTF→WOFF 编码完整往返校验；网站测试 httptest（200/503/超时/拒绝、颜色 span、15s 缓存、pro/false 显隐）；完整状态 HTML 渲染（所有板块 class/id/data-boxInfo、chartData/Config JS、内联字体/图标/背景/ECharts、转义与 XSS 检查、无 `{{`/`ZgotmplZ`、真实背景尺寸 < 8 MiB）；监控页渲染（有/无采样）；远程背景图与回退、`#原图` 缓存键 / TTL / 淘汰；Redis RESP 假服务器；进程采集；Monitor 采样历史与深拷贝；Debug 文本与截图失败文本回退；命令正则与 `default_state`/`no_pro` 匹配。
- 根包（`main_test.go`、`modules_integration_test.go`）：protocol `plugin.register` / `plugin.setup` / `plugin.shutdown` / `plugin.poll` / `event.dispatch` 完整假宿主回环；`#状态` 截图 + 图片回复、`#原图`（会话 / 引用 message_id / 未找到）、`#状态debug`（先文本后图片）、`#椰奶监控`、`#状态pro`、`default_state` / `no_pro` 切换、`host.api` 联系人成功与失败回退、截图失败文本回退、错误日志、`monitor.open=false` 不采样；`plugin.setup` payload 同时应用状态与助手/群管配置、共享 `yenai.moderation` 服务与模块命令注册。
- `internal/ycommon`：中文数字（含万/亿/混写）、时间单位/时长解析与格式化、ModerationStore 懒加载配置/运行时增删/共享服务身份。
- `internal/assistant`：master 权限拒绝、群/好友列表、发私聊/发群聊/发群列表（多群间隔与 >3 拒绝）、改昵称/签名/状态/机型/群名片、拉黑/取消、Qzone 与好友接口不支持提示、日志等级、头像/群头像/OCR/发消息交互等待与取消、未误吞普通消息、直链/face/头像 URL、撤回权限与 Bot 消息、黑名单加群拒绝/入群踢出/白名单自动解禁被动事件。
- `internal/groupadmin`：管理权限与 Bot 角色校验、禁言/解禁/中文时长/全体禁言/踢/踢黑共享黑名单/管理/头衔/头衔屏蔽词/通知/禁言列表/解除全部禁言/加精、清理确认流程与不误吞、活跃排行/入群记录/潜水查看、定时任务 HH:MM 与 cron 校验/重复/列出/取消、加群通知开关、违禁词精确/模糊/正则/踢撤禁撤踢黑增删查/处罚/白名单与管理员跳过、投票发起/跟票/重复/超时结算/否决/管理员目标限制/开关设置、入群验证欢迎/答错剩余次数/答对/绕过/模式/超时/次数耗尽踢出/入群超时踢出/开关命令、白名单命令/自动解禁/黑名单请求拒绝/入群与群消息踢出、私聊群管与 Bot 权限校验、龙王/发言榜/群星级/群数据/公告/幸运字符/加精不支持与成功路径。
- 另以 `CGO_ENABLED=1 go test -race ./...` 验证无数据竞争；`CGO_ENABLED=1 go build -buildmode=c-shared -o yenai.dll .` 验证 c-shared 构建。

## 支持程度与限制

- **OneBot 11 标准动作**（`set_group_ban`、`set_group_whole_ban`、`set_group_kick`、`set_group_admin`、`set_group_special_title`、`set_group_card`、`set_group_name`、`set_group_leave`、`delete_msg`、`get_group_member_info/list`、`get_group_info/list`、`get_friend_list`、`get_msg`、`set_group_add_request`、`send_group_msg`/`host.send` 等）在支持该动作的适配器（如 NapCat/LLOneBot 等）上直接可用。
- **适配器扩展/QQ 内部专有接口**：`set_qq_avatar`、`set_qq_profile`、`set_online_status`、`set_self_longnick`、`_set_model_show`、`ocr_image`、`get_group_file_url`、`set_group_avatar`、`set_group_notice`/`_send_group_notice`/`get_group_notice`/`delete_group_notice`、`set_essence_msg`/`delete_essence_msg`、`get_group_honor_info`、`get_group_ban_list` 等按常见 action 名 best-effort 调用，不支持时回复明确失败/“当前适配器不支持”，不会崩溃。
- **明确不支持项**：QQ 空间（说说列表/删除/发表）、修改好友添加开关/好友申请方式、幸运字符、今日打卡、群星级/完整群活跃数据（无可得扩展字段时）、官方群发言榜（无 `get_group_honor_info` 时提示改用本地 `#不活跃排行榜`）。QQ 空间等依赖 ICQQ/QQApi 的腾讯内部 HTTP 接口不移植到 Go 插件。
- **状态与持久化**：黑白名单/禁用词/验证会话/投票/定时任务/命令修改的开关（戳一戳、日志等级、投票配置、验证模式/超时、加群通知、群验证开关等）为**内存状态**，插件重启后重置为 `external.yenai.config` 值；暂无 Redis/文件持久化（`database`/host 文件持久化未启用）。
- **回复与定时器**：所有命令处理在 ykit 后台 goroutine 中执行，不阻塞宿主事件总线；插件 `plugin.shutdown` 会通过生命周期服务停止全部定时器/调度任务并清理会话；测试中使用短投/可控超时避免慢测。
- **被动事件 claim 原则**：仅对确实要执行动作的事件（黑名单请求拒绝、黑名单入群/发言踢出、白名单禁言解禁、验证答题/入退群、违禁词处罚）返回 `handled:true`；只记录活跃度的被动监听 `claim=false`；未命中或被跳过（如管理员/主人/白名单）的普通消息不吞事件。
