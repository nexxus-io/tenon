# Tenon 多模块发版指南（RELEASE.md）

Tenon 采用 Go **Monorepo + Multi-Module** 架构（根内核 + 10 个 `starters/*` + 6 个 `modules/*`）。本文说明首次发布 `v0.1.0` 及后续版本的标准操作流程。

## 1. 关于子模块中的 `replace => ../..`

在未发布首个正式 Tag 之前，各子模块 `go.mod` 中暂保留：

```gomod
require github.com/nexxus-io/tenon v0.0.0
replace github.com/nexxus-io/tenon => ../..
```

这样可以确保即使在没有 `go.work` 的环境下，单独进入任意子目录执行 `go test` 也能正常解析根内核。

**注意**：Go 工具链会忽略被外部仓库引用的子模块中的 `replace` 指令。因此正式发布供外部仓库 `go get` 拉取前，必须先发布根模块 Tag，再将子模块中的 `v0.0.0` 与 `replace` 更新为正式版本号。

## 2. 首次发布 `v0.1.0` 标准步骤

### 第一步：发布根内核模块 Tag

先确认根内核零外部依赖且 CI 全绿，然后推送根模块 Tag：

```bash
git tag v0.1.0
git push origin v0.1.0
```

等待 Go Module Proxy（或私有代理）可索引到 `github.com/nexxus-io/tenon@v0.1.0`。

### 第二步：将全部子模块指向正式根版本号并移除 `replace`

```bash
for mod in starters/*/go.mod modules/*/go.mod; do
  dir="$(dirname "$mod")"
  (
    cd "$dir"
    go mod edit -dropreplace=github.com/nexxus-io/tenon
    go mod edit -require=github.com/nexxus-io/tenon@v0.1.0
  )
done
```

提交变更并确认全仓 26 包测试通过（注意 `starters/nacos/go.mod` 勿随意运行 `go work sync`，保持 `google.golang.org/genproto` 间接锁定）。

### 第三步：为全部子模块打 Multi-Module Tag 并推送

Go Multi-Module 要求子模块 Tag 带有相对目录前缀（`<subdir>/vX.Y.Z`）：

```bash
VERSION="v0.1.0"

SUBMODS=(
  starters/nacos
  starters/yamlconfig
  starters/postgres
  starters/valkey
  starters/opensearch
  starters/gocron
  starters/s3
  starters/llm
  starters/kafka
  starters/prometheus
  modules/identity
  modules/authorization
  modules/organization
  modules/navigation
  modules/audit
  modules/dict
)

for sub in "${SUBMODS[@]}"; do
  git tag "${sub}/${VERSION}"
done

git push origin --tags
```

## 3. 日常本地开发

发版后如需在本地同时修改根内核与子模块，只需使用根目录本地 `go.work`（已加入 `.gitignore`，切勿提交）：

```bash
go work init .
go work use ./starters/nacos ./starters/yamlconfig ./starters/postgres ./starters/valkey \
            ./starters/opensearch ./starters/gocron ./starters/s3 ./starters/llm \
            ./starters/kafka ./starters/prometheus \
            ./modules/identity ./modules/authorization ./modules/organization \
            ./modules/navigation ./modules/audit ./modules/dict \
            ./examples/minimal-app
```
