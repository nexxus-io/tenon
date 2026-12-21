# Minimal App Example

本示例演示如何作为组合根（Composition Root）显式装配 Tenon 全栈能力：

- **基础设施 Starters**：`starters/nacos` + `starters/postgres` + 多实例 `starters/valkey`（DB0 鉴权 / DB1 业务缓存）
- **全部 6 个通用业务域 Modules**：`identity`、`authorization`、`organization`、`navigation`、`audit`、`dict`
- **根内核**：`tenon.App` 生命周期托管、聚合健康检查 `/healthz`、`event.InMemoryBus` 与标准库 `httpserver.StdServer`

## 本地运行

1. 在 Nacos 中创建配置（参考 [config.example.yaml](./config.example.yaml)）。
2. 通过 Navicat 或 `Migrate()` 执行各业务域模块 `sql/001_*.sql` 初始化表结构。
3. 通过环境变量启动：

```bash
export TENON_NACOS_ADDRS="10.0.0.10:8848"
export TENON_NACOS_DATA_ID="tenon-minimal-app.yaml"
export TENON_HTTP_ADDR=":8080"

go run ./examples/minimal-app
```

## 离线端到端集成测试

无需任何外部中间件，直接运行：

```bash
go test -race -v ./examples/minimal-app/...
```
