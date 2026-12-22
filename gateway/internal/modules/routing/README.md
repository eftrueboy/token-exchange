# routing 模块

**状态：** 已实现并集成（行为保持抽取）。
**风险等级：** R1（只读查询搬迁；无写入、无新表、无新迁移、无新错误语义，调用方仍将错误映射为 404）。
**范围依据：** `docs/engineering/ENGINEERING_RULES.md` 第二十一章；`gateway/internal/contracts/routing/README.md`。
**代码位置：** `gateway/internal/modules/routing/`。

## 1. 职责

本模块是模型别名解析的唯一提供方，负责：

- 实现 `contractrouting.Service.LookupAlias(ctx, alias) (Alias, error)`。
- 按既有语义查询 `model_aliases`：`alias = $1 AND enabled=TRUE`，取出 `provider` 与 `upstream_model`。
- 通过模块内 `Repository` 隔离数据源；`Repository` 由 `database.Querier` 实现，类型上只能查询，不能写入。

不负责：HTTP 错误映射（仍由调用方完成）、Provider 选择或上游请求、缓存/降级/重试、别名管理、数据库迁移、集成装配。

## 2. 公开接口与依赖

| 名称 | 说明 |
|---|---|
| `Service` | `contractrouting.Service` 别名，仅含 `LookupAlias` |
| `Alias` | `contractrouting.Alias` 别名，字段 `Provider`、`UpstreamModel` 均为 `string`，无 JSON tag |
| `Repository` | 模块内接口：`LookupAlias(ctx, alias) (Alias, error)`，错误必须原样返回 |
| `NewPostgresRepository(database.Querier) Repository` | 基于 `database.Querier` 的 Repository 构造器 |
| `NewService(Repository) Service` | 模块构造函数，返回 `contractrouting.Service` |

依赖方向：`modules/routing → contracts/routing`（只读）和 `infra/database`（只读查询接口）。模块不依赖 `store`、`httpapi`、`main` 或其他业务模块，不形成循环依赖。

依赖明细：

- `token-exchange/gateway/internal/contracts/routing`：公共契约，提供 `Service`、`Alias` 与 `MockService`，由契约窗口唯一维护。
- `token-exchange/gateway/internal/infra/database.Querier`：仅暴露 `Query` / `QueryRow`。
- `github.com/jackc/pgx/v5`：用于测试中对 `pgx.Row` / `pgx.Rows` 的替身及 `pgx.ErrNoRows` 断言。
- 数据库：沿用 `model_aliases`（迁移 `001_init.sql`），不新增表、列、索引或迁移。

## 3. 错误语义

| 场景 | 返回 | 说明 |
|---|---|---|
| 命中启用别名 | `Alias{Provider, UpstreamModel}`, `nil` | 字段逐字对应 `store.Alias` |
| 别名不存在 | `pgx.ErrNoRows`, 零值 `Alias` | `QueryRow.Scan` 原错误，未包装、未新增哨兵 |
| 别名存在但 `enabled = FALSE` | `pgx.ErrNoRows`, 零值 `Alias` | `WHERE enabled=TRUE` 过滤，与不存在同语义 |
| 数据库/查询/扫描失败 | 底层错误原样返回 | 不包装、不分类、不降级为默认别名 |

模块不引入任何新哨兵、不包装错误、不替换错误文本；调用方维持现状：任何 `LookupAlias` 错误都映射为 `404 unknown model alias: <alias>`，HTTP 错误 Schema、请求日志中的 Provider / UpstreamModel 取值均不变。

## 4. 装配状态

集成已完成：

```go
aliasSvc := routing.NewService(routing.NewPostgresRepository(st.DB()))
deps := httpapi.Deps{
    // ...
    AliasLookup: aliasSvc,
}
```

- `httpapi.Deps.AliasLookup` 已改为 `contractrouting.Service`。
- `chatCompletions` 不再回退 `deps.Store`；缺少服务时返回 500。
- `LookupAlias` 的任何错误仍映射为 404 `unknown model alias: <model>`。
- `main` 仅通过 `routing.NewService(routing.NewPostgresRepository(st.DB()))` 提供别名解析。

## 5. 旧代码移除状态

以下旧实现已从主工作区移除：

- `store.Alias` 与 `(*Store).LookupAlias`。
- `httpapi.AliasLookuper` 对 `store.Alias` 的签名依赖。
- `chatCompletions` 中的 `deps.Store` 别名回退分支。

调用方测试保留并通过 `contractrouting.MockService` 验证 404 映射与无 Store 回退。

## 6. 测试与验证

模块内测试文件：

- `service_test.go`：验证 `NewService` 将 alias 与 context 原样透传至 Repository、错误按身份原样返回、失败时返回零值 `Alias`（无 DB）。
- `repository_test.go`：用 fake `database.Querier` 校验 SQL 文本与参数、Scan 目标顺序，并断言 `pgx.ErrNoRows` 与数据库错误均按身份原样返回（无 DB）。
- `contract_test.go`：真实提供方经 `contractrouting.Service` 接口调用的契约测试，含编译期断言、成功与错误透传；另含 1 个真实 PostgreSQL 契约测试（缺 `TEST_DATABASE_URL` 时跳过）。
- `postgres_test.go`：真实 PostgreSQL 测试——启用别名解析、种子别名、禁用别名与不存在别名都返回 `pgx.ErrNoRows`，各自独立临时 schema（缺 `TEST_DATABASE_URL` 时跳过）。

本窗口执行：

```sh
go -C gateway test ./...
go -C gateway vet ./...
```

主控已在本地 PostgreSQL 执行并通过 2 个数据库测试；独立审核未发现代码阻塞：

```sh
TEST_DATABASE_URL='postgres://user:password@host:5432/database?sslmode=disable' \
  go -C gateway test -v ./internal/modules/routing/...
```

测试创建并删除随机命名的 `routing_test_*` 临时 schema，仅应用 `001_init.sql`，不接触业务 schema；需具备建 schema 与 `pgcrypto` 扩展权限。

## 7. 公共契约采纳状态

`gateway/internal/contracts/routing/` 由契约窗口建立，本模块只读依赖并正式实现该契约：

- `Service`、`Alias` 均为契约类型别名；`NewService` 返回 `contractrouting.Service`，`*service` 满足 `contractrouting.Service`。
- `contracts/routing/README.md` 第 5 节的四条提供方要求均已满足：既有查询语义、错误原样返回、不改变 404 映射与日志取值、补跑提供方契约测试。
- 未发现契约缺陷，无需提交契约变更申请。

## 8. 已知限制

- 未实现缓存、重试、降级、优先级选择或健康检查；查询行为与旧 store 完全一致。
- 不校验空 alias；空串交由数据库查询，通常返回 `pgx.ErrNoRows`，调用方映射为 404。
- 未实现别名管理写入；`model_aliases` 的维护仍属其他流程。
- 真实 PostgreSQL 测试已由主控执行通过；生产查询行为保持原样。
