---
name: tenon-refactor
description: 按阶段将 Keel v2 重构为 Tenon（Go Monorepo + Multi-Module 通用底座框架），并在每个阶段结束后输出标准化工作报告供评审。
---

# Tenon 框架重构执行 SOP

## 阶段拆分与执行顺序（严禁跳步）

每次只执行**当前指定的一个 Stage**，完成后立即停止并提交《工作报告》等待评审：

### Stage 0：仓库初始化与骨架搭建
- 创建根目录 `README.md`（引用 `./tenon.png`）、`.gitignore`（忽略 `go.work`、`go.work.sum` 等）、根 `go.mod`。
- 建立 `config/`、`httpserver/`、`event/`、`search/`、`storage/`、`cron/`、`ai/`、`errx/`、`starters/`、`modules/`、`examples/minimal-app/` 目录结构。
- 初始化本地 `go.work` 验证环境可用。

### Stage 1：根内核（Core & SPI）实现
- 实现 `app.go`（启动器、健康检查、信号监听与优雅停机）、`module.go`（`Name/Init/Start/Stop`）。
- 定义 `config`、`httpserver`、`event`、`search`、`storage`、`cron`、`ai`、`errx` 标准 SPI 接口与基础实现。
- 编写根模块单元测试并确保全部通过。

### Stage 2：首批核心 Starters 落地
- 按优先级实现：`starters/nacos`、`starters/postgres`、`starters/valkey`、`starters/opensearch`、`starters/gocron`、`starters/minio`、`starters/llm`。
- 每个 Starter 必须具备独立 `go.mod`、默认配置、外部配置绑定、Functional Options、多实例支持、Fail-Fast 校验与单元测试。

### Stage 3：通用业务域 Modules 迁移与新增
- 参考 `/Users/michaellee/workspace/github/keel-v2`（`refactor/v2` 分支），将原有 Stages 2–5 逻辑平滑重构至：
    - `modules/identity`（含用户、Opaque Token `ka1.`/`kr1.`、Valkey DB0 Lua、登录日志）
    - `modules/authorization`（含角色、权限点、`PermissionRegistry`、`super_admin`、`policyVersion` 热同步）
    - `modules/organization`（统一组织树）
    - `modules/navigation`（动态菜单 `/api/v1/navigation/menus/me`）
    - `modules/audit`（系统审计 `/api/v1/audit/events`）
- 新增 `modules/dict`（系统字典 + Valkey 缓存 + Navicat 兼容 SQL）。
- 确保所有模块的单元测试全部通过。

### Stage 4：最小可运行示例与全量验收
- 在 `examples/minimal-app` 中演示显式装配（Nacos + PG + Valkey + Identity + Authz）。
- 执行全仓 `go test ./...` 与依赖检查（确认根模块无重型外部依赖、无循环依赖）。

---

## 强制输出协议：阶段性《工作报告》模板

每完成一个任务/阶段，**必须**同步更新根目录 `README.md`（各包核心能力、最小接入示例与当前进度），并按以下结构向用户汇报，不得省略“验证依据”：

### 📋 Tenon 重构工作报告 — [Stage X：阶段名称]

1. **本阶段目标与完成状态**：（已完成 / 部分完成 / 阻塞）
2. **变更清单**：
    - 新增/修改的核心文件与目录列表（简述职责）。
3. **关键架构与设计决策**：
    - 说明接口设计、配置默认值、依赖关系或从 `keel-v2` 迁移时的调整点。
4. **验证依据（必须附真实输出）**：
    - `go test ./...` 执行命令与结果摘要。
    - `go.mod` 依赖树检查结果（确认无违规依赖）。
5. **待确认事项与风险提示**：
    - 遇到的歧义点、潜在坑点或需要人工拍板的选项。
6. **下一步计划**：
    - 简述下一阶段的执行思路，等待评审指令（“通过，继续下一阶段”或“按以下意见修改”）。
