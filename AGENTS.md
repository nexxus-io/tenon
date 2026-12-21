# Tenon 框架重构 Agent 协作规范 (AGENTS.md)

## 1. 项目定位与目录边界
- **当前仓库**：`/Users/michaellee/workspace/github/tenon`（Go 通用后端框架，前身为 Keel v2，品牌 Logo 位于根目录 `tenon.png`）。
- **参考源仓库**：`/Users/michaellee/workspace/github/keel-v2`（分支 `refactor/v2`，已完成 Stages 2–5 单元测试，作为 `modules/` 迁移的逻辑参考）。
- **上层业务仓**：SparkDance（独立仓库）。**严禁在 `tenon` 中掺入任何 SparkDance 业务代码、网络运维逻辑或业务表结构**。
- **前端边界**：本仓库**不包含任何前端代码**（前端组件库独立托管于 `tenon-ui`）。

## 2. 架构铁律（不可违背）
1. **单仓多模块（Monorepo + Multi-Module）**：
    - 根模块（`tenon`）：极简内核，只放 `App` 生命周期、`Module` 接口、配置/HTTP/事件/超级索引/存储/定时任务/AI 的 SPI 定义及 `errx`。**严禁引入重型中间件驱动**。
    - `starters/*`：纯外部组件连接器（各自独立 `go.mod`），只负责驱动封装、连接池、健康检查、优雅停机及 SPI 实现，**不建业务表、不写业务 HTTP 路由**。
    - `modules/*`：通用业务域（`identity`、`authorization`、`organization`、`navigation`、`audit`、`dict`，各自独立 `go.mod`）。
2. **严格单向依赖**：`上层应用 -> modules/ 与 starters/ -> tenon 根内核`。严禁循环依赖。
3. **显式装配，拒绝黑盒**：禁止使用 `init()` 隐式注册，统一采用构造函数显式依赖注入 + `tenon.App` 托管生命周期。
4. **配置三层覆盖与 Fail-Fast**：
    - 优先级：`Starter 内置默认值 < 外部配置源（Nacos/YAML） < 代码级 Functional Options`。
    - **严禁全局单例**：所有 Starter 必须支持多实例隔离（如 Valkey DB0/DB1、多 LLM 实例）。
    - **Fail-Fast**：主机地址、DSN、密码、API Key 缺失时启动即报错，绝不静默回退 `127.0.0.1`。
5. **鉴权与架构红线**：
    - 无独立认证微服务、无 API Gateway、无 JWT、暂不做多租户。
    - 正常鉴权请求**绝不查 PostgreSQL**；Valkey 不可用时**绝不降级放行**。

## 3. 工程与代码规范
- **语言**：所有沟通、注释、文档、工作报告均使用**中文**。
- **UUID**：统一使用 32 位无连字符 hex。
- **SQL 脚本**：必须兼容 Navicat，包含 `CREATE SCHEMA IF NOT EXISTS` 以及完整的中文 `COMMENT ON TABLE / COLUMN`。
- **本地联调**：使用根目录 `go.work` 进行多模块联调，但必须将 `go.work` 和 `go.work.sum` 加入 `.gitignore`。
- **README 持续同步**：每次完成阶段任务或发生架构/接口变更时，必须同步更新根目录 `README.md`（补充各包核心能力、最小接入示例与当前进度），确保文档与代码始终一致。

## 4. 严禁越权操作（Hard Guardrails）
- **严禁**未经明确授权执行 `git commit`、`git push`、`git tag`、`git release`。
- **严禁**修改本地 Nacos 或其他本地基础设施配置。
- **需求有歧义时必须先提问**，禁止自行猜测；不确定的事项直接说明“不确定”。
- **非微小改动先给方案思路，经确认后再写代码**。
- **每次完成一个阶段任务，必须按 `skills/SKILL.md` 模板输出《工作报告》，暂停等待人工评审通过后，再进入下一阶段。**
