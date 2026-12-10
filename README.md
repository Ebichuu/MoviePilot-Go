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
  - **MFA / OTP** 与 **Passkey / WebAuthn** 登录、登录防爆破限流、`/system/env` 在线配置持久化、实时内存日志 SSE、整库流式备份/恢复、V2 SQLite 一键迁移

### 明确不纳入的范围（设计裁剪边界）

为保持纯 Go 单二进制的简洁与低资源占用，以下原版扩展项**按设计不包含**：

- **AI / LLM / Agent / MCP** 相关能力
- **Python 插件运行时**与远程 Python 插件市场（仅使用 Go 原生插件）
- **其他第三方通知渠道**（仅保留 Telegram 与 WebPush，不维护微信 / Slack / Bark / SynologyChat / VoceChat 等）
- **国产 NAS 专属影视墙**（飞牛 / 绿联 / 极空间）

## V2 对齐进度（双边实测覆盖清单）

> **对齐判定规则**：只有经过上游 Python V2（`v2.15.6`）与 Go 后端**双边实测**且 **100% 通过**的模块才标记为 `ALIGNED`（已对齐）；静态清单检查与 Go 单侧行为测试仅作为覆盖清单，统一标记为 `UNVERIFIED_INVENTORY`，**不计入已对齐**。凡对比器存在安全加固、上游 V2 缺陷、闭源替身、有意兼容差异或字段归一化的域，均在 `条件/说明` 列与下方清单中显式标注（并在 `go run ./tools/v2-parity` 报告与单元测试中强制校验）。

当前实测汇总（`go run ./tools/v2-parity -v2-root <moviepilot_v2> -require-v2`）：**30/30** 个双边实测域全部 `ALIGNED`（**1,282/1,282** 用例通过，0 未记录偏差；其中 **11** 个域为 `0` 条件严格一致，**19** 个域含共 **36** 项显式登记的条件放行，详见下方清单）；另有 16 个静态/Go 单侧检查域（`273/273`）保持 `UNVERIFIED_INVENTORY`。

| 域 / 模块 | 分级 | 状态 | 双边实测用例 | 条件/说明 | 覆盖范围 |
| --- | --- | --- | --- | --- | --- |
| `transfer` | 核心引擎 | `ALIGNED` | `39/39` | `0`（严格一致） | 媒体路径识别、命名模板渲染、洗版覆盖（`never`/`size`/`always`/`latest`）、蓝光 BDMV、伴生字幕/音轨 |
| `workflow` | 核心引擎 | `ALIGNED` | `29/29` | `0`（严格一致） | 种子过滤规则、条件表达式求值、DAG 分支与汇合调度 |
| `subscription` | 核心引擎 | `ALIGNED` | `56/56` | `0`（严格一致） | 订阅匹配、季集过滤、洗版优先级梯度、订阅状态流转 |
| `search` | 核心引擎 | `ALIGNED` | `28/28` | `0`（严格一致） | 种子标题解析、搜索结果过滤、去重与排序 |
| `api` | 核心 API | `ALIGNED` | `26/26` | `3 项条件` | 基础 HTTP API 只读与响应契约 |
| `api_auth` | 全量鉴权 | `ALIGNED` | `312/312` | `2 项条件` | 全量在范围内 V2 HTTP 接口（312/312）鉴权分层与防水平越权（含 `/api/v2` 镜像） |
| `api_history` | Priority-1 | `ALIGNED` | `25/25` | `1 项条件` | 整理历史与下载历史查询、删除及关联文件/记录副作用 |
| `api_storage` | Priority-1 | `ALIGNED` | `31/31` | `3 项条件` | 本地存储浏览、建目录、重命名、删除、上传/下载与路径穿越防护 |
| `api_transfer` | Priority-1 | `ALIGNED` | `26/26` | `1 项条件` | 手动整理（`move`/`copy`/`link`/`softlink`）、命名预览与整理队列状态 |
| `api_download` | Priority-1 | `ALIGNED` | `21/21` | `0`（严格一致） | 下载器任务查询、开始/暂停/删除（含 `delete_files` 联动）与状态对账 |
| `api_system_write` | Priority-1 | `ALIGNED` | `29/29` | `2 项条件` | `/system/env` 持久化、系统设置写入、定时任务触发与重启/升级接口 |
| `api_site_write` | Priority-1 | `ALIGNED` | `22/22` | `1 项条件` | 站点增删改、优先级/开关更新、CookieCloud 同步与索引器配置写入 |
| `api_users_mfa` | Priority-1 | `ALIGNED` | `79/79` | `3 项条件` | 登录令牌、票据兑换、用户 CRUD/头像/权限、TOTP MFA 与 Passkey/WebAuthn（25 个接口 + 落库状态） |
| `api_subscribe` | Priority-2 | `ALIGNED` | `68/68` | `1 项条件` | 订阅 CRUD、状态/复位、历史、用户/媒体订阅、热门/分享/关注/复用、Seerr 与权限校验 |
| `api_workflow` | Priority-2 | `ALIGNED` | `42/42` | `2 项条件` | 工作流 CRUD、启用/暂停/重置、DAG 执行、事件/动作元数据、分享/复用与权限校验 |
| `api_search` | Priority-2 | `ALIGNED` | `18/18` | `3 项条件` | 标题/媒体/TMDB/豆瓣搜索、最近搜索结果缓存与站点过滤查询 |
| `api_media` | Priority-2 | `ALIGNED` | `52/52` | `1 项条件` | 媒体识别、详情/季集/演职员、本地刮削、TMDB/豆瓣/Bangumi 与字幕查询接口 |
| `api_message_webhook` | Priority-2 | `ALIGNED` | `32/32` | `0`（严格一致） | Web/Telegram 消息收发、通知设置与历史、WebPush 订阅/410 清理及 Emby/Jellyfin/Plex Webhook |
| `api_mediaserver` | Priority-2 | `ALIGNED` | `28/28` | `2 项条件` | 媒体服务器列表/媒体库、最近入库、继续观看、入库确认、播放链接与条目同步接口 |
| `api_dashboard` | Priority-2 | `ALIGNED` | `24/24` | `0`（严格一致） | 仪表板统计、资源占用（CPU/内存/网络/存储）、下载器概况、日程进度与整理趋势（含 `2` 令牌接口） |
| `api_site_read` | Priority-2 | `ALIGNED` | `31/31` | `2 项条件` | 站点列表/详情/图标/统计/用户数据、站点分类/资源浏览、认证与支持列表只读接口 |
| `api_recommend_discover` | Priority-3 | `ALIGNED` | `40/40` | `2 项条件` | `/recommend/*`、`/discover/*`、`/anilist/*`（28 个推荐/探索/AniList 展示接口，基于本地伪造 TMDB/豆瓣/Bangumi/AniList 服务双边实测） |
| `api_torrent_cache` | Priority-3 | `ALIGNED` | `12/12` | `0`（严格一致） | `/torrent/*` 种子缓存查询、重识别、刷新与清理接口 |
| `api_plugin` | Priority-3 | `ALIGNED` | `38/38` | `1 项条件` | Go 原生 `/plugin/*`（22 个在范围内插件列表/配置/数据/表单/页面/远程组件/图标/状态接口） |
| `api_system_read` | Priority-3 | `ALIGNED` | `70/70` | `3 项条件` | 剩余 `/system/*` 只读、诊断、网络测试、图片代理（含 ETag/SSRF 防护）、日志下载与实时日志/进度 SSE 接口 |
| `bg_download_transfer` | Background | `ALIGNED` | `22/22` | `0`（严格一致） | 生产运行时 `downloadflow`/`organizationflow`（qBittorrent + Transmission）下载完成扫描、标签流转、自动入库文件树与整理历史落库闭环 |
| `bg_subscribe_refresh_rss` | Background | `ALIGNED` | `13/13` | `1 项条件` | 生产运行时 `subscriptionflow.RSSHandler` + `downloadflow` 订阅 RSS 轮询、自动匹配、洗版梯度升级、下载提交与状态收敛闭环 |
| `bg_delete_linkage` | Background | `ALIGNED` | `18/18` | `0`（严格一致） | `app.go` 生产装配 `DownloadDeleteLinkage`（qBittorrent + Transmission）整理历史删除 → 源文件/下载任务联动清理（含 `move` 模式删种判定与下载中删除联动） |
| `bg_site_sync` | Background | `ALIGNED` | `13/13` | `2 项条件` | 生产运行时 `site_signin` 与 `site_userdata_refresh` 站点连通性/签到检测、NexusPHP 用户数据解析落库、统计更新及低分享率/未读消息通知副作用 |
| `bg_mediaserver_sync` | Background | `ALIGNED` | `38/38` | `0`（严格一致） | 生产运行时 `mediaserver_sync` Emby / Jellyfin 媒体库全量同步、增量入库更新与下架条目清理闭环 |

> **不纳入对比范围（45 个原版接口，共 357 个 V2 接口中的裁剪边界）**：AI / LLM / Agent / MCP（31 个）+ AI 辅助路由（3 个）+ Python 插件市场（6 个）+ 非 Telegram / WebPush 第三方通知渠道（5 个），其余 **312/312** 个在范围内接口与 5 类后台核心业务流均已完成双边实测对齐。
>
> **关于静态清单域与 V2 闭源组件说明**：16 个静态/Go 单侧检查域（`273/273`，含 `behavior_*`、事件/动作/设置清单及 20 种站点 Schema 清单）仍严格标记为 `UNVERIFIED_INVENTORY` 以区分双边实测证据；上游开源 `moviepilot_v2` 仓库不包含闭源 `app.helper.sites`（`SitesHelper`），相关探针仅对该闭源索引表注入确定性夹具桩，实际解析与执行均直接运行上游开源的 `SiteChain`、`IndexerModule`、`NexusPhpSiteUserInfo` 及各业务 Chain/FastAPI 路由。

### 带条件一致 / 放行差异清单

下表与 [`tools/v2-parity/coverage.go`](tools/v2-parity/coverage.go) 中的 `documentedParityConditions()` 一一对应，并由 `TestDocumentedParityConditions` 持续校验每条记录的域、分类与源码行号引用（共 **36** 项）：

#### 1. 安全加固（`SECURITY_HARDENING`，4 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api_auth` | `GET /api/v1/mfa/status/{username}` | `diff_api_auth.go:893` | 公开无鉴权接口，可查询任意用户 MFA 状态 | 仅允许本人或超级管理员访问，拒绝匿名与跨用户查询 | 防止未认证的用户名与 MFA 开启状态枚举 |
| `api_storage` | `storage:security_*`（5 项路径穿越与根目录删除） | `diff_api_files.go:1738` | `LocalStorage` 无根目录沙箱限制，允许 `../` 越界访问 | 严格锁定配置根目录，拒绝 `../` 越界及 `.` 根目录删除（HTTP 400 `success=false`） | 本地存储沙箱路径穿越防护，校验目录外哨兵文件不被泄露或篡改 |
| `api_site_read` | `site_read:list_sites, rss_sites_filtered, get_site_*` | `diff_api_dash_site.go:2173` | 站点只读接口明文返回 `cookie`、`apikey`、`token` | 保留全部 21 个 V2 `schemas.Site` 键与非敏感值，敏感凭据脱敏为 `null` | 防止已加密落库的站点凭据经只读 API 回泄 |
| `api_system_read` | `img:disallowed_*/invalid_*/non_image_*/svg_*`, `cache_img:disallowed_host_ssrf` | `diff_api_sys_read.go:1451` | SSRF / 非法协议 / 非图片 / SVG 校验失败时返回 HTTP 200 `null` | 显式返回 HTTP 4xx/502 错误，合法图片附带 `X-Content-Type-Options: nosniff` | SSRF/XSS 防护与明确错误语义；双边均确保不返回图片字节 |

#### 2. 上游 V2 缺陷（`UPSTREAM_V2_BUG`，3 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api` | `cookiecloud:get_missing_uuid` | `diff_api.go:610` | `app/api/servcookie.py:107` 调用 `anyio.Path.exists()` 缺少 `await`，触发 `FileNotFoundError`（HTTP 500） | 返回 HTTP 404 `{"success":false,"message":"Item not found","data":null}` | 已确认的上游 `v2.15.6` 漏 `await` 缺陷；Go 按原版 108 行意图返回 404 |
| `api_storage` | `storage:qrcode_local`, `storage:check_local` | `diff_api_files.go:1464` | `filemanager/__init__.py:197,217` 返回 `None` 导致 `storage.py:34,66` 解包崩溃（HTTP 500） | 返回 HTTP 200 `{"success":false,"message":"..."}`，与 `/storage/auth_url/local` 一致 | 已确认的上游 `v2.15.6` `None` 解包缺陷 |
| `api_mediaserver` | `mediaserver:exists_local_tv_season_hit` | `diff_api_msg_ms.go:2373` | `app/db/mediaserver_oper.py:126` 用 `int` 季号查 JSON 字符串键 `seasoninfo`，误判 `success=false` | 统一键类型命中季信息，返回 `success=true` 及 `data.item.id="emby-series-1"` | 已确认的上游 `v2.15.6` JSON 键 `int` vs `str` 缺陷 |

#### 3. 原版闭源模块替身（`CLOSED_SOURCE_V2_STUB`，5 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api_site_write` | `site_write:*`（CookieCloud 同步与认证站点表） | `diff_api_ops.go:1564` | `probe_api_ops.py` 仅对闭源 `SitesHelper` 注入确定性夹具索引表，实际执行开源 `site.py` 与 `CookieCloudChain` | 真实站点写接口与 CookieCloud 同步对接同一夹具索引与本地伪造服务 | 上游开源仓不含闭源 `app.helper.sites` |
| `api_search` | `search:title_*`, `search:media_*` | `diff_api_search_media.go:1409` | `probe_api_search_media.py` 注入确定性 `SitesHelper` 夹具指向本地伪造 NexusPHP 服务 | 通过本地测试适配器访问同一 `127.0.0.1` 伪造 NexusPHP 响应 | 上游 `SitesHelper` 闭源且 Go 生产索引器拦截私网回环，双边解析完全一致的 HTML |
| `api_site_read` | `site_read:auth_sites, supporting, category_supported, resource_*` | `diff_api_dash_site.go:2360` | `probe_api_dash_site.py` 注入确定性 `SitesHelper` 夹具，真实执行开源 `SiteChain`/`SiteSpider` | 真实 Go 内置站点目录与 `NexusPHPAdapter` 解析同一响应 | 上游 `SitesHelper` 闭源；夹具仅提供站点元数据 |
| `bg_subscribe_refresh_rss` | `bg_subscribe_refresh_rss`（V2 RSS 站点索引） | `diff_bg_sub_rss.go:1931` | `probe_bg_pipelines.py` 为闭源 `SitesHelper` 提供夹具元数据，真实执行 `SubscribeChain.refresh` | 真实生产 `subscriptionflow.NewRSSHandler` + `downloadflow.Handler` 对接同一伪造 RSS 与 qBittorrent | 闭源 `SitesHelper` 仅提供站点元数据，RSS 解析/洗版/下载提交严格双边一致 |
| `bg_site_sync` | `harness:live_nexusphp_traffic` | `diff_bg_sync.go:1728` | `probe_bg_sync.py` 注入 `SitesHelper` 夹具，真实执行 `SiteChain.test` 与 `NexusPhpSiteUserInfo` 解析 | 真实 Go `site_signin` 与 NexusPHP 用户数据解析器访问同一伪造站 | 闭源 `SitesHelper` 缺席开源仓；实现双边真实 HTML 解析与通知比对 |

#### 4. 已知有意兼容差异（`INTENTIONAL_COMPAT_DIFF`，14 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api` | `workflow:event_types` | `diff_api.go:699` | 返回包含 AI 事件（`agent.*`） | 按设计不包含 `agent.*`，其余全部事件与标题严格一致 | Go 设计裁剪边界明确不含 AI/Agent |
| `api_auth` | 超级管理员 / 管理权限不足状态码 | `diff_api_auth.go:638` | `get_current_active_superuser` / `manage_user` 抛 HTTP `400` | 返回标准 HTTP `403 Forbidden`（同文案 `"用户权限不足"`） | 更规范的 HTTP 鉴权语义，权限矩阵 100% 一致 |
| `api_system_write` | `system_write:runscheduler_unknown_jobid` | `diff_api_ops.go:2085` | `Scheduler.start` 对未知任务 ID 静默返回 `success=true` | 明确返回 `success=false`（`"后台服务不存在"`） | 避免对非法任务 ID 静默假成功 |
| `api_system_write` | `system_write:env_post_invalid_int` | `diff_api_ops.go:2138` | `generic_type_converter` 将非法整数字符串重置为默认值并返回 `success=true` | 严格拒绝非法整数（`success=false`）且不覆盖持久化配置 | 防止非法配置值静默覆盖既有设置 |
| `api_users_mfa` | `login:inactive_user`, `login:otp_required_wrong_code` | `diff_api_users.go:1715` | 未激活账号与错误 OTP 均返回 HTTP 401 通用文案 `"用户名或密码错误"` | 返回相同 HTTP 401 与外层结构，给出具体文案（`"用户未激活"` / `"用户名、密码或验证码错误"`） | 已知登录报错文案微调，状态码与 JSON 契约一致 |
| `api_users_mfa` | `user:*_non_superuser*`（6 项权限用例） | `diff_api_users.go:1719` | 非超管操作用户管理返回 HTTP `400` | 返回 HTTP `403`（相同外层结构与 `"用户权限不足"` 文案） | 统一使用 HTTP 403 表示鉴权不足 |
| `api_users_mfa` | `user:list_admin`, `user:current_*`, `user:get_*` | `diff_api_users.go:2005` | `schemas.User` 返回 9 个字段 | `projectUserV2` 返回全部 9 个 V2 字段并附加 `nickname`（及 `settings.nickname`） | 增量兼容展示字段，原版 9 个字段齐全且语义一致 |
| `api_workflow` | `wf:list_*`, `wf:get_dag_*` | `diff_api_sub_wf.go:3266` | 未设置的 `timer`/`description` 序列化为 `null` | Go 字符串零值序列化为 `""` | 前端对 `null` 与 `""` 等价处理 |
| `api_workflow` | `wf:event_types` | `diff_api_sub_wf.go:3670` | 包含 AI 事件（`agent.*`） | 不包含 `agent.*`，其余事件完全一致 | Go 设计裁剪边界不含 AI/Agent |
| `api_search` | `search:recommend_disabled` | `diff_api_search_media.go:2079` | `/search/recommend` 为 AI Agent 推荐接口（未启用时关闭） | 按设计返回 HTTP 200 `Response{success:false}` | AI/Agent 能力不纳入 Go 范围 |
| `api_plugin` | `plugin:remotes_bad_token` | `diff_api_p3_display.go:2025` | 无效静态令牌返回 HTTP `403` | `requireFrontendOrBearerToken` 返回 HTTP `401` | Go 令牌中间件统一以 401 拒绝缺失/无效凭据 |
| `api_system_read` | `global:wrong_token_rejected`, `global:missing_token_rejected` | `diff_api_sys_read.go:1311` | 错误令牌返回 `403`，缺参返回 `422` | 缺失或错误令牌统一返回 HTTP `401` | Go 静态令牌鉴权中间件统一以 401 拒绝 |
| `api_system_read` | `progress:sse_idle_batchrename` | `diff_api_sys_read.go:1915` | 未启动进度键时 SSE 推送 `data: null` | 推送结构化空闲对象 `{"enable":false,"value":0,"text":"","data":{}}` | 避免 SSE 客户端空指针解引用，同时明确表示 `enable=false` |
| `bg_site_sync` | `userdata:expired_cookie_rejected` | `diff_bg_sync.go:1817` | Cookie 失效时仍落库一条含 `err_msg`、空 `username` 的 `SiteUserData` 行 | 返回刷新错误且不写入空/失败的历史行 | 避免污染 `site_userdata` 历史统计表；双边均无有效用户数据落库 |

#### 5. 测试夹具与字段归一化（`HARNESS_NORMALIZATION`，10 项）

| 域 | 用例 | 源码位置 | V2 行为 | Go 行为 | 原因 |
| --- | --- | --- | --- | --- | --- |
| `api` | `media:recognize_file` | `diff_api.go:942` | `meta_info` 返回完整 `MetaBase` 字典 | 顶层键严格一致，`meta_info` 比对 9 个核心识别字段 | 聚焦核心媒体识别语义，忽略内部辅助字段 |
| `api_history` | `history:transfer_list_*` | `diff_api_files.go:1524` | 失败整理记录的空 `dest` 可能为 `null` 或 `""` | 空 `dest` 将 `""` 与 `null` 视为等价，其余字段与副作用严格一致 | SQLAlchemy `Optional[str]` 与 Go `string` 的空值序列化差异 |
| `api_storage` | `storage:list_*` | `diff_api_files.go:1638` | 返回宿主机绝对路径（`{{ROOT}}/work/...`）与目录 `extension=null` | 返回沙箱相对路径（`/work/...`）与目录 `extension=""` | Go 本地存储根目录沙箱化所致；比对器剥离 `{{ROOT}}` 并等价目录空扩展名 |
| `api_transfer` | `transfer:episode_format_recommend_dir` | `diff_api_files.go:1843` | 推荐含 `{ep}` 占位符的集数提取模板 | 校验返回包含 `{ep}` 的等效模板与非空 `sample_file` | 同一目录存在多种合法集数提取模板表达 |
| `api_subscribe` | `sub:list_*, get_*, media_*, history_*` | `diff_api_sub_wf.go:3087` | 返回完整 Pydantic `Subscribe`/`SubscribeHistory` 对象 | 校验全部核心业务字段（名称、类型、年份、季号、集数等）及 DB/调度器副作用 | 聚焦订阅核心契约，排除自增 ID 与时间戳 |
| `api_search` | `search:title_hit, media_tmdb_hit, last_*` | `diff_api_search_media.go:1922` | 返回完整 `Context` 字典（`meta_info`、`torrent_info`、`media_info`） | 校验核心 `context`/`torrent_info`/`meta_info` 键值与 10 个核心 `media_info` 字段 | 搜索结果聚焦核心契约；完整 58/68 键 `MediaInfo` 在 `api_media` 严格校验 |
| `api_media` | `media:search_person`, TMDB/豆瓣/Bangumi 演职员与人物详情 | `diff_api_search_media.go:2364` | 返回 ~30 键完整 Pydantic `schemas.MediaPerson` 对象 | 校验核心人物字段（`source`、`id`、`name`、`character`、`biography`、头像/图片） | Go 省略跨数据源未使用的可选字段，核心展示字段双边一致 |
| `api_mediaserver` | `mediaserver:play_nested_path, library_*, latest_*, playing_*` | `diff_api_msg_ms.go:2339` | 嵌套播放 URL 不转义斜杠，本地图片 URL 附加 `#mp_sig=...` 片段 | URL 转义嵌套斜杠（`%2F`）且不附 `#mp_sig`；比对器归一化编码并剥离签名片段 | 运行时 URL 编码与签名片段差异，主机/路径/查询参数与元数据严格一致 |
| `api_recommend_discover` | `recommend:*`, `discover:*`, `anilist:detail_*` | `diff_api_p3_display.go:1694` | 返回 58 键完整 `schemas.MediaInfo` | 当前校验 16 个核心 `MediaInfo` 键值（不同于 `diff_api_search_media.go` 的全键校验） | 历史核心字段比对器，后续可收紧为 58 键全量一致 |
| `api_recommend_discover` | `anilist:credits`, `anilist:person` | `diff_api_p3_display.go:1790` | 返回 ~30 键完整 `schemas.MediaPerson` | Go AniList 人物接口输出 ~9–15 键精简映射，比对器校验核心非空人物字段 | Go 省略 AniList 不适用的 TMDB/豆瓣人物字段，核心字段与 V2 一致 |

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
| `MOVIEPILOT_LOGIN_MAX_FAILURES` / `MOVIEPILOT_LOGIN_LOCK_*` | 登录防爆破锁定阈值与退避上限 |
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

- `POST /api/v1/login/access-token` 内置防爆破保护：同用户名连续失败 5 次触发指数退避锁定（1 分钟起，上限 15 分钟），同来源 IP 10 分钟内失败 20 次同样锁定，成功登录清零；被锁返回 `429` 与 `Retry-After`。
- `X-Forwarded-For` 仅在直连对端为回环/内网地址时采信。
- 支持 TOTP MFA 两步验证与 Passkey / WebAuthn 无密码登录。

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
