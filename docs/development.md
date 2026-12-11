# 开发与测试说明

本文档面向参与开发、调试与校验的贡献者。部署与使用说明见首页 [README.md](../README.md)，V2 行为对齐进度见 [docs/parity.md](parity.md)。

## 技术栈与架构约束

| 组件 | 说明 |
| --- | --- |
| Go | 1.26，纯 Go 模块化单体，无 CGO 依赖 |
| PostgreSQL | 唯一数据源（开发与 CI 使用 17.6），Schema 由 Goose 迁移管理 |
| River | 基于 PostgreSQL 的持久化后台任务队列与周期调度（订阅搜索、RSS 轮询、下载对账、媒体整理、刮削、站点刷新、通知等） |
| Redis | 可选缓存与元数据 TTL，未配置时自动降级为无缓存模式启动 |
| 前端 | 官方 MoviePilot-Frontend `v2.15.6` 构建产物，由镜像构建时下载并按 SHA-256 校验 |

架构边界由 `internal/architecture` 测试强制约束：

- `database/sql` 仅允许 `internal/database` 导入
- Goose 迁移逻辑归 `internal/database`
- River 任务队列归 `internal/jobs`
- `go-redis` 归 `internal/cache`
- `httpapi` 仅由 `internal/app` 统一装配

## 本地开发与 Docker Desktop 调试

使用本地辅助脚本一键拉起开发栈（PostgreSQL + Redis + 应用容器）：

```powershell
.\scripts\dev\up.ps1            # 构建并后台启动 postgres + redis + 应用
.\scripts\dev\up.ps1 -Logs      # 前台启动，直接查看日志
.\scripts\dev\up.ps1 -Recreate  # 修改 Go 代码后重新构建并重建应用容器
.\scripts\dev\up.ps1 -Down      # 停止（保留数据卷）
```

开发环境默认管理员账号为 `admin` / `moviepilot-dev`（可通过 `-BootstrapPassword` 覆盖）。

也可以在宿主机直接运行源码（注意 `MOVIEPILOT_ENV` 默认值为 `production`，本地开发需显式设置为 `development`）：

```powershell
$env:MOVIEPILOT_ENV='development'
$env:MOVIEPILOT_DATABASE_URL='postgres://moviepilot:<密码>@127.0.0.1:5432/moviepilot?sslmode=disable'
go run ./cmd/moviepilot-go
```

未配置外部服务时程序仍能正常启动，`/readyz` 会报告各依赖的就绪状态。

## 校验与测试

```powershell
gofmt -w .                                     # 提交前格式化，避免 CI 格式检查失败
go vet ./...                                   # 静态检查
go build ./...                                 # 全量编译
go test ./...                                  # 单元与契约测试
go test -race ./...                            # 并发竞态检测
go test -tags integration ./internal/database  # PostgreSQL 集成测试（需 MOVIEPILOT_TEST_DATABASE_URL）
.\scripts\run-postgres-integration.ps1         # 起临时测试库并执行集成测试
```

### V2 双边对比测试（已归档至 `v0.0.1`）

`v0.0.1` 是与原版 MoviePilot V2 `v2.15.6` 对齐的重构里程碑；进入第二阶段后安全边界、外部站点与网盘协议持续演进，主分支已移除 `tools/v2-parity`。如需复跑 V2 双边对比，请检出 `v0.0.1` 标签执行：

```powershell
git checkout v0.0.1
go run ./tools/v2-parity -v2-root <moviepilot_v2路径> -require-v2
```

## 版本注入与镜像构建

版本号在构建期通过 `-ldflags` 注入，不写死在源码中：

```powershell
go build -ldflags "-X github.com/moviepilot-go/moviepilot-go/internal/version.Version=v0.0.3 -X github.com/moviepilot-go/moviepilot-go/internal/version.Commit=a1b2c3d -X github.com/moviepilot-go/moviepilot-go/internal/version.BuildDate=2026-12-11T10:00:00Z" -o moviepilot-go ./cmd/moviepilot-go
.\moviepilot-go version
```

容器镜像构建支持 `--build-arg VERSION=... --build-arg COMMIT=... --build-arg BUILD_DATE=...`，启动日志与备份 `manifest.json` 共用同一版本信息。

## 早期开发部署（`449b2c0` 之前）升级迁移说明

如从早期提交 `449b2c0` 之前的开发版部署升级，需注意两项默认行为变更：

1. **`MOVIEPILOT_ENV` 默认值改为 `production`（fail-closed）**：未设置时启动即校验 5 项必填变量（`MOVIEPILOT_DATABASE_URL`、`MOVIEPILOT_JWT_SECRET`、`MOVIEPILOT_RESOURCE_SECRET`、`MOVIEPILOT_MASTER_KEY`、`MOVIEPILOT_BOOTSTRAP_PASSWORD`）；本地开发请显式设置 `MOVIEPILOT_ENV=development`。
2. **移除硬编码开发主密钥 `moviepilot-dev-master-key-change-me`**：此前未设 `MOVIEPILOT_MASTER_KEY` 的旧部署升级时二选一：
   - **推荐**：生成新随机 `MOVIEPILOT_MASTER_KEY`（≥ 16 字节，如 `openssl rand -hex 32`），启动后在 Web 端重新保存站点凭据（或 CookieCloud 同步）与网盘加密凭据。
   - **临时过渡**：显式配置 `MOVIEPILOT_MASTER_KEY=moviepilot-dev-master-key-change-me` 保持旧密文可读，随后再按推荐方案轮换。
