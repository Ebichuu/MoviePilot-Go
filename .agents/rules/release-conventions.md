---
description: MoviePilot-Go 发版版本号规则、中文更新说明与打标发布约定
---

# MoviePilot-Go 发版约定

在本仓库执行发版、打标签或准备更新说明时，遵循以下规则：

## 1. 版本号规则

- **功能改动 / 新特性**：进位版本号（例如 `v0.0.5`、`v0.0.6`）。
- **小修复 / 细节调整 / 补丁**：在当前版本后追加小版本号（例如 `v0.0.41`、`v0.0.42`），避免无必要覆盖已有 tag。

## 2. 版本号同步（单一来源）

- 发版前同步更新 `internal/version/version.go` 中的默认 `Version` 为目标版本号。
- 所有接口与自检报告（`/system/global`、`/healthz`、`/system/env`、`/system/doctor`、`/dashboard/*`、`/servarr/*`）统一通过 `version.Current()` 读取版本号，禁止在其他包里再写死版本号常量。

## 3. 中文更新说明与打标

- 所有版本更新说明**一律使用中文**。
- 每次发版新增 `docs/release-notes/<tag>.md`（已在 `.gitignore` 放行跟踪），按「修复/新增内容」分点写清变更。
- 创建附注标签时使用 `--cleanup=verbatim` 直接复用说明文件，保留 Markdown 标题：
  ```powershell
  git tag -a <tag> --cleanup=verbatim -F docs/release-notes/<tag>.md
  ```
- 推送 `main` 与 `<tag>` 后，`.github/workflows/release.yml` 与 `.github/workflows/sync-release-notes.yml` 会自动以中文发布/同步 GitHub Releases 并构建 GHCR 镜像。

## 4. 仓库与发布边界

- 仅在用户明确要求时执行 `git push`，不在提交信息中擅自附加 `[skip ci]`。
- 本地未跟踪的 `integration/` 目录不纳入提交。
- `v0.0.1` 是 V2 `v2.15.6` 对齐里程碑，后续版本属于第二阶段迭代，不再在 `main` 或 CI 中恢复 V2 实时差异对比门禁。
