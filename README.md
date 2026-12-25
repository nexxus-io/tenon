<p align="center">
  <img src="./tenon.png" alt="Tenon Logo" width="240" />
</p>

# Tenon

**Tenon** 是一个采用 **单仓多模块（Monorepo + Multi-Module）** 架构设计的 Go 通用后端底座框架，强调极简内核、显式装配、严格单向依赖与多实例隔离。

## 核心架构原则

1. **极简内核**：根模块（`github.com/nexxus-io/tenon`）仅依赖 Go 标准库，提供 `App`/`Module` 生命周期托管、标准 SPI 定义与统一错误模型 `errx`，绝不引入重型中间件驱动。
2. **按需引入，严格单向依赖**：`上层应用 -> modules/ 与 starters/ -> tenon 根内核`，所有 Starter 与 Module 各自独立 `go.mod`，彼此零交叉依赖、零循环依赖。
3. **显式装配，拒绝黑盒**：禁止使用 `init()` 隐式注册，统一通过构造函数显式依赖注入并由 `tenon.App` 托管启动顺序、聚合健康检查与逆序优雅停机。
4. **配置三层覆盖与 Fail-Fast**：优先级遵循 `Starter 内置默认值 < 外部配置源（Nacos / YAML） < 代码级 Functional Options`；所有 Starter 支持多实例隔离；关键连接参数（主机、DSN、密码、API Key）缺失时启动即报错，绝不静默回退 `127.0.0.1`。
5. **鉴权安全红线**：采用 Opaque Token（`ka1.`/`kr1.`）+ Valkey DB0 `{auth}` Lua 原子会话；正常鉴权请求绝不查 PostgreSQL，Valkey 故障或策略更新中返回 `503` 绝不降级放行。

---

## 快速接入指南（按需引入）

外部项目只需按需引入根内核及实际用到的 Starter / Module，零多余传递依赖：

```bash
# 1. 引入零依赖根内核
go get github.com/nexxus-io/tenon@v0.1.0

# 2. 按需引入外部组件 Starters（例如本地 YAML、PostgreSQL、Valkey、S3、Kafka、Prometheus）
go get github.com/nexxus-io/tenon/starters/yamlconfig@v0.1.0
go get github.com/nexxus-io/tenon/starters/postgres@v0.1.0
go get github.com/nexxus-io/tenon/starters/valkey@v0.1.0

# 3. 按需引入通用业务域 Modules（例如认证、RBAC 授权、组织树、系统字典）
go get github.com/nexxus-io/tenon/modules/identity@v0.1.0
go get github.com/nexxus-io/tenon/modules/authorization@v0.1.0
```

> 多模块发版与打标说明见 [RELEASE.md](./RELEASE.md)。

---

## 双模式配置接入示例

### 模式 A：轻量本地 YAML 文件模式（脱离 Nacos 零依赖启动）

```go
package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"time"

	"github.com/nexxus-io/tenon"
	"github.com/nexxus-io/tenon/httpserver"
	"github.com/nexxus-io/tenon/starters/postgres"
	"github.com/nexxus-io/tenon/starters/yamlconfig"
)

func main() {
	ctx := context.Background()

	// 1. 加载本地 YAML 配置（支持可选轮询热重载）
	cfgSource, err := yamlconfig.New(nil,
		yamlconfig.WithFilePath("./config.yaml"),
		yamlconfig.WithWatchInterval(5*time.Second),
	)
	if err != nil {
		log.Fatal(err)
	}
	if err := cfgSource.Start(ctx); err != nil {
		log.Fatal(err)
	}
	defer func() { _ = cfgSource.Stop(context.Background()) }()

	// 2. 通过 Sub() 显式装配 PostgreSQL 与带四大标准中间件的 HTTP 服务
	pg, err := postgres.New(cfgSource.Sub("postgres.primary"), postgres.WithInstanceName("postgres-primary"))
	if err != nil {
		log.Fatal(err)
	}
	srv := httpserver.New(
		httpserver.WithAddr(":8080"),
		httpserver.WithMiddleware(
			httpserver.RequestID(),
			httpserver.Recovery(slog.Default()),
			httpserver.AccessLog(slog.Default()),
			httpserver.CORS(httpserver.CORSConfig{AllowedOrigins: []string{"https://app.example.com"}, AllowCredentials: true}),
		),
	)

	// 3. 交由 tenon.App 托管正序启动、聚合健康检查与信号优雅停机
	app := tenon.NewApp(tenon.WithName("my-lite-service"), tenon.WithModules(pg, srv))
	srv.Router().HandleFunc("GET /healthz", httpserver.HealthHandler(app.HealthCheck))
	srv.Router().HandleFunc("GET /api/v1/ping", func(w http.ResponseWriter, _ *http.Request) {
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"message": "pong"})
	})

	if err := app.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
```

### 模式 B：生产 Nacos 配置中心 + 全栈业务域模式

完整可运行组合根示例见 [`examples/minimal-app`](./examples/minimal-app)（串联 `Nacos + PostgreSQL + 多实例 Valkey DB0/DB1 + 全部 6 个业务域 Modules + HTTP`）：

```bash
# 运行离线端到端集成测试（零外部中间件依赖）
go test -race -v ./examples/minimal-app/...

# 连接真实 Nacos / PostgreSQL / Valkey 启动（配置样例见 examples/minimal-app/config.example.yaml）
export TENON_NACOS_ADDRS="10.0.0.10:8848"
export TENON_NACOS_DATA_ID="tenon-minimal-app.yaml"
export TENON_HTTP_ADDR=":8080"
go run ./examples/minimal-app
```

---

## 数据库初始化清单（Navicat 兼容）

全部 6 个通用业务域模块的建表 SQL 均满足：包含 `CREATE SCHEMA IF NOT EXISTS`、无跨 Schema 外键冲突（可任意顺序直接拖入 Navicat 执行）、32 位无连字符 hex UUID 主键、以及完整的中文 `COMMENT ON TABLE / COLUMN`；同时也均导出 `SchemaSQL() string` 与 `Migrate(ctx, *pgxpool.Pool) error` 供代码显式执行：

| 模块 | Schema 名称 | 核心表 | Navicat 可执行 SQL 文件 |
| :--- | :--- | :--- | :--- |
| `modules/identity` | `identity` | `users`、`login_logs` | [`modules/identity/sql/001_identity.sql`](./modules/identity/sql/001_identity.sql) |
| `modules/authorization` | `authz` | `roles`、`permissions`、`role_permissions`、`user_roles` | [`modules/authorization/sql/001_authorization.sql`](./modules/authorization/sql/001_authorization.sql) |
| `modules/organization` | `organization` | `organizations`、`user_organizations` | [`modules/organization/sql/001_organization.sql`](./modules/organization/sql/001_organization.sql) |
| `modules/navigation` | `navigation` | `menus` | [`modules/navigation/sql/001_navigation.sql`](./modules/navigation/sql/001_navigation.sql) |
| `modules/audit` | `audit` | `events` | [`modules/audit/sql/001_audit.sql`](./modules/audit/sql/001_audit.sql) |
| `modules/dict` | `dict` | `dict_types`、`dict_items` | [`modules/dict/sql/001_dict.sql`](./modules/dict/sql/001_dict.sql) |

---

## 内置 HTTP 路由与权限码速查表

| 所属模块 | Method & Path | 认证要求 | 所需 RBAC 权限码 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `modules/identity` | `POST /api/v1/auth/login` | 公开 | — | 账号口令登录，颁发 `ka1.`/`kr1.` Opaque Token（支持可选 `HttpOnly; SameSite=Strict` Refresh Cookie） |
| `modules/identity` | `POST /api/v1/auth/refresh` | 公开 | — | Refresh Token 原子轮换与重放检测（开启 Cookie 时优先读 Cookie，为空回退 JSON Body） |
| `modules/identity` | `POST /api/v1/auth/logout` | 需登录 | — | 吊销当前会话（开启 Cookie 时同步下发 `MaxAge: -1` 清除 Cookie） |
| `modules/identity` | `GET /api/v1/auth/me` | 需登录 | — | 获取当前登录用户信息 |
| `modules/identity` | `GET /api/v1/auth/permissions` | 需登录 | — | 获取当前用户角色、权限码与组织归属快照 |
| `modules/identity` | `POST /api/v1/auth/password` | 需登录 | — | 修改个人密码并吊销全部既有会话 |
| `modules/identity` | `GET /api/v1/admin/users` | 需登录 | `tenon:user:read` | 分页查询用户列表（支持 `keyword`、`status`、`page`、`page_size`） |
| `modules/identity` | `POST /api/v1/admin/users` | 需登录 | `tenon:user:create` | 管理员新建用户 |
| `modules/identity` | `PUT /api/v1/admin/users/{id}` | 需登录 | `tenon:user:update` | 编辑用户基本资料与启用/禁用（禁用默认同步吊销全部活跃会话） |
| `modules/identity` | `POST /api/v1/admin/users/{id}/reset-password` | 需登录 | `tenon:user:reset-password` | 管理员重置密码（支持 `must_change_password`，默认 `true`）并强制吊销全部活跃会话 |
| `modules/authorization` | `GET /api/v1/admin/authz/roles` | 需登录 | `tenon:role:read` | 查看角色列表 |
| `modules/authorization` | `POST /api/v1/admin/authz/roles` | 需登录 | `tenon:role:create` | 新增自定义角色 |
| `modules/authorization` | `PUT /api/v1/admin/authz/roles/{role_id}` | 需登录 | `tenon:role:update` | 编辑自定义角色名称与描述 |
| `modules/authorization` | `DELETE /api/v1/admin/authz/roles/{role_id}` | 需登录 | `tenon:role:delete` | 删除自定义角色（硬保护禁止删除 `is_system=true` 内置角色）并清理关联权限与用户绑定 |
| `modules/authorization` | `GET /api/v1/admin/authz/roles/{role_id}/permissions` | 需登录 | `tenon:role:read` | 查询指定角色已分配的权限码列表 |
| `modules/authorization` | `PUT /api/v1/admin/authz/roles/{role_id}/permissions` | 需登录 | `tenon:role:update` | 配置角色权限点并触发 `policyVersion` 热同步 |
| `modules/authorization` | `PUT /api/v1/admin/authz/users/{user_id}/roles` | 需登录 | `tenon:user-role:assign` | 分配用户角色并精准失效用户授权缓存 |
| `modules/authorization` | `GET /api/v1/admin/authz/permissions` | 需登录 | `tenon:permission:read` | 查看已注册权限点目录 |
| `modules/organization` | `GET /api/v1/admin/organizations/tree` | 需登录 | `tenon:org:read` | 获取完整组织架构树 |
| `modules/organization` | `POST /api/v1/admin/organizations/` | 需登录 | `tenon:org:create` | 新增组织节点 |
| `modules/organization` | `PUT /api/v1/admin/organizations/{id}` | 需登录 | `tenon:org:update` | 编辑或移动组织节点（物化路径防成环） |
| `modules/organization` | `DELETE /api/v1/admin/organizations/{id}` | 需登录 | `tenon:org:delete` | 删除组织（有子节点或成员时禁止删除） |
| `modules/organization` | `GET /api/v1/admin/organizations/{id}/members` | 需登录 | `tenon:org:read` | 查询组织成员列表（含 `user_id`、`is_primary`、`joined_at`） |
| `modules/organization` | `POST /api/v1/admin/organizations/{id}/members` | 需登录 | `tenon:org:member-manage` | 绑定用户组织归属（支持主组织切换） |
| `modules/organization` | `DELETE /api/v1/admin/organizations/{id}/members/{user_id}` | 需登录 | `tenon:org:member-manage` | 移除用户组织归属 |
| `modules/navigation` | `GET /api/v1/navigation/menus/me` | 需登录 | — | 获取当前用户有权限的动态菜单树（自动裁剪空目录） |
| `modules/navigation` | `GET /api/v1/admin/navigation/menus` | 需登录 | `tenon:menu:read` | 获取管理端完整菜单树 |
| `modules/navigation` | `POST /api/v1/admin/navigation/menus` | 需登录 | `tenon:menu:create` | 新增菜单/目录/按钮/外链 |
| `modules/navigation` | `PUT /api/v1/admin/navigation/menus/{id}` | 需登录 | `tenon:menu:update` | 编辑菜单属性与 `parent_id`（物化路径防成环校验） |
| `modules/navigation` | `DELETE /api/v1/admin/navigation/menus/{id}` | 需登录 | `tenon:menu:delete` | 删除菜单节点 |
| `modules/audit` | `GET /api/v1/audit/events` | 需登录 | `tenon:audit:read` | 分页条件查询系统审计事件（支持 `actor_id`、`outcome`、`action`、`target_kind` 及 RFC3339 `from`/`to`） |
| `modules/dict` | `GET /api/v1/dict/{type_code}/items` | 需登录 | — | 按类型编码查询启用字典项（走 Valkey 读穿透缓存） |
| `modules/dict` | `GET /api/v1/admin/dict/types` | 需登录 | `tenon:dict:read` | 查看字典类型列表 |
| `modules/dict` | `POST /api/v1/admin/dict/types` | 需登录 | `tenon:dict:create` | 新增字典类型 |
| `modules/dict` | `GET /api/v1/admin/dict/types/{code}/items` | 需登录 | `tenon:dict:read` | 查看指定字典类型的完整字典项（含 `disabled` 状态） |
| `modules/dict` | `DELETE /api/v1/admin/dict/types/{code}` | 需登录 | `tenon:dict:delete` | 删除字典类型并清理缓存 |
| `modules/dict` | `POST /api/v1/admin/dict/items` | 需登录 | `tenon:dict:create` | 新增字典项并主动失效缓存 |
| `modules/dict` | `PUT /api/v1/admin/dict/items/{id}` | 需登录 | `tenon:dict:update` | 编辑字典项并主动失效缓存 |
| `modules/dict` | `DELETE /api/v1/admin/dict/items/{id}` | 需登录 | `tenon:dict:delete` | 删除字典项并主动失效缓存 |

---

## 能力矩阵一览

### 根内核（`github.com/nexxus-io/tenon`，纯标准库，零外部依赖）

| 包路径 | 核心能力与主要类型 |
| :--- | :--- |
| `tenon`（根包） | `App` 生命周期托管（正序 `Init`/`Start`、启动失败自动逆序回滚、信号监听与逆序优雅 `Stop`）、`Module` 接口、`HealthChecker` 聚合健康检查 |
| `tenon/config` | `ConfigSource` SPI（`Decode` / `Sub` / `Watch`）、`Bind[T]` 三层覆盖 + `Validator` Fail-Fast、`config.Duration`（字符串/纳秒时长解码）、`config.SubKeys`（子节点发现）与 `MemorySource` |
| `tenon/httpserver` | 基于标准库 `net/http`（Go 1.22+ `ServeMux`）的 `Router`、`StdServer`、`WriteJSON`/`WriteError`/`HealthHandler`，以及四大生产中间件：`RequestID`、`Recovery`、`CORS`、`AccessLog` |
| `tenon/errx` | 统一错误模型 `Error`（错误码、HTTP 状态码映射、不可变链式修饰、`Unwrap`/`Is`/`FromError`） |
| `tenon/event` | `Event` / `Envelope` / `Publisher` / `Subscriber` / `Bus` SPI，内置并发安全进程内总线 `InMemoryBus` |
| `tenon/search` | 超级索引与全文检索 `Engine` SPI 与 `NoopEngine` |
| `tenon/storage` | 对象存储 `Store` SPI 与内存测试实现 `MemoryStore` |
| `tenon/cron` | 定时任务调度 `Scheduler` SPI 与 `JobSpec` 校验 |
| `tenon/ai` | 按能力解耦的大模型 SPI：`ChatClient`（含流式）、`Embedder`、`Reranker` |

### Starters（各自独立 `go.mod`，共 11 个）

| 模块路径 | 底层驱动 | 核心能力与内置安全约束 |
| :--- | :--- | :--- |
| `starters/nacos` | `nacos-sdk-go/v2` + `yaml.v3` | `config.ConfigSource`（YAML/JSON、`Sub`、长轮询热更新）；默认 `LogDir`/`CacheDir` 指向系统临时目录；`ServerAddrs`/`DataID` 缺失即报错 |
| `starters/yamlconfig` | `gopkg.in/yaml.v3` | 本地 YAML/JSON 文件配置源（`config.ConfigSource`），支持 `Sub()` 与可选文件轮询热重载；`FilePath` 缺失或文件不存在即报错 |
| `starters/postgres` | `jackc/pgx/v5`（`pgxpool`） | 托管 `*pgxpool.Pool` 连接池、启动 `Ping` 探测与优雅关闭；显式主机与密码默认必填（支持 `AllowEmptyPassword` 显式放行） |
| `starters/valkey` | `valkey-io/valkey-go` | 托管 `valkey.Client`、支持多实例 DB 隔离（如 DB0 鉴权 / DB1 缓存）、默认关闭客户端缓存；`Addrs`/`Password` 默认必填 |
| `starters/opensearch` | `opensearch-go/v4` | 实现 `search.Engine`；支持多节点、BasicAuth、自定义 `RoundTripper`；`Addresses` 缺失即报错 |
| `starters/gocron` | `go-co-op/gocron/v2` | 实现 `cron.Scheduler`（动态注册/移除、超时控制与 `OverlapSkipIfRunning` 防重入）；停机优雅等待在途任务退出 |
| `starters/s3` | `minio-go/v7`（S3 v4 协议） | 实现 `storage.Store`，兼容 **RustFS**、MinIO、AWS S3、阿里云 OSS；默认 `ForcePathStyle: true`（可切换 DNS Style），`Endpoint`/`AccessKey`/`SecretKey` 缺失即报错 |
| `starters/llm` | **纯标准库 `net/http`** | 实现 `ai.ChatClient`（含 SSE 流式）、`ai.Embedder`、`ai.Reranker`；兼容 OpenAI / DeepSeek / Qwen / vLLM / Ollama / SiliconFlow；`BaseURL`/`APIKey` 默认必填 |
| `starters/kafka` | `twmb/franz-go`（纯 Go 零 CGo） | 实现 `event.Bus`，支持 Partition Key、Header 透传、Consumer Group、SASL/TLS；`Brokers`/SASL 凭据缺失 Fail-Fast 报错 |
| `starters/prometheus` | `prometheus/client_golang` | 多实例独立 `prometheus.NewRegistry()`，提供 `/metrics` Handler、`ObserveRequest` 及防高基数 `httpserver.Middleware`（`r.Pattern` / `unmatched`） |
| `starters/ginserver` | `gin-gonic/gin` | 可选 Gin HTTP 服务 Starter（实现 `httpserver.Server`/`Router`），自动兼容 Go 1.22+ `{id}`→`:id` 与 `r.PathValue`，内置 `RequestID -> Prometheus -> Recovery -> AccessLog -> CORS` 链，导出 `Engine()`/`Group()`/`WrapMiddleware()` |

---

## 本地多模块联调与全量验收

```bash
# 初始化本地工作区并加入全部子模块（使用 go work use，避免 go work sync）
go work init .
go work use ./starters/nacos ./starters/yamlconfig ./starters/postgres ./starters/valkey \
            ./starters/opensearch ./starters/gocron ./starters/s3 ./starters/llm \
            ./starters/kafka ./starters/prometheus ./starters/ginserver \
            ./modules/identity ./modules/authorization ./modules/organization \
            ./modules/navigation ./modules/audit ./modules/dict \
            ./examples/minimal-app

# 全仓 27 个包无缓存竞态检测与单元测试
go test -race -count=1 ./... \
  ./starters/nacos/... ./starters/yamlconfig/... ./starters/postgres/... ./starters/valkey/... \
  ./starters/opensearch/... ./starters/gocron/... ./starters/s3/... ./starters/llm/... \
  ./starters/kafka/... ./starters/prometheus/... ./starters/ginserver/... \
  ./modules/identity/... ./modules/authorization/... ./modules/organization/... \
  ./modules/navigation/... ./modules/audit/... ./modules/dict/... \
  ./examples/minimal-app/...

# 验证根模块零外部依赖
GOWORK=off go list -m all
```

## 演进里程碑

- [x] **Stage 0**：仓库初始化与目录骨架搭建
- [x] **Stage 1**：根内核（Core & SPI）实现与单元测试（纯标准库，零外部依赖）
- [x] **Stage 2**：核心与扩展 Starters 落地
- [x] **Stage 3**：6 个通用业务域 Modules 迁移与新增（含全新 `modules/dict`）
- [x] **Stage 4**：最小可运行示例（`examples/minimal-app`）与全仓验收
- [x] **Stage 5**：`httpserver` 四大中间件、`starters/s3`、`starters/yamlconfig`、`starters/kafka`、`starters/prometheus`
- [x] **Stage 6**：外部接入完备性自检、GitHub Actions CI 配置、`RELEASE.md` 发版指南与 `README.md` 终审
- [x] **v0.1.1 升级包**：根内核 `config.Duration`/`config.SubKeys`、新增 `starters/ginserver`、核心 Starter 时长配置升级与 `identity` 状态常量导出
- [x] **v0.1.4 增量升级包**：补齐 6 大业务域管理端闭环路由（用户 CRUD 与重置密码/禁用吊销会话、可选 `HttpOnly` Refresh Cookie、角色读写删与系统角色硬保护、组织成员列表、菜单编辑与防成环、审计 `target_kind` + RFC3339 时间区间、管理端完整字典项查询）

## 许可证

本项目遵循 [LICENSE](./LICENSE) 中的许可协议。
