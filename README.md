# MoviePilot Go

用纯 Go 重构的媒体库自动化管理工具，保持与原版 MoviePilot `v2.15.6` 一致的接口契约与业务语义，自 `v1.0.0` 起内置全新原创前端界面「今日入库」（同时保留官方 Vue3 经典界面并支持一键切换），以更低内存占用与单二进制形态运行。

> **来源声明**：本项目源自 [MoviePilot](https://github.com/jxxghp/MoviePilot)（作者 jxxghp，GPL-3.0），对齐原版 `v2.15.6`；新前端（`web/`）为 MoviePilot-Go 原创实现（GPL-3.0），同时在过渡期内置官方 [MoviePilot-Frontend](https://github.com/jxxghp/MoviePilot-Frontend) `v2.15.6` 作为经典界面。上游后端源码仅作为对照基线，**不随本仓库分发**；合规说明见 [NOTICE](NOTICE)。

## 和原版的区别

### 支持的能力

- **全新界面与双前端切换（`v1.0.0`）**：默认启用围绕「今日入库与待处理」设计的全新界面（深色影院默认 / 暖白浅色可切换，手机端五项底部导航）；同时保留官方 V2 经典界面，可通过登录页、「设置 → 外观」或 `/ui/switch?mode=legacy|next` 无缝切换（环境变量 `MOVIEPILOT_UI_DEFAULT=next|legacy` 可指定默认界面）。
- **订阅与洗版**：电影/电视剧订阅、同季多版本订阅、按集与整季包匹配、缺集补齐、自动洗版梯度、热门分享订阅与 Overseerr / Jellyseerr Webhook。
- **站点与搜索**：统一站点服务与单一访问出口，内置 139 个主流 PT 站定义（基于 PT-depiler 转换，MIT 许可）及 NexusPHP / mTorrent / Unit3D / Gazelle / Torznab / RSS 架构模板，支持 `<CONFIG_DIR>/sites/` 外部 YAML 覆盖与自定义扩展、CookieCloud 同步、站点用户数据、签到与种子缓存、`spider` 随机调度与按站点独立 RSS 间隔轮询。
- **下载管理**：qBittorrent、Transmission、rTorrent 任务提交、进度追踪与整理后删记录联动删种/删源。
- **媒体整理与存储**：手动/自动整理（`move`/`copy`/`link`/`softlink`）、4 种覆盖模式（`never`/`size`/`always`/`latest`）、目录监控、本地存储以及 115 网盘 / 阿里云盘 / SMB / Alist / Rclone 存储接入。
- **媒体库、刮削与字幕**：Emby / Jellyfin / Plex 媒体库同步、按目录刷新、首页卡片、Webhook 与辅助认证登录；TMDB / 豆瓣 / TheTVDB / Fanart.tv / Bangumi / AniList 元数据与探索；OpenSubtitles / Assrt 字幕下载。
- **工作流与内置原生插件**：完整 V2 工作流画布与 15 个内置动作；Go 原生内置插件（站点数据统计、自动订阅助手、站点签到、自动备份等）。
- **通知与安全**：Telegram（含 Bot 交互）与 WebPush 通知；TOTP MFA 与 Passkey / WebAuthn 登录；整库备份恢复与 V2 SQLite 迁移工具。

### 不支持的能力（设计裁剪边界）

为保持纯 Go 单二进制的简洁与低资源占用，以下原版扩展项**按设计不包含**：

- **AI / LLM / Agent / MCP** 相关能力
- **Python 插件运行时与远程插件市场**（仅使用内置 Go 原生插件）
- **其他第三方通知渠道**（仅保留 Telegram 与 WebPush，不包含微信 / Slack / Bark / SynologyChat / VoceChat 等）
- **国产 NAS 专属影视墙**（飞牛 / 绿联 / 极空间）

完整的双边对比测试进度、21 项带条件放行清单以及与原版 `v2.15.6` 的运行时逐项对比表，见 [docs/parity.md](docs/parity.md)。

## 快速开始

- **容器镜像**：`ghcr.io/ebichuu/moviepilot-go:v1.0.0`（或 `ghcr.io/ebichuu/moviepilot-go:latest`，支持 `linux/amd64` 与 `linux/arm64`）
- **前置依赖**：需要 **PostgreSQL** 作为唯一数据库（不使用 SQLite）；**Redis** 为可选缓存，不配置也可正常启动。

### 方式一：直接使用本仓库的 `compose.yaml`（推荐）

```bash
cp .env.example .env    # 填写 POSTGRES_PASSWORD、MOVIEPILOT_IMAGE 及各项密钥
docker compose pull
docker compose up -d
```

### 方式二：最小 `docker-compose.yml` 示例

```yaml
services:
  postgres:
    image: postgres:17.6
    environment:
      POSTGRES_DB: moviepilot
      POSTGRES_USER: moviepilot
      POSTGRES_PASSWORD: change-me-db-password
    volumes:
      - postgres-data:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U moviepilot -d moviepilot"]
      interval: 5s
      timeout: 3s
      retries: 20
    restart: unless-stopped

  moviepilot-go:
    image: ghcr.io/ebichuu/moviepilot-go:v0.0.3
    depends_on:
      postgres:
        condition: service_healthy
    ports:
      - "3000:3000"
    environment:
      MOVIEPILOT_ENV: production
      MOVIEPILOT_DATABASE_URL: postgres://moviepilot:change-me-db-password@postgres:5432/moviepilot?sslmode=disable
      MOVIEPILOT_MASTER_KEY: replace-with-at-least-32-random-chars
      MOVIEPILOT_JWT_SECRET: replace-with-random-jwt-secret
      MOVIEPILOT_RESOURCE_SECRET: replace-with-random-resource-secret
      MOVIEPILOT_BOOTSTRAP_USERNAME: admin
      MOVIEPILOT_BOOTSTRAP_PASSWORD: replace-with-admin-password
      MOVIEPILOT_TIMEZONE: Asia/Shanghai
      # 若通过 Nginx / Caddy / Cloudflare Tunnel 等反向代理访问，请配置可信代理 IP/CIDR，
      # 否则登录限流会把所有访客记作代理 IP，他人连续输错密码可能连带锁定管理员。
      # MOVIEPILOT_TRUSTED_PROXIES: 127.0.0.1,172.16.0.0/12
    volumes:
      - ./config:/config
      - ./media:/media
      - ./downloads:/downloads
    restart: unless-stopped

volumes:
  postgres-data:
```

首次启动会自动执行数据库迁移，完成后访问 `http://localhost:3000`。

> 若宿主机 `./config` 目录权限不是 UID `65532`，请按仓库内 [compose.yaml](compose.yaml) 中的 `config-init` 服务或提前执行 `chown -R 65532:65532 ./config`。

## 从原版迁移

内置 `migrate-v2` 子命令用于将原版 MoviePilot V2 的 SQLite 数据库（`user.db` / `moviepilot.db`）导入 PostgreSQL。建议先执行只读试运行：

```bash
# 1. 只读预览：打印每张表的映射结果，不改动目标库
docker compose run --rm -v /path/to/v2/user.db:/tmp/moviepilot.db:ro moviepilot-go \
  migrate-v2 --db /tmp/moviepilot.db --dry-run

# 2. 正式导入：写库前会自动对当前 PostgreSQL 执行整库备份
docker compose run --rm -v /path/to/v2/user.db:/tmp/moviepilot.db:ro moviepilot-go \
  migrate-v2 --db /tmp/moviepilot.db

# 3. 核对无误后，可选批量恢复已导入的订阅（也可直接在 Web 界面手动开启）
docker compose run --rm -v /path/to/v2/user.db:/tmp/moviepilot.db:ro moviepilot-go \
  migrate-v2 --db /tmp/moviepilot.db --resume
```

**注意事项**：

- 自动导入用户（兼容 bcrypt 密码摘要）、系统设置、订阅、站点用户数据与站点统计。
- 源 SQLite 文件全程**只读**，不会修改原版数据；重复执行**幂等**。
- 导入后的订阅默认处于**暂停**状态，避免切换初期重复下载；核对下载器、目录和站点配置后再启用。
- 导入站点敏感凭据时会使用当前 `MOVIEPILOT_MASTER_KEY` 加密落库，之后请勿更换该主密钥。

## 配置说明

配置优先级：**进程环境变量 > `CONFIG_DIR/app.env`（默认 `config/app.env`）> 内置默认值**。
空值（`KEY=`）视为未设置，不会覆盖文件内已有值；在 Web 端「设定」修改的配置项会持久化写回 `app.env`。

| 变量 | 必填（生产） | 说明 |
| --- | --- | --- |
| `MOVIEPILOT_ENV` | 否 | 运行环境，默认 `production`；生产模式会强制校验下述 5 项必填变量 |
| `MOVIEPILOT_DATABASE_URL` | 是 | PostgreSQL 连接串（DSN） |
| `MOVIEPILOT_MASTER_KEY` | 是 | 站点与存储敏感凭据加密主密钥（长度 ≥ 16 字节，建议 ≥ 32 字节随机串），**首次录入凭据后不可更换** |
| `MOVIEPILOT_JWT_SECRET` | 是 | 登录 JWT 签名密钥 |
| `MOVIEPILOT_RESOURCE_SECRET` | 是 | 资源访问令牌签名密钥 |
| `MOVIEPILOT_BOOTSTRAP_PASSWORD` | 是 | 首次初始化管理员密码（默认用户名 `admin`，可用 `MOVIEPILOT_BOOTSTRAP_USERNAME` 修改） |
| `MOVIEPILOT_HTTP_ADDR` | 否 | HTTP 监听地址，默认 `:3000` |
| `MOVIEPILOT_TRUSTED_PROXIES` | 否 | 反向代理可信 IP/CIDR 列表（逗号分隔，如 `127.0.0.1,172.16.0.0/12`）。**使用 Nginx / Caddy / Cloudflare Tunnel 等反代部署时务必配置**，否则登录防爆破会把所有请求算作代理 IP，他人连续输错 5 次密码将连带锁定管理员 |
| `MOVIEPILOT_REDIS_URL` | 否 | 可选 Redis 缓存地址（如 `redis://redis:6379/0`） |
| `MOVIEPILOT_TIMEZONE` | 否 | 时区，默认 `Asia/Shanghai` |
| `MOVIEPILOT_SEARCH_WORKERS` / `SEARCH_WORKERS` | 否 | 跨站同时搜索的最大站点数，默认 `20`（单站始终串行请求并遵守流控） |
| `MOVIEPILOT_PROXY_HOST` / `HTTP_PROXY` | 否 | 元数据及启用代理的站点出口代理（支持在 Web 端热更新） |
| `MOVIEPILOT_API_TOKEN` | 否 | V2 `*2` 只读令牌接口鉴权密钥；置空时对应接口返回 403 |
| `MOVIEPILOT_TMDB_TOKEN` | 否 | TMDB API 令牌（也支持内置默认与 Web 端配置） |
| `MOVIEPILOT_DOUBAN_API_KEY` / `MOVIEPILOT_DOUBAN_SECRET_KEY` | 否 | 豆瓣元数据密钥 |
| `MOVIEPILOT_TVDB_API_KEY` / `MOVIEPILOT_FANART_API_KEY` | 否 | 可选 TheTVDB v4 与 Fanart.tv v3 刮削/艺术图补全 |
| `MOVIEPILOT_OPENSUBTITLES_API_KEY` / `MOVIEPILOT_ASSRT_TOKEN` | 否 | 字幕搜索与下载源凭据 |
| `MOVIEPILOT_STORAGE_SMB_*` / `MOVIEPILOT_STORAGE_ALIPAN_*` / `MOVIEPILOT_STORAGE_U115_*` | 否 | SMB / 阿里云盘 / 115 网盘配置（亦可在 Web 端「设定 → 存储」在线配置或扫码） |
| `MOVIEPILOT_BACKUP_TEMP_DIR` | 否 | 备份临时目录，默认使用系统临时目录 |

### 站点定义与外部覆盖目录

站点定义以内置 139 个站点（编号 `1`–`139`，`1`–`10000` 保留给内置站点）为基线，并支持在 `<CONFIG_DIR>/sites/`（Docker 容器内默认 `/config/sites/`）放入 YAML 文件进行局部覆盖或新增站点，修改后无需重新编译二进制：

- **局部覆盖内置站点**：按相同 `id`（例如 `0023-mteam.yaml`）编写，只需写需要修改的字段（如站点换了新域名），未写字段沿用内置定义。
- **新增自定义站点**：放一个不带 `id` 的 `.yaml` 文件，程序首次加载时自动从 `10001` 起分配唯一编号并写回文件。
- **错误隔离**：单个 YAML 语法或字段有误时仅影响该站点，不会阻止程序启动或其他站点正常工作。

覆盖域名示例（`/config/sites/0023-mteam.yaml`）：

```yaml
id: 23
urls:
  - https://kp.m-team.cc/
  - https://zp.m-team.io/
```

## 组件验证状态

### 已在真实环境验证

以下组件已使用真实容器或真实外部服务完成端到端实测：

- **基础设施与前端**：PostgreSQL 17.6（含 Goose 迁移与整库备份恢复）、Redis 7.4.5、官方 MoviePilot-Frontend `v2.15.6`（登录、权限拦截、站点编辑与导出、订阅/搜索/推荐/媒体详情/文件浏览/整理历史/日志页及令牌失效跳转）。
- **下载器**：qBittorrent 5.0.4（电影与剧集按集订阅、整季包、缺集补齐、洗版覆盖、标签流转、整理历史删记录联动删种/删源）。
- **媒体服务器**：
  - **Emby**：整理后入库刷新与查询、最近入库与媒体库接口、Emby 账号辅助认证登录（含自动建号、禁用拦截与 TOTP MFA 二次校验）。
  - **Plex**（搭配真实 `plex.tv` 账号）：单电影与多季多目录按文件夹局部刷新、库外路径全库回落、路径映射刷新、Plex 用户名/邮箱辅助认证登录。
- **站点、整理与通知**：真实 NexusPHP PT 站 RSS 拉取与种子解析、`SUBSCRIBE_MODE=spider` 定时触发与游标更新、本地存储电影/剧集整理与 TMDB 刮削、Telegram 通知推送。

### 仅用模拟服务与自动化测试验证

以下组件已完成单元测试、集成测试或与上游 V2 的双边模拟对比，但尚未在真实第三方线上环境中完整实跑，使用前请先在测试环境验证：

- **下载器**：Transmission、rTorrent
- **媒体服务器**：Jellyfin
- **网盘与远程存储**：115 网盘、阿里云盘、SMB、Alist、Rclone
- **元数据与字幕**：豆瓣、TheTVDB v4、Fanart.tv v3、Bangumi、AniList、OpenSubtitles、Assrt
- **其他扩展**：CookieCloud 远程服务、Torznab / Jackett / Prowlarr 聚合器、WebPush 浏览器推送、Passkey / WebAuthn 硬件密钥、Overseerr / Jellyseerr Webhook、复杂多节点工作流，以及 `migrate-v2` 对真实生产 SQLite 库的迁移

## 升级、备份、回滚

### 备份与恢复

备份走 PostgreSQL `COPY` 流式导出，包含 `manifest.json`（表清单、Schema 版本、导出时间与版本号）并跳过 River 运行时队列表；恢复在单事务内按外键拓扑重置并修正自增序列：

```bash
# 导出整库备份（需管理员令牌）
curl -H "Authorization: Bearer <token>" -o backup.tar.gz http://localhost:3000/api/v1/system/backup

# 恢复整库备份（仅恢复两边均存在的表，需 confirm=true）
curl -X POST -H "Authorization: Bearer <token>" --data-binary "@backup.tar.gz" \
  "http://localhost:3000/api/v1/system/restore?confirm=true"
```

### 升级与回滚步骤

> **v0.0.50 重要升级说明**：**站点模块已重建，升级后需要重新添加站点**。升级时数据库迁移（`049_site_rebuild`）会清空旧站点记录、站点图标缓存、RSS 游标与缓存条目、站点用户数据与统计，以及 `IndexerSites` / `RssSites` 和订阅/工作流中的旧站点勾选；**已完成的下载与整理历史、整理成功快照、订阅与工作流本身以及站点认证参数（`UserSiteAuthParams`）均完整保留**（站点认证需重新验证一次）；尚未拿到种子文件的下载计划会标成失败并提示“站点模块已重建，请重新搜索”。

1. **先备份**：通过上述接口导出整库备份包，或直接备份 PostgreSQL 数据卷。
2. **更新镜像**：修改 `.env` 或 `docker-compose.yml` 中的镜像 tag / digest，执行 `docker compose pull && docker compose up -d`。启动时数据库迁移若失败会直接退出，不会半启动。
3. **保持密钥不变**：升级前后 `MOVIEPILOT_MASTER_KEY`、`MOVIEPILOT_JWT_SECRET`、`MOVIEPILOT_RESOURCE_SECRET` 必须保持一致。
4. **回滚**：切回上一版已验证的镜像 tag / digest 重启即可；若新版本包含不可逆 Schema 变更，请先使用第 1 步的备份恢复数据库。

## 许可证与致谢

本项目以 **GPL-3.0** 协议发布（见 [LICENSE](LICENSE)），与上游 [MoviePilot](https://github.com/jxxghp/MoviePilot)（jxxghp，GPL-3.0）保持一致；随容器镜像分发的 `web/dist` 来自 [MoviePilot-Frontend](https://github.com/jxxghp/MoviePilot-Frontend) `v2.15.6`（同为 GPL-3.0），第三方组件与版权说明见 [NOTICE](NOTICE)。分发二进制时请遵循 GPL-3.0 第 6 条提供源码或获取途径。

感谢 MoviePilot 作者 jxxghp、自动订阅助手作者 [Aqr-K](https://github.com/Aqr-K) 以及所有上游项目贡献者。

---

延伸文档：[V2 对齐进度与差异清单](docs/parity.md) · [开发与测试说明](docs/development.md)
