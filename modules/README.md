# Modules

本目录存放 Tenon 的通用业务域模块（如 `identity`、`authorization`、`organization`、`navigation`、`audit`、`dict`）。

## 目录边界与约束

- 每个模块拥有独立的 `go.mod`，通过构造函数进行显式依赖注入并由 `tenon.App` 托管生命周期。
- 仅承载跨系统复用的通用业务域能力，**严禁**掺入任何上层业务仓专属逻辑或业务表结构。
- SQL 脚本必须兼容 Navicat，包含 `CREATE SCHEMA IF NOT EXISTS` 及完整的中文 `COMMENT ON TABLE / COLUMN`。
- 遵循单向依赖原则，严禁与根内核产生循环依赖。
