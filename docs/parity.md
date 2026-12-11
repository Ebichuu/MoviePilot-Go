# V2 对齐进度与差异清单（归档记录）

> **阶段说明**：`v0.0.1` 为与上游原版 [MoviePilot](https://github.com/jxxghp/MoviePilot) `v2.15.6` 完成双边对齐的重构里程碑。自 `v0.0.2` 起项目进入第二阶段迭代，`tools/v2-parity` 对比工具与 CI 实时对比任务已从 `main` 移除；如需复现双边对比，请检出 [`v0.0.1`](https://github.com/Ebichuu/MoviePilot-Go/tree/v0.0.1/tools/v2-parity) 标签。本文档保留作为历史验收基线参考。

本文档记录 MoviePilot Go 与上游原版 [MoviePilot](https://github.com/jxxghp/MoviePilot) `v2.15.6` 的双边实测覆盖进度、带条件放行清单以及非单次接口运行时行为的逐项对照。返回首页见 [README.md](../README.md)。

## 双边实测覆盖清单

> **对齐判定规则**：只有经过上游 Python V2（`v2.15.6`）与 Go 后端**双边实测**且 **100% 通过**的模块才标记为 `ALIGNED`（已对齐）；静态清单检查与 Go 单侧行为测试仅作为覆盖清单，统一标记为 `UNVERIFIED_INVENTORY`，**不计入已对齐**。凡对比器存在上游 V2 缺陷、闭源替身、有意兼容差异或字段归一化的域，均在 `条件/说明` 列与下方清单中显式标注（并在 `go run ./tools/v2-parity` 报告与单元测试中强制校验）。

当前实测汇总（`go run ./tools/v2-parity -v2-root <moviepilot_v2> -require-v2`）：**30/30** 个双边实测域全部 `ALIGNED`（**1,301/1,301** 用例通过，0 未记录偏差；其中 **16** 个域为 `0` 条件严格一致，**14** 个域含共 **21** 项显式登记的条件放行，详见下方清单）；另有 16 个静态/Go 单侧检查域（`273/273`）保持 `UNVERIFIED_INVENTORY`。

| 域 / 模块 | 分级 | 状态 | 双边实测用例 | 条件/说明 | 覆盖范围 |
| --- | --- | --- | --- | --- | --- |
| `transfer` | 核心引擎 | `ALIGNED` | `39/39` | `1 项条件` | 媒体路径识别（含带年份季目录修复）、命名模板渲染、洗版覆盖（`never`/`size`/`always`/`latest`）、蓝光 BDMV、伴生字幕/音轨 |
| `workflow` | 核心引擎 | `ALIGNED` | `29/29` | `0`（严格一致） | 种子过滤规则、条件表达式求值、DAG 分支与汇合调度 |
| `subscription` | 核心引擎 | `ALIGNED` | `56/56` | `0`（严格一致） | 订阅匹配、季集过滤、洗版优先级梯度、订阅状态流转 |
| `search` | 核心引擎 | `ALIGNED` | `28/28` | `3 项条件` | 种子标题解析（含 Fin/方括号集范围、否定季集、日番期数与 `#数字` 集号修复）、搜索结果过滤、去重与排序 |
| `api` | 核心 API | `ALIGNED` | `26/26` | `2 项条件` | 基础 HTTP API 只读与响应契约 |
| `api_auth` | 全量鉴权 | `ALIGNED` | `312/312` | `1 项条件` | 全量在范围内 V2 HTTP 接口（312/312）鉴权分层与防水平越权（含 `/api/v2` 镜像及 `v0.0.2` 安全边界收紧） |
| `api_history` | Priority-1 | `ALIGNED` | `25/25` | `0`（严格一致） | 整理历史与下载历史查询、删除及关联文件/记录副作用 |
| `api_storage` | Priority-1 | `ALIGNED` | `31/31` | `1 项条件` | 本地存储浏览、建目录、重命名、删除、上传/下载（与 V2 `LocalStorage` 路径行为一致） |
| `api_transfer` | Priority-1 | `ALIGNED` | `26/26` | `1 项条件` | 手动整理（`move`/`copy`/`link`/`softlink`）、命名预览与整理队列状态 |
| `api_download` | Priority-1 | `ALIGNED` | `21/21` | `0`（严格一致） | 下载器任务查询、开始/暂停/删除（含 `delete_files` 联动）与状态对账 |
| `api_system_write` | Priority-1 | `ALIGNED` | `29/29` | `0`（严格一致） | `/system/env` 持久化、系统设置写入、定时任务触发与重启/升级接口 |
| `api_site_write` | Priority-1 | `ALIGNED` | `22/22` | `1 项条件` | 站点增删改、优先级/开关更新、CookieCloud 同步与索引器配置写入 |
| `api_users_mfa` | Priority-1 | `ALIGNED` | `98/98` | `1 项条件` | 登录令牌（`v0.0.2` 新增防爆破指数退避锁定）、票据兑换、用户 CRUD/头像/权限、TOTP MFA 与 Passkey/WebAuthn（25 个接口 + 落库状态） |
| `api_subscribe` | Priority-2 | `ALIGNED` | `68/68` | `0`（严格一致） | 订阅 CRUD、状态/复位、历史、用户/媒体订阅、热门/分享/关注/复用、Seerr 与权限校验 |
| `api_workflow` | Priority-2 | `ALIGNED` | `42/42` | `1 项条件` | 工作流 CRUD、启用/暂停/重置、DAG 执行、事件/动作元数据、分享/复用与权限校验 |
| `api_search` | Priority-2 | `ALIGNED` | `18/18` | `3 项条件` | 标题/媒体/TMDB/豆瓣搜索、最近搜索结果缓存与站点过滤查询 |
| `api_media` | Priority-2 | `ALIGNED` | `52/52` | `0`（严格一致） | 媒体识别、详情/季集/演职员、本地刮削、TMDB/豆瓣/Bangumi 与字幕查询接口 |
| `api_message_webhook` | Priority-2 | `ALIGNED` | `32/32` | `0`（严格一致） | Web/Telegram 消息收发、通知设置与历史、WebPush 订阅/410 清理及 Emby/Jellyfin/Plex Webhook |
| `api_mediaserver` | Priority-2 | `ALIGNED` | `28/28` | `2 项条件` | 媒体服务器列表/媒体库、最近入库、继续观看、入库确认、播放链接与条目同步接口 |
| `api_dashboard` | Priority-2 | `ALIGNED` | `24/24` | `0`（严格一致） | 仪表板统计、资源占用（CPU/内存/网络/存储）、下载器概况、日程进度与整理趋势（含 `2` 令牌接口） |
| `api_site_read` | Priority-2 | `ALIGNED` | `31/31` | `1 项条件` | 站点列表/详情/图标/统计/用户数据、站点分类/资源浏览、认证与支持列表只读接口 |
| `api_recommend_discover` | Priority-3 | `ALIGNED` | `40/40` | `0`（严格一致） | `/recommend/*`、`/discover/*`、`/anilist/*`（28 个推荐/探索/AniList 展示接口，基于本地伪造 TMDB/豆瓣/Bangumi/AniList 服务双边实测） |
| `api_torrent_cache` | Priority-3 | `ALIGNED` | `12/12` | `0`（严格一致） | `/torrent/*` 种子缓存查询、重识别、刷新与清理接口 |
| `api_plugin` | Priority-3 | `ALIGNED` | `38/38` | `0`（严格一致） | Go 原生 `/plugin/*`（22 个在范围内插件列表/配置/数据/表单/页面/远程组件/图标/状态接口） |
| `api_system_read` | Priority-3 | `ALIGNED` | `70/70` | `0`（严格一致） | 剩余 `/system/*` 只读、诊断、网络测试、图片代理（含 ETag/SSRF 防护）、日志下载与实时日志/进度 SSE 接口 |
| `bg_download_transfer` | Background | `ALIGNED` | `22/22` | `0`（严格一致） | 生产运行时 `downloadflow`/`organizationflow`（qBittorrent + Transmission）下载完成扫描、标签流转、自动入库文件树与整理历史落库闭环 |
| `bg_subscribe_refresh_rss` | Background | `ALIGNED` | `13/13` | `2 项条件` | 生产运行时 `subscriptionflow.RSSHandler` + `downloadflow` 订阅 RSS 轮询（含无交集站点回退修复）、自动匹配、洗版梯度升级、下载提交与状态收敛闭环 |
| `bg_delete_linkage` | Background | `ALIGNED` | `18/18` | `0`（严格一致） | `app.go` 生产装配 `DownloadDeleteLinkage`（qBittorrent + Transmission）整理历史删除 → 源文件/下载任务联动清理（含 `move` 模式删种判定与下载中删除联动） |
| `bg_site_sync` | Background | `ALIGNED` | `13/13` | `1 项条件` | 生产运行时 `site_signin` 与 `site_userdata_refresh` 站点连通性/签到检测、NexusPHP 用户数据解析落库、统计更新及低分享率/未读消息通知副作用 |
| `bg_mediaserver_sync` | Background | `ALIGNED` | `38/38` | `0`（严格一致） | 生产运行时 `mediaserver_sync` Emby / Jellyfin 媒体库全量同步、增量入库更新与下架条目清理闭环 |

> **不纳入对比范围（45 个原版接口，共 357 个 V2 接口中的裁剪边界）**：AI / LLM / Agent / MCP（31 个）+ AI 辅助路由（3 个）+ Python 插件市场（6 个）+ 非 Telegram / WebPush 第三方通知渠道（5 个），其余 **312/312** 个在范围内接口与 5 类后台核心业务流均已完成双边实测对齐。
>
> **关于静态清单域与 V2 闭源组件说明**：16 个静态/Go 单侧检查域（`273/273`，含 `behavior_*`、事件/动作/设置清单及 20 种站点 Schema 清单）仍严格标记为 `UNVERIFIED_INVENTORY` 以区分双边实测证据；上游开源 `moviepilot_v2` 仓库不包含闭源 `app.helper.sites`（`SitesHelper`），相关探针仅对该闭源索引表注入确定性夹具桩，实际解析与执行均直接运行上游开源的 `SiteChain`、`IndexerModule`、`NexusPhpSiteUserInfo` 及各业务 Chain/FastAPI 路由。

## 带条件一致 / 放行差异清单

下表与 [`v0.0.1` 的 `tools/v2-parity/coverage.go`](https://github.com/Ebichuu/MoviePilot-Go/blob/v0.0.1/tools/v2-parity/coverage.go) 中的 `documentedParityConditions()` 一一对应（共 **21** 项）：

### 1. 上游 V2 缺陷（`UPSTREAM_V2_BUG`，9 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api` | `cookiecloud:get_missing_uuid` | `diff_api.go:610` | `app/api/servcookie.py:107` 调用 `anyio.Path.exists()` 缺少 `await`，触发 `FileNotFoundError`（HTTP 500） | 返回 HTTP 404 `{"success":false,"message":"Item not found","data":null}` | 已确认的上游 `v2.15.6` 漏 `await` 缺陷；Go 按原版 108 行意图返回 404 |
| `api_storage` | `storage:qrcode_local`, `storage:check_local` | `diff_api_files.go:1479` | `filemanager/__init__.py:197,217` 返回 `None` 导致 `storage.py:34,66` 解包崩溃（HTTP 500） | 返回 HTTP 200 `{"success":false,"message":"..."}`，与 `/storage/auth_url/local` 一致 | 已确认的上游 `v2.15.6` `None` 解包缺陷 |
| `api_mediaserver` | `mediaserver:exists_local_tv_season_hit` | `diff_api_msg_ms.go:2350` | `app/db/mediaserver_oper.py:126` 用 `int` 季号查 JSON 字符串键 `seasoninfo`，误判 `success=false` | 统一键类型命中季信息，返回 `success=true` 及 `data.item.id="emby-series-1"` | 已确认的上游 `v2.15.6` JSON 键 `int` vs `str` 缺陷 |
| `api_mediaserver` | `plex:refresh_library_by_items_multi_folder` | `coverage.go:130` | `v2.15.6` 本体代码从未调用 `refresh_library_by_items`（整理后刷新来自「媒体库服务器刷新」插件）；插件调用时，`plex.py:475-478`、`emby.py:620+`、`zspace.py:714+` 均将 `return` 写在 `for` 循环体内，仅刷新第一个文件夹/媒体库 | Go 将整理后刷新内置到程序核心：Plex 按 `(sectionKey, parentDir)` 去重刷新全部命中文件夹；Emby/Jellyfin、飞牛、绿联、极空间均按所属媒体库去重并完整刷新所有命中库（未命中时回落全库刷新；Neo `0b75f40f`） | 已确认的上游 `v2.15.6` 插件调用路径循环内提前 `return` 缺陷 |
| `bg_subscribe_refresh_rss` | `subscribe:rss_disjoint_site_fallback` | `coverage.go:140` | `app/chain/subscribe.py:1676-1694` 在订阅站点与全局 `RssSites` 无交集时回退全局站点，但 `match()` 第 1826-1828 行仍按原始 `subscribe.sites` 过滤域名、第 1879 行又按回退站点过滤 ID，两级过滤互斥导致永远匹配不到 | `internal/subscriptionflow/rss_sources.go` `effectiveRSSSiteIDs` 统一计算有效站点并同时用于拉取与匹配，回退时记录警告日志（Neo `71832d42`） | 已确认的上游 `v2.15.6` 订阅站点无交集两级过滤互斥缺陷 |
| `transfer` | `meta:season_dir_with_year` | `coverage.go:150` | `v2.15.6` `SEASON_FULL_RE` 不接受季目录后的年份后缀（如 `Season 5 (2026)`、`S05 (2026)`），将季目录误判为剧集根目录 | `internal/media/parser.go` 与 `parse_path.go` 识别带年份季目录并继承父目录剧名与年份（V3 `e70211088`） | 已确认的上游 `v2.15.6` 带年份季目录误识别缺陷 |
| `search` | `meta:subtitle_fin_range_and_jp_period` | `coverage.go:160` | `v2.15.6` 将日番副标题中的 `第N期` 误判为单集，且会覆盖 Fin/方括号集数范围（如 `[01-12Fin]`、`[01-12]`） | `internal/media/parser.go` 令 Fin 与方括号集数范围优先于 `第N期`，将日番 `第N期`/`第弐期` 识别为季而非单集，保留国产综艺 `第N期` 为集号（V3 `cb9c7646b`、Neo `48e7762c`） | 已确认的上游 `v2.15.6` 副标题期数与 Fin/方括号集数范围误判缺陷 |
| `search` | `meta:subtitle_negated_season_episode` | `coverage.go:170` | `v2.15.6` 将副标题中被否定的季集号（如 `不包含 第二季`、`不含第2季`、`不含第13集`）误识别为资源的季集 | `internal/media/parser.go` 忽略 `不包含`/`不包括`/`不含` 修饰的否定季集，保留肯定声明的季集（V3 `4df028d49`） | 已确认的上游 `v2.15.6` 副标题否定季集误识别缺陷 |
| `search` | `meta:hash_number_episode` | `coverage.go:180` | `v2.15.6` 无法识别标题中独立的 `#10`/`#09` 形式集号 | `internal/media/parser.go` 将独立 `#数字` 归一化为 `E数字`，同时忽略 `C#10`/`#10a` 等非集号标记 | 已确认的上游 `v2.15.6` 漏识别 `#数字` 集号缺陷 |

### 2. 原版闭源模块替身（`CLOSED_SOURCE_V2_STUB`，5 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api_site_write` | `site_write:*`（CookieCloud 同步与认证站点表） | `diff_api_ops.go:1565` | `probe_api_ops.py` 仅对闭源 `SitesHelper` 注入确定性夹具索引表，实际执行开源 `site.py` 与 `CookieCloudChain` | 真实站点写接口与 CookieCloud 同步对接同一夹具索引与本地伪造服务 | 上游开源仓不含闭源 `app.helper.sites` |
| `api_search` | `search:title_*`, `search:media_*` | `diff_api_search_media.go:1412` | `probe_api_search_media.py` 注入确定性 `SitesHelper` 夹具指向本地伪造 NexusPHP 服务 | 通过本地测试适配器访问同一 `127.0.0.1` 伪造 NexusPHP 响应 | 上游 `SitesHelper` 闭源且 Go 生产索引器拦截私网回环，双边解析完全一致的 HTML |
| `api_site_read` | `site_read:auth_sites, supporting, category_supported, resource_*` | `diff_api_dash_site.go:2355` | `probe_api_dash_site.py` 注入确定性 `SitesHelper` 夹具，真实执行开源 `SiteChain`/`SiteSpider` | 真实 Go 内置站点目录与 `NexusPHPAdapter` 解析同一响应 | 上游 `SitesHelper` 闭源；夹具仅提供站点元数据 |
| `bg_subscribe_refresh_rss` | `bg_subscribe_refresh_rss`（V2 RSS 站点索引） | `diff_bg_sub_rss.go:1931` | `probe_bg_pipelines.py` 为闭源 `SitesHelper` 提供夹具元数据，真实执行 `SubscribeChain.refresh` | 真实生产 `subscriptionflow.NewRSSHandler` + `downloadflow.Handler` 对接同一伪造 RSS 与 qBittorrent | 闭源 `SitesHelper` 仅提供站点元数据，RSS 解析/洗版/下载提交严格双边一致 |
| `bg_site_sync` | `harness:live_nexusphp_traffic` | `diff_bg_sync.go:1728` | `probe_bg_sync.py` 注入 `SitesHelper` 夹具，真实执行 `SiteChain.test` 与 `NexusPhpSiteUserInfo` 解析 | 真实 Go `site_signin` 与 NexusPHP 用户数据解析器访问同一伪造站 | 闭源 `SitesHelper` 缺席开源仓；实现双边真实 HTML 解析与通知比对 |

### 3. 已知有意兼容差异（`INTENTIONAL_COMPAT_DIFF`，5 项——AI 裁剪边界 3 项 + `v0.0.2` 安全加固 2 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api` | `workflow:event_types` | `diff_api.go:699` | 返回包含 AI 事件（`agent.*`） | 按设计不包含 `agent.*`，其余全部事件与标题严格一致 | Go 设计裁剪边界明确不含 AI/Agent |
| `api_workflow` | `wf:event_types` | `diff_api_sub_wf.go:3711` | 包含 AI 事件（`agent.*`） | 不包含 `agent.*`，其余事件完全一致 | Go 设计裁剪边界不含 AI/Agent |
| `api_search` | `search:recommend_disabled` | `diff_api_search_media.go:2106` | `/search/recommend` 为 AI Agent 推荐接口（未启用时关闭） | 按设计返回 HTTP 200 `Response{success:false}` | AI/Agent 能力不纳入 Go 范围 |
| `api_users_mfa` | `login:brute_force_throttle` | `diff_api_users.go:200` | `v2.15.6` 无密码登录防爆破限流，连续输错不返回 429 | 按 `(直连客户端地址, 归一化用户名)` 连续失败 5 次锁定 30s、指数翻倍上限 15m，返回 HTTP 429 与 `Retry-After`；MFA 挑战不计失败，登录成功清零（V3 `2165475dd`） | `v0.0.2` 主动安全加固，防范暴力破解 |
| `api_auth` | `security:tightened_permissions_and_redaction` | `coverage.go:270` | `v2.15.6` 中刮削、删下载历史、删整理队列、删订阅分享、关注订阅者、清空通知仅要求登录令牌，公开 `Storages` 与 `/site/rss`、`/site/domain` 返回凭据，存储管理未限制非超管目录范围 | 按 V3 `914abf627`/`873c4c708`/`75d8b2e44`/`3bdf09dc6` 收紧接口管理/超管权限、限制非超管管理用户的存储目录边界并禁止路径分隔符、对非超管脱敏公开 `Storages` 连接配置与站点认证字段 | `v0.0.2` 主动安全加固，封堵原版权限越界与凭据暴露 |

### 4. 测试夹具与字段归一化（`HARNESS_NORMALIZATION`，2 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api_transfer` | `transfer:episode_format_recommend_dir` | `diff_api_files.go:1820` | 推荐含 `{ep}` 占位符的集数提取模板 | 校验返回包含 `{ep}` 的等效模板与非空 `sample_file` | 同一目录存在多种合法集数提取模板表达 |
| `api_search` | `search:title_hit, media_tmdb_hit, last_*` | `diff_api_search_media.go:1922` | 返回完整 `Context` 字典（`meta_info`、`torrent_info`、`media_info`）；`/search/title` 与 `/search/media/{id}` 的 `MetaBase.to_dict()` 含 `_` 前缀 Python 内部字段 | `/search/last` 对 `meta_info` 执行全 34 键严格比对，其余搜索接口校验 34 键公开 `MetaInfo` 与核心 `torrent_info` / 10 项 `media_info` 字段 | 搜索结果聚焦核心契约；完整 58/68 键 `MediaInfo` 在 `api_media` 与 `api_recommend_discover` 严格校验 |

## 非单次接口对比项排查（对照 V2 `v2.15.6`）

除上述双边接口实测外，对照上游 V2 `v2.15.6`（`app/core/config.py`、`app/scheduler.py`、`app/utils/http.py`、`app/helper/*`、`app/modules/*` 等）逐类排查了单次请求对比不易覆盖的运行时行为（频率限制与锁定、超时与重试、缓存、配置默认值、数量上限、定时任务）。发现的偏离默认值与首轮调度延迟已全部改回原版；仅保留 Go 运行时架构固有差异（如连接池/协程并发模型、River 队列表补偿扫描与显式可配的防 OOM 上限）：

| 类别 / 项目 | V2 的值 | Go 版的值 | 是否一致 |
| --- | --- | --- | --- |
| **频率限制与锁定** — 登录 / MFA 失败锁定 | 无失败计数与 429 锁定，输错始终返回原错误 | `v0.0.2` 新增防爆破限流（V3 `2165475dd`）：按 `(直连 IP, 用户名)` 连续失败 5 次锁定 `30s`，指数退避上限 `15m`，返回 HTTP 429 与 `Retry-After`；MFA 挑战不计失败，成功登录清零 | 否（`v0.0.2` 主动安全加固） |
| **频率限制与锁定** — 其他 HTTP 接口限流 | 无接口级速率限制 | 无接口级速率限制 | 一致 |
| **频率限制与锁定** — 元数据请求节流与失败退避 | TMDB 仅在 HTTP 429 时按 `Retry-After` 休眠；豆瓣 / Bangumi 无熔断退避 | 默认 `0` 关闭最小间隔与失败退避（可通过 `MOVIEPILOT_METADATA_MIN_INTERVAL` / `MAX_BACKOFF` 按需开启） | 一致 |
| **频率限制与锁定** — 外部并发上限 | 线程池 `50`（大内存 `100`）；`httpx` 默认连接池上限 `40` | `SearchWorkers=8`、`MetadataWorkers=12`、`OrganizeWorkers=4`、Emby 并发 `4`、下载器单连接串行查询（`MaxConnsPerHost=4`） | 否（Go 协程池架构差异） |
| **超时与重试** — 站点请求 | 单站默认 `15s`（RSS `30s`、用户数据 `60s`）；幂等 GET 断连自动重试 1 次 | 单站默认 `15s`（客户端上限 `30s`），无隐式断连重试 | 基本一致（无隐式重试） |
| **超时与重试** — 下载器（qBittorrent / Transmission） | qB `timeout=(15, 60)`、`get_files` 最多重试 5 次（间隔 `1s`）、按标签查新种最长约 `27s`；TR `60s` | 下载器默认 `60s`（`MOVIEPILOT_DOWNLOADER_TIMEOUT` 可调）；qB `torrentFilesRetryTimes=5` × `1s`、按标签查新种总等待 ≥ `27s` | 一致 |
| **超时与重试** — 媒体服务器（Emby / Jellyfin / Plex） | Emby / Jellyfin `20s`（部分 `10s`）+ GET 断连重试 1 次；Plex `30s` | Emby / Jellyfin 默认 `20s` + GET 最多重试 1 次（共 2 次尝试）；Plex 默认 `30s` | 一致 |
| **超时与重试** — 元数据（TMDB / 豆瓣）与图片代理 | TMDB `15s`、豆瓣 `20s`；图片代理 `20s` | `MetadataTimeout=15s`、图片代理 `20s` | 一致 |
| **缓存** — 元数据识别缓存 TTL（`META_CACHE_EXPIRE`） | 默认 `0`（自动：`24h`，`BIG_MEMORY_MODE=True` 时 `72h`）；空结果/未识别与正结果共用长 TTL | 正结果默认 `0`（自动 `24h` / 大内存 `72h`）；`v0.0.2` 对 TMDB 空搜索结果与未识别负缓存改用独立短 TTL `30m`（V3 `fa06a4ac0`），故障恢复后快速自愈 | 基本一致（空结果短 TTL 改进） |
| **缓存** — 图片代理浏览器与磁盘缓存 | `Cache-Control: public, max-age=604800`（7 天）；磁盘按 `GLOBAL_IMAGE_CACHE_DAYS=7` 天过期 | `Cache-Control: public, max-age=604800`；磁盘按 `GLOBAL_IMAGE_CACHE_DAYS=7` 天过期 | 一致 |
| **缓存** — 登录壁纸缓存 TTL | `3600s`（60 分钟，`WallpaperHelper`） | `60m` | 一致 |
| **缓存** — 种子缓存上限 | 按站点每站最多 `100` 条（大内存 `200` 条） | 按站点每站最多 `100` 条（`BIG_MEMORY_MODE=true` 时 `200` 条），查询、匹配与清理均按每站上限执行 | 一致 |
| **缓存** — 不缓存站点键（`NO_CACHE_SITE_KEY`） | `"m-team"` | `"m-team"` | 一致 |
| **配置默认值** — JWT 令牌有效期 | `ACCESS_TOKEN_EXPIRE_MINUTES = 60 * 24 * 8`（8 天） | `192h`（8 天） | 一致 |
| **配置默认值** — 站点/订阅/整理布尔与数值项 | `SITE_MESSAGE=True`、`LOCAL_EXISTS_SEARCH=True`、`DOWNLOAD_SUBTITLE=True`、`MAX_SEARCH_NAME_LIMIT=3`、`TRANSFER_THREADS=1`、`PASSKEY_REQUIRE_UV=True` | 均已与 V2 逐项对齐 | 一致 |
| **配置默认值** — 数据清理保留天数 | 消息 `90` / 下载 `180` / 站点数据 `180` / 整理 `1095` 天 | `90` / `180` / `180` / `1095` 天 | 一致 |
| **配置默认值** — 扩展名与安全白名单列表 | `RMT_AUDIOEXT` 38 项、`DOWNLOAD_TMPEXT=[".!qb",".part"]`、`RENAME_FORMAT_S0_NAMES=["Specials","SPs"]`、`SECURITY_IMAGE_SUFFIXES` 7 项、`SECURITY_IMAGE_DOMAINS` 16 个默认域名 | 均已与 V2 逐项对齐 | 一致 |
| **数量上限** — 用户密码长度下限 | `6–50` 位（至少含字母/数字/特殊字符两种） | `6–50` 位（文案同步对齐） | 一致 |
| **数量上限** — 列表分页默认条数 | 历史 `30`、消息 `20`、分享/热门订阅 `30`、元数据搜索每页 `20` | 历史 `30`、消息 `20`、分享/热门订阅 `30`、元数据搜索 `20` | 一致 |
| **数量上限** — 请求体 / 响应体 / 头像 / 图片代理大小 | FastAPI / httpx 无固定上限；头像无大小限制 | 全局请求体 `4 MiB`（`MOVIEPILOT_MAX_REQUEST_BODY` 可调）、外部响应体 `8 MiB`、图片代理 `10 MiB`、头像 `2 MiB` | 否（Go 防 OOM 上限，请求/响应体可配） |
| **数量上限** — 实时日志缓冲 | 从磁盘尾部 `100 KiB` 取最后 `max(length, 50)` 行 | 内存环形缓冲保留最近 `2000` 行 | 否（内存缓冲 vs 磁盘尾读） |
| **定时任务** — 核心同步与刷新周期 | `mediaserver_sync` `6h`（+10m）、`new_subscribe_search` `5m`、`subscribe_tmdb` `6h`、`subscribe_search` `24h`（默认关）、`subscribe_follow` `1h`、`sitedata_refresh` `6h`、`random_wallpager` `30m` | 全部执行周期一致；`cookiecloud`（+5m）、`random_wallpager`（+1s）、`recommend_refresh`（+5s）、`subscribe_calendar_cache`（+2m）首次触发延迟均与原版一致 | 一致 |
| **定时任务** — 订阅刷新（`subscribe_refresh`） | `spider` 模式启动时从 07:00 起累加 20–40m 随机生成最多 32 个固定时/分（不跨午夜），每日沿用，重启或 `CONFIG_WATCH` 项变更时重建；`rss` 模式按 `SUBSCRIBE_RSS_INTERVAL`（默认 30m，最低 5m）固定轮询 | `spider` 模式完全复刻 V2 累加规则与固定时/分复用，重启或 `CONFIG_WATCH` 项变更时重新生成；`rss` 模式按 `SUBSCRIBE_RSS_INTERVAL` 固定轮询；`/dashboard/schedule` 展示与 V2 一致 | 一致 |
| **定时任务** — 定时搜索订阅随机等待（`subscribe_search`） | `app/chain/subscribe.py:1367-1374` 每条订阅前随机休眠 `60–300s`，但整个等待期间持有 `_rlock`（1320–1545 行），订阅多时会阻塞 RSS 匹配数小时甚至超时并发重复下载 | `v0.0.2` 补齐每条活跃订阅前 `60–300s` 随机等待（Neo `cd06a1c1`），等待时不占锁、支持取消，醒来后重新读取订阅并跳过已完成、已删除、已暂停或状态已变更的条目 | 否（无锁随机等待改进） |
| **媒体库刷新** — 整理后自动刷新媒体库 | `v2.15.6` 本体代码不调用 `refresh_library_by_items`，该功能由「媒体库服务器刷新」插件调用各模块实现：Plex 按目录刷新，Emby / 极空间按所属媒体库刷新（但三者循环内均有提前 `return` 缺陷，仅刷新第一个），飞牛 / 绿联按媒体库扫描 | Go 版将整理后刷新内置进程序核心：`v0.0.2` 起 Plex 按命中目录去重刷新全部文件夹，Emby / Jellyfin、飞牛、绿联、极空间均按最长前缀匹配所属媒体库去重刷新全部命中库（修复原版只刷第一个的缺陷，Neo `0b75f40f`），仅在存在未匹配路径时回落全库刷新 | 否（内置核心 + 修复多库刷新缺陷） |
| **定时任务** — 整理扫描与数据清理 | 整理 `5m`；数据清理每日 `03:30` | 下载对账与整理扫描由 River 每 `1m` 驱动（另含静默 outbox 补偿扫描，不暴露在 `/dashboard/schedule`）；数据清理按启动起每 `24h` | 否（River 周期调度架构差异） |
