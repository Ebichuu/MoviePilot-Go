# MoviePilot Go

> **来源声明：本项目源自 [MoviePilot](https://github.com/jxxghp/MoviePilot)（作者 jxxghp）。**
> 它是对原项目 `v2.15.6` 的纯 Go 重构，目标是保持原版的功能、接口契约与业务语义，同时降低内存占用与运行开销。
> 原项目为 Python 实现、以 GPL-3.0 发布，本项目沿用同一许可证；上游源码只作为对照基线，**不随本仓库分发**。
> Web 前端产物来自 [MoviePilot-Frontend](https://github.com/jxxghp/MoviePilot-Frontend)。
> 原项目及其作者的著作权归其所有，本仓库不主张。合规细节见 [NOTICE](NOTICE)。

后端采用纯 Go 模块化单体架构：HTTP 层与 MoviePilot V2 接口契约对齐，原样托管官方 Vue3 前端发布包；
PostgreSQL 作为唯一数据源，River 负责后台持久化任务队列与周期调度，Redis 作为可选缓存。

## 技术栈

| 组件 | 说明 |
| --- | --- |
| Go | 1.26，单二进制，无 CGO 依赖，低内存常驻 |
| PostgreSQL | 唯一数据源（开发/CI 用 17.6），Schema 由 Goose 迁移管理 |
| River | 基于 PostgreSQL 的可靠任务队列：订阅搜索、RSS 轮询、下载对账、媒体整理、刮削、站点刷新、通知等 |
| Redis | 可选缓存与元数据 TTL，未配置时自动降级为无缓存模式启动 |
| 前端 | MoviePilot-Frontend `v2.15.6` 构建产物，由镜像构建时下载并按 SHA-256 校验 |

## 功能范围

### 已实现（完整 V2 业务闭环）

- **订阅与分享**：
  - 电影 / 电视剧订阅创建、编辑、重置、精准手动搜索、缺集补齐、PT 中英双语别名与副标题匹配、完成后自动收敛
  - 完整多档位洗版规则（内置 `2XFREE`/`H50`/`H30`/`!HR`/`AV1`/`DV`/`HDR10P`/`IMAX` 等 V2 规则、默认洗版梯度与规则测试 `/system/ruletest`）
  - 热门分享订阅、分享统计、关注、复用（直连 `movie-pilot.org`）、Overseerr / Jellyseerr Webhook 自动订阅（`/api/v1/subscribe/seerr`）
- **站点与索引**：
  - 8 个内置站点适配器 + 通用 **NexusPHP** 适配器 + **Torznab / Jackett / Prowlarr** 聚合协议
  - 站点图标自动抓取与 Data-URI 持久化缓存（含 `/favicon.ico` 兜底）、NexusPHP 多页用户数据解析（上传/下载/魔力值/等级/入站时间/做种数/做种体积/未读消息）
  - 站点凭据（Cookie / API Key / Passkey / Token）经 `MOVIEPILOT_MASTER_KEY` 加密落库；支持按站点开启代理（走 `PROXY_HOST`）、CookieCloud 同步与种子缓存管理
- **下载管理**：
  - 支持 **qBittorrent / Transmission / rTorrent** 任务提交、接管、幂等对账与进度查询
  - 下载中卡片自动关联来源站点名称与影视元数据（海报、标题、年份、季号）
- **媒体整理与多存储**：
  - 完整对齐 V2 `ReorganizeDialog` 手动整理（支持单文件/目录递归、`min_filesize`、路径预览 `preview`、后台异步 `?background=true`、剧集季号与集数偏移 `episode_offset`、分类目录、刮削与媒体库刷新）
  - 本地 4 种整理方式（`move` 移动 / `copy` 复制 / `link` 硬链接 / `softlink` 软链接）与 4 种覆盖模式（`never` / `size` / `always` / `latest`），整理历史查询与删除闭环
  - 本地目录实时监控 + 多存储目录监控（`local → cloud`、`cloud → cloud`）
  - 全 6 种存储提供方实现与 `设定 → 存储` 动态配置/互传：**本地存储、115 网盘**（PKCE 扫码 / OAuth2、秒传 + 二次分片校验 + 阿里云 OSS STS 直传 + 移动/复制）、**阿里云盘**（PKCE 扫码 + Open API）、**SMB**（纯 Go `go-smb2`）、**Alist**、**Rclone**
- **工作流引擎**：
  - 完整 V2 工作流管理、VueFlow 可视化画布节点/连线渲染、工作流分享与复用、事件驱动与定时触发、执行历史追踪
  - 全部 15 个内置 V2 工作流动作全量接入（含资源搜索、RSS 拉取、添加下载、文件扫描、媒体整理、刮削、媒体库刷新、发送通知、订阅管理、站点操作等）
- **媒体库与刮削**：
  - **Emby / Jellyfin / Plex** 入库确认、条目同步缓存、首页卡片（媒体库列表/图片/跳转链接、最近入库、继续观看）、播放链接与 Webhook 接收通知
  - NFO 与图片刮削（TMDB、豆瓣、TheTVDB v4、Fanart.tv v3），探索与推荐支持 TMDB / 豆瓣 / Bangumi / AniList
- **字幕**：
  - **OpenSubtitles REST API v1** 与 **Assrt（伪射手）** 并发搜索（普通 + SSE 流式）与安全下载 / ZIP 自动解压
- **Go 原生插件体系**：
  - 内置 Go 原生插件引擎与配置/数据持久化，提供完整 V2 对齐的内置 Vue3（Module Federation）可视化界面插件：
    - **站点数据统计**（`v1.9.7`）：站点历史趋势、增量统计、做种分布与汇总面板
    - **自动订阅助手**（`v0.2.14`，对齐 [Aqr-K](https://github.com/Aqr-K) 原项目）：多数据源规则订阅、命中历史与可视化管理界面
    - 以及站点签到、自动备份、RSS 增强、媒体库同步等内置原生插件
- **通知与安全运维**：
  - 通知渠道：**Telegram**（含入站 Bot 交互与搜索订阅）与 **WebPush**，支持 V2 通知模板、免打扰时段与失败重试
  - **MFA / OTP** 与 **Passkey / WebAuthn** 登录、`/system/env` 在线配置持久化、实时内存日志 SSE、整库流式备份/恢复、V2 SQLite 一键迁移

### 明确不纳入的范围（设计裁剪边界）

为保持纯 Go 单二进制的简洁与低资源占用，以下原版扩展项**按设计不包含**：

- **AI / LLM / Agent / MCP** 相关能力
- **Python 插件运行时**与远程 Python 插件市场（仅使用 Go 原生插件）
- **其他第三方通知渠道**（仅保留 Telegram 与 WebPush，不维护微信 / Slack / Bark / SynologyChat / VoceChat 等）
- **国产 NAS 专属影视墙**（飞牛 / 绿联 / 极空间）

## V2 对齐进度（双边实测覆盖清单）

> **对齐判定规则**：只有经过上游 Python V2（`v2.15.6`）与 Go 后端**双边实测**且 **100% 通过**的模块才标记为 `ALIGNED`（已对齐）；静态清单检查与 Go 单侧行为测试仅作为覆盖清单，统一标记为 `UNVERIFIED_INVENTORY`，**不计入已对齐**。凡对比器存在上游 V2 缺陷、闭源替身、有意兼容差异或字段归一化的域，均在 `条件/说明` 列与下方清单中显式标注（并在 `go run ./tools/v2-parity` 报告与单元测试中强制校验）。

当前实测汇总（`go run ./tools/v2-parity -v2-root <moviepilot_v2> -require-v2`）：**30/30** 个双边实测域全部 `ALIGNED`（**1,301/1,301** 用例通过，0 未记录偏差；其中 **20** 个域为 `0` 条件严格一致，**10** 个域含共 **13** 项显式登记的条件放行，详见下方清单）；另有 16 个静态/Go 单侧检查域（`273/273`）保持 `UNVERIFIED_INVENTORY`。

| 域 / 模块 | 分级 | 状态 | 双边实测用例 | 条件/说明 | 覆盖范围 |
| --- | --- | --- | --- | --- | --- |
| `transfer` | 核心引擎 | `ALIGNED` | `39/39` | `0`（严格一致） | 媒体路径识别、命名模板渲染、洗版覆盖（`never`/`size`/`always`/`latest`）、蓝光 BDMV、伴生字幕/音轨 |
| `workflow` | 核心引擎 | `ALIGNED` | `29/29` | `0`（严格一致） | 种子过滤规则、条件表达式求值、DAG 分支与汇合调度 |
| `subscription` | 核心引擎 | `ALIGNED` | `56/56` | `0`（严格一致） | 订阅匹配、季集过滤、洗版优先级梯度、订阅状态流转 |
| `search` | 核心引擎 | `ALIGNED` | `28/28` | `0`（严格一致） | 种子标题解析、搜索结果过滤、去重与排序 |
| `api` | 核心 API | `ALIGNED` | `26/26` | `2 项条件` | 基础 HTTP API 只读与响应契约 |
| `api_auth` | 全量鉴权 | `ALIGNED` | `312/312` | `0`（严格一致） | 全量在范围内 V2 HTTP 接口（312/312）鉴权分层与防水平越权（含 `/api/v2` 镜像） |
| `api_history` | Priority-1 | `ALIGNED` | `25/25` | `0`（严格一致） | 整理历史与下载历史查询、删除及关联文件/记录副作用 |
| `api_storage` | Priority-1 | `ALIGNED` | `31/31` | `1 项条件` | 本地存储浏览、建目录、重命名、删除、上传/下载（与 V2 `LocalStorage` 路径行为一致） |
| `api_transfer` | Priority-1 | `ALIGNED` | `26/26` | `1 项条件` | 手动整理（`move`/`copy`/`link`/`softlink`）、命名预览与整理队列状态 |
| `api_download` | Priority-1 | `ALIGNED` | `21/21` | `0`（严格一致） | 下载器任务查询、开始/暂停/删除（含 `delete_files` 联动）与状态对账 |
| `api_system_write` | Priority-1 | `ALIGNED` | `29/29` | `0`（严格一致） | `/system/env` 持久化、系统设置写入、定时任务触发与重启/升级接口 |
| `api_site_write` | Priority-1 | `ALIGNED` | `22/22` | `1 项条件` | 站点增删改、优先级/开关更新、CookieCloud 同步与索引器配置写入 |
| `api_users_mfa` | Priority-1 | `ALIGNED` | `98/98` | `0`（严格一致） | 登录令牌（含连续 6 次输错密码/OTP 后仍正常登录）、票据兑换、用户 CRUD/头像/权限、TOTP MFA 与 Passkey/WebAuthn（25 个接口 + 落库状态） |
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
| `bg_subscribe_refresh_rss` | Background | `ALIGNED` | `13/13` | `1 项条件` | 生产运行时 `subscriptionflow.RSSHandler` + `downloadflow` 订阅 RSS 轮询、自动匹配、洗版梯度升级、下载提交与状态收敛闭环 |
| `bg_delete_linkage` | Background | `ALIGNED` | `18/18` | `0`（严格一致） | `app.go` 生产装配 `DownloadDeleteLinkage`（qBittorrent + Transmission）整理历史删除 → 源文件/下载任务联动清理（含 `move` 模式删种判定与下载中删除联动） |
| `bg_site_sync` | Background | `ALIGNED` | `13/13` | `1 项条件` | 生产运行时 `site_signin` 与 `site_userdata_refresh` 站点连通性/签到检测、NexusPHP 用户数据解析落库、统计更新及低分享率/未读消息通知副作用 |
| `bg_mediaserver_sync` | Background | `ALIGNED` | `38/38` | `0`（严格一致） | 生产运行时 `mediaserver_sync` Emby / Jellyfin 媒体库全量同步、增量入库更新与下架条目清理闭环 |

> **不纳入对比范围（45 个原版接口，共 357 个 V2 接口中的裁剪边界）**：AI / LLM / Agent / MCP（31 个）+ AI 辅助路由（3 个）+ Python 插件市场（6 个）+ 非 Telegram / WebPush 第三方通知渠道（5 个），其余 **312/312** 个在范围内接口与 5 类后台核心业务流均已完成双边实测对齐。
>
> **关于静态清单域与 V2 闭源组件说明**：16 个静态/Go 单侧检查域（`273/273`，含 `behavior_*`、事件/动作/设置清单及 20 种站点 Schema 清单）仍严格标记为 `UNVERIFIED_INVENTORY` 以区分双边实测证据；上游开源 `moviepilot_v2` 仓库不包含闭源 `app.helper.sites`（`SitesHelper`），相关探针仅对该闭源索引表注入确定性夹具桩，实际解析与执行均直接运行上游开源的 `SiteChain`、`IndexerModule`、`NexusPhpSiteUserInfo` 及各业务 Chain/FastAPI 路由。

### 带条件一致 / 放行差异清单

下表与 [`tools/v2-parity/coverage.go`](tools/v2-parity/coverage.go) 中的 `documentedParityConditions()` 一一对应，并由 `TestDocumentedParityConditions` 持续校验每条记录的域、分类与源码行号引用（共 **14** 项）：

#### 1. 上游 V2 缺陷（`UPSTREAM_V2_BUG`，4 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api` | `cookiecloud:get_missing_uuid` | `diff_api.go:610` | `app/api/servcookie.py:107` 调用 `anyio.Path.exists()` 缺少 `await`，触发 `FileNotFoundError`（HTTP 500） | 返回 HTTP 404 `{"success":false,"message":"Item not found","data":null}` | 已确认的上游 `v2.15.6` 漏 `await` 缺陷；Go 按原版 108 行意图返回 404 |
| `api_storage` | `storage:qrcode_local`, `storage:check_local` | `diff_api_files.go:1479` | `filemanager/__init__.py:197,217` 返回 `None` 导致 `storage.py:34,66` 解包崩溃（HTTP 500） | 返回 HTTP 200 `{"success":false,"message":"..."}`，与 `/storage/auth_url/local` 一致 | 已确认的上游 `v2.15.6` `None` 解包缺陷 |
| `api_mediaserver` | `mediaserver:exists_local_tv_season_hit` | `diff_api_msg_ms.go:2350` | `app/db/mediaserver_oper.py:126` 用 `int` 季号查 JSON 字符串键 `seasoninfo`，误判 `success=false` | 统一键类型命中季信息，返回 `success=true` 及 `data.item.id="emby-series-1"` | 已确认的上游 `v2.15.6` JSON 键 `int` vs `str` 缺陷 |
| `api_mediaserver` | `plex:refresh_library_by_items_multi_folder` | `coverage.go:130` | `app/modules/plex/plex.py:475-478` 将 `return None` 写在 `for` 循环体内，一次整理涉及多个文件夹时仅刷新第一个文件夹，其余被跳过 | `internal/mediaserver/plex/client.go` `RefreshPaths` 按 `(sectionKey, parentDir)` 去重后逐个刷新所有命中的文件夹（任一路径未命中时回落为全库刷新） | 已确认的上游 `v2.15.6` 循环内提前 `return` 缺陷 |

#### 2. 原版闭源模块替身（`CLOSED_SOURCE_V2_STUB`，5 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api_site_write` | `site_write:*`（CookieCloud 同步与认证站点表） | `diff_api_ops.go:1565` | `probe_api_ops.py` 仅对闭源 `SitesHelper` 注入确定性夹具索引表，实际执行开源 `site.py` 与 `CookieCloudChain` | 真实站点写接口与 CookieCloud 同步对接同一夹具索引与本地伪造服务 | 上游开源仓不含闭源 `app.helper.sites` |
| `api_search` | `search:title_*`, `search:media_*` | `diff_api_search_media.go:1412` | `probe_api_search_media.py` 注入确定性 `SitesHelper` 夹具指向本地伪造 NexusPHP 服务 | 通过本地测试适配器访问同一 `127.0.0.1` 伪造 NexusPHP 响应 | 上游 `SitesHelper` 闭源且 Go 生产索引器拦截私网回环，双边解析完全一致的 HTML |
| `api_site_read` | `site_read:auth_sites, supporting, category_supported, resource_*` | `diff_api_dash_site.go:2355` | `probe_api_dash_site.py` 注入确定性 `SitesHelper` 夹具，真实执行开源 `SiteChain`/`SiteSpider` | 真实 Go 内置站点目录与 `NexusPHPAdapter` 解析同一响应 | 上游 `SitesHelper` 闭源；夹具仅提供站点元数据 |
| `bg_subscribe_refresh_rss` | `bg_subscribe_refresh_rss`（V2 RSS 站点索引） | `diff_bg_sub_rss.go:1931` | `probe_bg_pipelines.py` 为闭源 `SitesHelper` 提供夹具元数据，真实执行 `SubscribeChain.refresh` | 真实生产 `subscriptionflow.NewRSSHandler` + `downloadflow.Handler` 对接同一伪造 RSS 与 qBittorrent | 闭源 `SitesHelper` 仅提供站点元数据，RSS 解析/洗版/下载提交严格双边一致 |
| `bg_site_sync` | `harness:live_nexusphp_traffic` | `diff_bg_sync.go:1728` | `probe_bg_sync.py` 注入 `SitesHelper` 夹具，真实执行 `SiteChain.test` 与 `NexusPhpSiteUserInfo` 解析 | 真实 Go `site_signin` 与 NexusPHP 用户数据解析器访问同一伪造站 | 闭源 `SitesHelper` 缺席开源仓；实现双边真实 HTML 解析与通知比对 |

#### 3. 已知有意兼容差异（`INTENTIONAL_COMPAT_DIFF`，3 项——仅 AI 裁剪边界 2 类接口）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api` | `workflow:event_types` | `diff_api.go:699` | 返回包含 AI 事件（`agent.*`） | 按设计不包含 `agent.*`，其余全部事件与标题严格一致 | Go 设计裁剪边界明确不含 AI/Agent |
| `api_workflow` | `wf:event_types` | `diff_api_sub_wf.go:3711` | 包含 AI 事件（`agent.*`） | 不包含 `agent.*`，其余事件完全一致 | Go 设计裁剪边界不含 AI/Agent |
| `api_search` | `search:recommend_disabled` | `diff_api_search_media.go:2106` | `/search/recommend` 为 AI Agent 推荐接口（未启用时关闭） | 按设计返回 HTTP 200 `Response{success:false}` | AI/Agent 能力不纳入 Go 范围 |

#### 4. 测试夹具与字段归一化（`HARNESS_NORMALIZATION`，2 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api_transfer` | `transfer:episode_format_recommend_dir` | `diff_api_files.go:1820` | 推荐含 `{ep}` 占位符的集数提取模板 | 校验返回包含 `{ep}` 的等效模板与非空 `sample_file` | 同一目录存在多种合法集数提取模板表达 |
| `api_search` | `search:title_hit, media_tmdb_hit, last_*` | `diff_api_search_media.go:1922` | 返回完整 `Context` 字典（`meta_info`、`torrent_info`、`media_info`）；`/search/title` 与 `/search/media/{id}` 的 `MetaBase.to_dict()` 含 `_` 前缀 Python 内部字段 | `/search/last` 对 `meta_info` 执行全 34 键严格比对，其余搜索接口校验 34 键公开 `MetaInfo` 与核心 `torrent_info` / 10 项 `media_info` 字段 | 搜索结果聚焦核心契约；完整 58/68 键 `MediaInfo` 在 `api_media` 与 `api_recommend_discover` 严格校验 |

### 非单次接口对比项排查（对照 V2 `v2.15.6`）

除上述双边接口实测外，对照上游 V2 `v2.15.6`（`app/core/config.py`、`app/scheduler.py`、`app/utils/http.py`、`app/helper/*`、`app/modules/*` 等）逐类排查了单次请求对比不易覆盖的运行时行为（频率限制与锁定、超时与重试、缓存、配置默认值、数量上限、定时任务）。发现的偏离默认值与首轮调度延迟已全部改回原版；仅保留 Go 运行时架构固有差异（如连接池/协程并发模型、River 队列表补偿扫描与显式可配的防 OOM 上限）：

| 类别 / 项目 | V2 的值 | Go 版的值 | 是否一致 |
| --- | --- | --- | --- |
| **频率限制与锁定** — 登录 / MFA 失败锁定 | 无失败计数与 429 锁定，输错始终返回原错误 | 无失败计数与 429 锁定（已移除防爆破，记入第二阶段待办；已补连续 6 次失败 + 第 7 次成功双边用例） | 一致 |
| **频率限制与锁定** — 其他 HTTP 接口限流 | 无接口级速率限制 | 无接口级速率限制 | 一致 |
| **频率限制与锁定** — 元数据请求节流与失败退避 | TMDB 仅在 HTTP 429 时按 `Retry-After` 休眠；豆瓣 / Bangumi 无熔断退避 | 默认 `0` 关闭最小间隔与失败退避（已从 `100ms`/`30s` 改回；可通过 `MOVIEPILOT_METADATA_MIN_INTERVAL` / `MAX_BACKOFF` 按需开启） | 一致 |
| **频率限制与锁定** — 外部并发上限 | 线程池 `50`（大内存 `100`）；`httpx` 默认连接池上限 `40` | `SearchWorkers=8`、`MetadataWorkers=12`、`OrganizeWorkers=4`、Emby 并发 `4`、下载器单连接串行查询（`MaxConnsPerHost=4`） | 否（Go 协程池架构差异） |
| **超时与重试** — 站点请求 | 单站默认 `15s`（RSS `30s`、用户数据 `60s`）；幂等 GET 断连自动重试 1 次 | 单站默认 `15s`（客户端上限 `30s`），无隐式断连重试 | 基本一致（无隐式重试） |
| **超时与重试** — 下载器（qBittorrent / Transmission） | qB `timeout=(15, 60)`、`get_files` 最多重试 5 次（间隔 `1s`）；TR `60s` | 下载器默认 `60s`（已从 `30s` 改回，`MOVIEPILOT_DOWNLOADER_TIMEOUT` 可调）；qB `torrentFilesRetryTimes=5` × `1s` | 一致 |
| **超时与重试** — 媒体服务器（Emby / Jellyfin / Plex） | Emby / Jellyfin `20s`（部分 `10s`）+ GET 断连重试 1 次；Plex `30s` | Emby / Jellyfin 默认 `20s` + GET 最多重试 1 次（共 2 次尝试）；Plex 默认 `30s`（均已按 V2 逐个对齐） | 一致 |
| **超时与重试** — 元数据（TMDB / 豆瓣）与图片代理 | TMDB `15s`、豆瓣 `20s`；图片代理 `20s` | `MetadataTimeout=15s`（已从 `10s` 改回）、图片代理 `20s`（已从 `15s` 改回） | 一致 |
| **缓存** — 元数据识别缓存 TTL（`META_CACHE_EXPIRE`） | 默认 `0`（自动：`24h`，`BIG_MEMORY_MODE=True` 时 `72h`） | 默认 `0`（自动：`24h`，`BIG_MEMORY_MODE=True` 时 `72h`；`MetadataCacheTTL` 已从 `12h` 改回 `24h`） | 一致 |
| **缓存** — 图片代理浏览器与磁盘缓存 | `Cache-Control: public, max-age=604800`（7 天）；磁盘按 `GLOBAL_IMAGE_CACHE_DAYS=7` 天过期 | `Cache-Control: public, max-age=604800`（已从 `86400` 改回）；磁盘按 `GLOBAL_IMAGE_CACHE_DAYS=7` 天过期 | 一致 |
| **缓存** — 登录壁纸缓存 TTL | `3600s`（60 分钟，`WallpaperHelper`） | `60m`（已从 `30m` 改回） | 一致 |
| **缓存** — 种子缓存上限 | 按站点每站最多 `100` 条（大内存 `200` 条） | 按站点每站最多 `100` 条（`BIG_MEMORY_MODE=true` 时 `200` 条），查询、匹配与清理均按每站上限执行 | 一致 |
| **缓存** — 不缓存站点键（`NO_CACHE_SITE_KEY`） | `"m-team"` | `"m-team"`（已从 `""` 改回） | 一致 |
| **配置默认值** — JWT 令牌有效期 | `ACCESS_TOKEN_EXPIRE_MINUTES = 60 * 24 * 8`（8 天） | `192h`（8 天，已从 `24h` 改回） | 一致 |
| **配置默认值** — 站点/订阅/整理布尔与数值项 | `SITE_MESSAGE=True`、`LOCAL_EXISTS_SEARCH=True`、`DOWNLOAD_SUBTITLE=True`、`MAX_SEARCH_NAME_LIMIT=3`、`TRANSFER_THREADS=1`、`PASSKEY_REQUIRE_UV=True` | 均已与 V2 逐项对齐（原 Go 版曾为 `false`/`5`/`2`） | 一致 |
| **配置默认值** — 数据清理保留天数 | 消息 `90` / 下载 `180` / 站点数据 `180` / 整理 `1095` 天 | `90` / `180` / `180` / `1095` 天（已从 `30`/`30`/`30`/`0` 改回） | 一致 |
| **配置默认值** — 扩展名与安全白名单列表 | `RMT_AUDIOEXT` 38 项、`DOWNLOAD_TMPEXT=[".!qb",".part"]`、`RENAME_FORMAT_S0_NAMES=["Specials","SPs"]`、`SECURITY_IMAGE_SUFFIXES` 7 项、`SECURITY_IMAGE_DOMAINS` 16 个默认域名 | 均已与 V2 逐项对齐（原 Go 版曾缺少音频扩展名、默认域名为空等） | 一致 |
| **数量上限** — 用户密码长度下限 | `6–50` 位（至少含字母/数字/特殊字符两种） | `6–50` 位（已从 `8–50` 改回，文案同步对齐） | 一致 |
| **数量上限** — 列表分页默认条数 | 历史 `30`、消息 `20`、分享/热门订阅 `30`、元数据搜索每页 `20` | 历史 `30`、消息 `20`、分享/热门订阅 `30`、元数据搜索 `20` | 一致 |
| **数量上限** — 请求体 / 响应体 / 头像 / 图片代理大小 | FastAPI / httpx 无固定上限；头像无大小限制 | 全局请求体 `4 MiB`（`MOVIEPILOT_MAX_REQUEST_BODY` 可调）、外部响应体 `8 MiB`、图片代理 `10 MiB`、头像 `2 MiB` | 否（Go 防 OOM 上限，请求/响应体可配） |
| **数量上限** — 实时日志缓冲 | 从磁盘尾部 `100 KiB` 取最后 `max(length, 50)` 行 | 内存环形缓冲保留最近 `2000` 行 | 否（内存缓冲 vs 磁盘尾读） |
| **定时任务** — 核心同步与刷新周期 | `mediaserver_sync` `6h`（+10m）、`new_subscribe_search` `5m`、`subscribe_tmdb` `6h`、`subscribe_search` `24h`（默认关）、`subscribe_follow` `1h`、`sitedata_refresh` `6h`、`random_wallpager` `30m` | 全部执行周期一致；`cookiecloud`（+5m）、`random_wallpager`（+1s）、`recommend_refresh`（+5s）、`subscribe_calendar_cache`（+2m）首次触发延迟已全部改回原版 | 一致 |
| **定时任务** — 订阅刷新（`subscribe_refresh`） | `spider` 模式启动时从 07:00 起累加 20–40m 随机生成最多 32 个固定时/分（不跨午夜），每日沿用，重启或 `CONFIG_WATCH` 项变更时重建；`rss` 模式按 `SUBSCRIBE_RSS_INTERVAL`（默认 30m，最低 5m）固定轮询 | `spider` 模式完全复刻 V2 累加规则与固定时/分复用，重启或 `CONFIG_WATCH` 项变更时重新生成；`rss` 模式按 `SUBSCRIBE_RSS_INTERVAL` 固定轮询；`/dashboard/schedule` 展示与 V2 一致 | 一致 |
| **定时任务** — 整理扫描与数据清理 | 整理 `5m`；数据清理每日 `03:30` | 下载对账与整理扫描由 River 每 `1m` 驱动（另含静默 outbox 补偿扫描，不暴露在 `/dashboard/schedule`）；数据清理按启动起每 `24h` | 否（River 周期调度架构差异） |

## 快速开始

### Docker Compose 部署（推荐）

```powershell
Copy-Item .env.example .env      # 按注释填写 POSTGRES_PASSWORD、MOVIEPILOT_IMAGE 及密钥
docker compose pull
docker compose up -d
```

生产 `compose.yaml` 不在宿主机构建镜像，`MOVIEPILOT_IMAGE` 缺失时会直接报错；建议使用发布镜像或其
`ghcr.io/...@sha256:...` digest，回滚时切回上一份已验收的 digest。首次启动会自动执行数据库迁移，
启动后访问 `http://localhost:3000`。

### 本地开发与 Docker Desktop 调试

```powershell
.\scripts\dev\up.ps1            # 构建并后台启动 postgres + redis + 应用
.\scripts\dev\up.ps1 -Logs      # 前台启动，直接查看日志
.\scripts\dev\up.ps1 -Recreate  # 修改 Go 代码后重新构建并重建应用容器
.\scripts\dev\up.ps1 -Down      # 停止（保留数据卷）
```

开发环境默认管理员账号为 `admin` / `moviepilot-dev`（可通过 `-BootstrapPassword` 覆盖）。也可以直接运行源码（注意 `MOVIEPILOT_ENV` 默认已改为 `production`，本地开发需显式设置 `MOVIEPILOT_ENV=development`）：

```powershell
$env:MOVIEPILOT_ENV='development'
$env:MOVIEPILOT_DATABASE_URL='postgres://moviepilot:<密码>@127.0.0.1:5432/moviepilot?sslmode=disable'
go run ./cmd/moviepilot-go
```

未配置外部服务时程序仍能正常启动，`/readyz` 会明确报告各依赖的就绪状态。

## 配置说明

配置优先级：**进程环境变量 > `CONFIG_DIR/app.env`（默认 `config/app.env`）> 内置默认值**。
`KEY=` 空值视为未设置，不会覆盖文件内已有值；在 Web 端「设定」里修改的配置项同样会持久化写回 `app.env`。

| 变量 | 说明 |
| --- | --- |
| `MOVIEPILOT_ENV` | 运行环境，默认 **`production`**（安全优先）。`production` 下强制要求下述 5 项必填配置；本地开发请显式设为 `development` |
| `MOVIEPILOT_DATABASE_URL` | PostgreSQL DSN，生产必需 |
| `MOVIEPILOT_MASTER_KEY` | 敏感配置加密主密钥（生产必需，且长度 **≥ 16 字节**）。**首次录入站点凭据后不可更换**，否则已加密的 Cookie/API Key 无法解密 |
| `MOVIEPILOT_JWT_SECRET` | 生产必需；开发环境缺省时生成进程级临时密钥（重启后旧令牌失效） |
| `MOVIEPILOT_RESOURCE_SECRET` | 生产必需的资源下载令牌密钥 |
| `MOVIEPILOT_BOOTSTRAP_PASSWORD` | 首次启动初始化管理员密码，生产必需；开发环境默认 `moviepilot-dev` |
| `MOVIEPILOT_HTTP_ADDR` | HTTP 监听地址，默认 `:3000` |
| `MOVIEPILOT_FRONTEND_DIR` | 前端静态目录，默认 `web/dist` |
| `MOVIEPILOT_REDIS_URL` | 可选，Redis 缓存地址 |
| `MOVIEPILOT_PROXY_HOST` / `HTTP_PROXY` | 可选，元数据与启用代理的站点出口代理（支持在 Web 端 `设定 → 系统` 热更新） |
| `MOVIEPILOT_TMDB_TOKEN` / `MOVIEPILOT_DOUBAN_API_KEY` / `MOVIEPILOT_DOUBAN_SECRET_KEY` | 元数据来源；Bangumi、AniList 免配置 |
| `MOVIEPILOT_TVDB_API_KEY` / `MOVIEPILOT_TVDB_API_PIN` / `MOVIEPILOT_FANART_API_KEY` / `MOVIEPILOT_FANART_LANG` | 可选，TheTVDB v4 与 Fanart.tv v3 刮削/艺术图补全（默认语言 `zh,en`） |
| `MOVIEPILOT_STORAGE_SMB_*` / `MOVIEPILOT_STORAGE_ALIPAN_*` / `MOVIEPILOT_STORAGE_U115_*` | 可选，SMB / 阿里云盘 / 115 网盘配置（也支持在 Web 端 `设定 → 存储` 在线配置或扫码登录并加密落库） |
| `MOVIEPILOT_OPENSUBTITLES_API_KEY` / `MOVIEPILOT_ASSRT_TOKEN` / `MOVIEPILOT_SUBTITLE_LANGS` | 可选，字幕搜索与下载源配置（默认语言 `zh-cn,zh-tw,en`） |
| `MOVIEPILOT_BACKUP_TEMP_DIR` | 备份临时目录，默认系统临时目录 |
| `MOVIEPILOT_TIMEZONE` | 时间字符串时区，默认 `Asia/Shanghai` |

站点 `config` 里的 `cookie`、`apikey`、`passkey`、`token`、`secret` 等敏感字段不会明文写入 JSONB，
统一由主密钥加密存于 `sites.secrets`；编辑站点时未提交或为 `null` 的敏感字段会自动保留旧值。

## 备份、恢复与从 V2 迁移

```powershell
# 备份：管理员会话下流式导出整库 tar.gz
curl.exe -H "Authorization: Bearer <token>" -o backup.tar.gz http://localhost:3000/api/v1/system/backup

# 恢复：仅恢复两边都存在的表，需显式确认
curl.exe -X POST -H "Authorization: Bearer <token>" --data-binary "@backup.tar.gz" `
  "http://localhost:3000/api/v1/system/restore?confirm=true"
```

备份走 PostgreSQL `COPY` 流式导出，包含 `manifest.json`（表清单、Schema 版本、导出时间、`app_version`），跳过 River 运行时队列表；恢复在单事务内按外键拓扑顺序重置并修正自增序列。

从原版 MoviePilot V2（SQLite）迁移时使用内置子命令，建议先只读试运行：

```bash
moviepilot-go migrate-v2 --db /path/to/moviepilot.db --dry-run   # 打印每张表的映射结果
moviepilot-go migrate-v2 --db /path/to/moviepilot.db             # 写库前自动整库备份
```

自动导入用户（兼容 bcrypt 密码摘要）、系统设置、订阅、站点用户数据与站点统计；重复执行幂等，源库始终只读。
订阅默认导入为 **暂停**，确认无误后可用 `--resume` 或在界面手工恢复。

## 登录与安全

- 登录鉴权（`POST /api/v1/login/access-token`）与 V2 原版保持一致，不设失败锁定或 429 限流（登录防爆破统一延期至第二阶段与前端协同落地）。
- 支持 TOTP MFA 两步验证与 Passkey / WebAuthn 无密码登录。

## 第二阶段待办

第一阶段以与原版 MoviePilot V2 `v2.15.6`（及官方前端 `v2.15.6`）行为完全一致为原则，以下 7 项安全加固与增强统一延期至第二阶段协同落地：

1. **站点只读接口凭据脱敏**：当前站点列表/详情接口（`GET /api/v1/site/`、`GET /api/v1/site/{siteid}` 等）按 V2 原版明文返回 `cookie`、`apikey`、`token`，以兼容原版前端的站点备份导出与站点编辑表单（存储层 `sites.secrets` 仍维持加密落库，保存时 `null` 保留原值）。第二阶段连同前端改造为默认脱敏显示、按需显式查看或加密导出。
2. **`GET /api/v1/mfa/status/{username}` 鉴权收敛**：当前按 V2 原版保持公开免登录访问。第二阶段结合登录流程改造，收敛为仅允许本人或超级管理员查询（或由登录步骤内部协商），避免未认证的用户名与 MFA 状态枚举。
3. **本地存储根目录沙箱与根目录删除防护**：当前按 V2 `LocalStorage` 行为不限制 `../` 越出根目录及 `.` 根目录删除。第二阶段在明确可配置根目录白名单与前端交互提示后，统一重新启用路径沙箱校验并禁止删除根目录。
4. **图片代理拦截响应状态码显式化**：当前保留与 V2 一致的域名白名单、私网/SSRF 与图片内容校验，拦截或失败时按 V2 返回 HTTP `200` + `null`（合法图片与 V2 一致返回 `X-Content-Type-Options: nosniff`）。第二阶段连同前端图片占位/错误处理改为返回显式 HTTP `4xx`/`502` 错误语义。
5. **登录失败锁定（防爆破）**：原版 V2 `v2.15.6` 无登录/两步验证失败计数与锁定，原版前端 `v2.15.6` 亦未处理 HTTP `429` / `Retry-After` 锁定提示。第一阶段已移除登录防爆破与 `X-Forwarded-For` 内网可信源判断；第二阶段连同前端倒计时锁定提示与反向代理信任配置一起重新落地。
6. **已删除/已停用用户的令牌全接口实时吊销**：原版 V2 `v2.15.6` 的约 112 个 `verify_token` 接口仅校验 JWT 签名与有效期、不查用户表（已删除或已停用用户的未过期令牌仍放行），且 `get_current_active_superuser` 未校验 `is_active`。第一阶段按 V2 逐档对齐，仅在需要当前用户的接口实时拦截；第二阶段统一为全接口检查账号存在与启用状态（或引入令牌版本/吊销表）。
7. **Plex 共享好友/家庭成员账号辅助认证支持**：原版 V2 `v2.15.6`（`app/modules/plex/plex.py:66-85`）在辅助认证时仅拿用户自己的 `plex.tv` `authToken` 直连本机 Plex 服务器，共享服务器给好友/家庭成员时直连可能返回 `401`。第一阶段按 V2 严格保持直连校验不放行；第二阶段再作为显式配置开关评估是否通过 `/api/v2/resources` 换取共享服务器令牌放行。

## 版本注入

版本号在构建期通过 `-ldflags` 注入，不写死在源码中：

```powershell
go build -ldflags "-X github.com/moviepilot-go/moviepilot-go/internal/version.Version=v1.2.3 -X github.com/moviepilot-go/moviepilot-go/internal/version.Commit=a1b2c3d -X github.com/moviepilot-go/moviepilot-go/internal/version.BuildDate=2026-12-09T10:00:00Z" -o moviepilot-go ./cmd/moviepilot-go
.\moviepilot-go version
```

镜像构建支持 `--build-arg VERSION/COMMIT/BUILD_DATE`，启动日志与备份 manifest 共用同一版本信息。

## 升级与回滚

1. **先备份**：通过管理端导出整库备份包，或直接备份 PostgreSQL 数据卷。
2. **更新镜像**：更新 `.env` 中的 `MOVIEPILOT_IMAGE`，执行 `docker compose pull && docker compose up -d`；迁移失败会直接退出而非半启动。
3. **保持密钥不变**：`MOVIEPILOT_MASTER_KEY`、`MOVIEPILOT_JWT_SECRET`、`MOVIEPILOT_RESOURCE_SECRET` 升级前后必须一致。
4. **回滚**：切回上一版镜像 digest 即可；若新版本包含不可逆 Schema 变更，使用第 1 步备份恢复。

### 破坏性变更与迁移说明（`449b2c0` 起）

从 `449b2c0` 之前的版本升级时，请特别确认以下两项安全默认值变更：

1. **`MOVIEPILOT_ENV` 默认值改为 `production`（fail-closed）**
   - 未设置 `MOVIEPILOT_ENV` 时不再回落为 `development`，启动时强制校验以下 **5 项必填环境变量**，缺失或不符合要求将直接拒绝启动：
     - `MOVIEPILOT_DATABASE_URL`（PostgreSQL 连接串）
     - `MOVIEPILOT_JWT_SECRET`（登录 JWT 签名密钥）
     - `MOVIEPILOT_RESOURCE_SECRET`（资源访问令牌/Cookie 签名密钥）
     - `MOVIEPILOT_MASTER_KEY`（敏感凭据加密主密钥，长度 **≥ 16 字节**，推荐 ≥ 32 字节随机串）
     - `MOVIEPILOT_BOOTSTRAP_PASSWORD`（首次初始化管理员密码）
   - 若仅用于本地开发调试，请显式设置 `MOVIEPILOT_ENV=development`（仍会自动填充默认开发 DSN、随机临时密钥与默认管理员密码 `moviepilot-dev`）。
2. **移除硬编码开发主密钥 `moviepilot-dev-master-key-change-me`**
   - 此前未设置 `MOVIEPILOT_MASTER_KEY` 的旧部署会隐式使用写死在源码中的 `moviepilot-dev-master-key-change-me` 加密站点 Cookie / API Key / Passkey / Token 等敏感凭据（`sites.secrets` 等）。
   - 该硬编码常量已彻底移除：生产模式下必须显式配置 `MOVIEPILOT_MASTER_KEY`（≥ 16 字节）；显式 `MOVIEPILOT_ENV=development` 且未设主密钥时，改为在 `CONFIG_DIR/.dev_master_key` 自动生成并持久化独立随机密钥。
   - **此前依赖旧硬编码主密钥的存量部署**升级时可按需二选一：
     - **方案 A — 切换为新强随机主密钥并重存凭据（推荐）**：生成新的随机 `MOVIEPILOT_MASTER_KEY`（≥ 16 字节，如 `openssl rand -hex 32`），升级启动后在 Web 端「站点管理」重新保存各站点的 Cookie / API Key / Passkey / Token（或通过 CookieCloud 重新同步；如有网盘/存储加密凭据一并重新保存）。
     - **方案 B — 显式指定旧主密钥保持历史密文可读（临时兼容过渡）**：在 `.env` 或环境变量中显式设置 `MOVIEPILOT_MASTER_KEY=moviepilot-dev-master-key-change-me` 以继续解密历史凭据。注意该字符串曾公开存在于源码历史中，仅建议用于平滑过渡，生产环境请尽快按方案 A 轮换为独立随机密钥。

## 开发与校验

```powershell
go vet ./...
go build ./...
go test ./...                                  # 单元与契约测试
go test -tags integration ./internal/database  # 需 MOVIEPILOT_TEST_DATABASE_URL
.\scripts\run-postgres-integration.ps1         # 起测试库并跑集成测试
```

架构边界由 `internal/architecture` 测试强制约束：`database/sql` 仅允许 `internal/database` 导入，Goose 归 `internal/database`，River 归 `internal/jobs`，go-redis 归 `internal/cache`，`httpapi` 仅由 `internal/app` 统一装配。

## 许可与致谢

本项目以 **GPL-3.0** 发布（见 [LICENSE](LICENSE)），与上游 [MoviePilot](https://github.com/jxxghp/MoviePilot)（jxxghp，GPL-3.0）保持一致；
随包分发的 `web/dist` 来自 MoviePilot-Frontend `v2.15.6`（同为 GPL-3.0），第三方组件与来源见 [NOTICE](NOTICE)。分发二进制时请遵循 GPL-3.0 第 6 条提供源码或获取途径。

感谢 MoviePilot 作者 jxxghp、自动订阅助手作者 [Aqr-K](https://github.com/Aqr-K) 以及所有上游项目贡献者。
