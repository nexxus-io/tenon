# Starters

本目录存放 Tenon 的外部组件连接器（如 `nacos`、`yamlconfig`、`postgres`、`valkey`、`opensearch`、`gocron`、`s3`、`llm`、`kafka`、`prometheus`）。

## 目录边界与约束

- 每个 Starter 拥有独立的 `go.mod`，仅依赖 `github.com/nexxus-io/tenon` 根内核及自身所需驱动。
- 仅负责驱动封装、连接池管理、健康检查、优雅停机及根内核 SPI 实现。
- **严禁**在 Starter 中建业务表、编写业务 HTTP 路由或使用 `init()` 隐式注册。
- 必须支持多实例隔离、配置三层覆盖（内置默认值 < 外部配置源 < Functional Options）以及关键参数缺失时 Fail-Fast 校验。
