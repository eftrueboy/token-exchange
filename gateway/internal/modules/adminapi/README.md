# adminapi 模块

M1 Admin API 的模块化试点实现。本模块只调整代码归属与依赖方向，不改变任何对外契约或业务事实。

## 1. 职责与所有权

本模块拥有：

- 六个 Admin Handler 与路由注册：`http.go`
- 只读 PostgreSQL Repository：`postgres.go`
- 模块内 HTTP 契约测试与 PostgreSQL 测试：`http_test.go`、`postgres_test.go`

模块不拥有数据表，不执行任何写入，不修改事实模型。经项目负责人批准，本模块作为只读读模型可直接查询以下四张表，该例外不扩展到其他模块：

- `request_logs`
- `usage_events`
- `model_aliases`
- `model_prices`

Repository 只依赖 `infra/database.Querier`（仅暴露 `Query` / `QueryRow`，没有 `Exec`），从接口层面保证无法写入。

## 2. 依赖的公共契约（只读）

| 契约 | 用途 |
|---|---|
| `internal/contracts/adminapi.Repository` | 六个查询方法接口；`PostgresRepository` 在编译期断言实现该接口 |
| `internal/contracts/adminapi` DTO | `RequestLogView`、`Overview`、`TimeseriesPoint`、`UsageEventView`、`ModelAliasView`、`ModelPriceView`、`ProviderView` |
| `internal/contracts/adminapi.MockRepository` | 标准 Mock；测试中断言其实现 `Repository` 接口 |
| `internal/contracts/httpapi.ErrorResponse` | 错误响应结构，由 `transport/httpjson.WriteError` 写入 |
| `internal/transport/httpjson` | JSON 与错误响应写入 |
| `internal/infra/database.Querier` | 只读查询接口 |

公共契约由契约窗口维护。本模块不得直接修改 `contracts/`；如需变更，必须提交契约变更申请。

## 3. 对外契约（必须保持不变）

### 3.1 路由

`NewHandler` 注册六个路由；鉴权由集成入口的 `X-Admin-Token` 中间件完成，不在本模块内。

| 方法 | 路径 | 查询参数 | 回退值 |
|---|---|---|---|
| GET | `/admin/requests` | `limit`，有效 1～200 | 20 |
| GET | `/admin/overview` | 无 | — |
| GET | `/admin/timeseries` | `hours`，有效 1～168 | 24 |
| GET | `/admin/usage/events` | `limit`，有效 1～200 | 20 |
| GET | `/admin/models` | 无 | — |
| GET | `/admin/providers` | 无 | — |

非法参数（缺失、非数字、越界、非正数）一律回退到默认值，不返回 400。

### 3.2 响应

- 成功为 `200`，`Content-Type: application/json`。
- 字段集合与 `docs/m1/api.md` 一致；不得新增、删除或重命名字段。
- 空列表返回 `null`（Go `nil` slice 经 `encoding/json` 编码），不得改为 `[]`。
- `/admin/providers` 优先按 `provider.Name` 从 `ProviderConfig.Providers`（`map[string]ProviderRuntime`）注入运行时 Base URL 与 Key 配置状态；映射不存在时，`tokenhub` 回退到旧的 `TokenHubBaseURL` / `TokenHubKeySet`，其他 Provider 保持零值。响应字段集合不变，且仅传递 `KeyConfigured` 布尔值，不返回 API Key。
- 错误为 `500`，结构固定为 `{"error":{"message":"<底层错误文本>","type":"gateway_error"}}`。

### 3.3 查询与表映射

| Handler | Repository 方法 | 涉及表 |
|---|---|---|
| `listRecentRequests` | `ListRecentRequests` | `request_logs` |
| `getOverview` | `GetOverview` | `request_logs`、`usage_events`、`model_aliases` |
| `getTimeseries` | `GetTimeseries` | `request_logs` |
| `listUsageEvents` | `ListUsageEvents` | `usage_events` |
| `listModels` | `ListModels` | `model_aliases`、`model_prices` |
| `listProviders` | `ListProviders` | `model_aliases` |

Overview 的 Token 聚合只统计 `event_type = 'llm_call'` 且 `usage_source = 'actual'` 的事件；`usage_source_dist` 统计全部用量事件。异常 Token（负数、小数、非数字字符串、超出 int64）按 0 处理，聚合和使用 `LEAST(..., maxint64)` 防止溢出。

## 4. 装配说明（供集成窗口执行）

本模块不直接修改 `httpapi/server.go` 或 `cmd/gateway/main.go`。集成窗口按以下方式装配：

```go
// 构造 Repository：deps.Store.DB() 返回 *pgxpool.Pool，满足 database.Querier。
adminRepository := adminmodule.NewPostgresRepository(deps.Store.DB())

// 构造 Handler：ProviderConfig 来自运行时配置，只传入 Key 是否已配置，不传入 API Key。
runtimeByProvider := make(map[string]adminmodule.ProviderRuntime, len(deps.Cfg.Providers))
for _, p := range deps.Cfg.Providers {
    runtimeByProvider[p.Name] = adminmodule.ProviderRuntime{
        BaseURL:       p.BaseURL,
        KeyConfigured: p.APIKey != "",
    }
}
adminHandler := adminmodule.NewHandler(adminRepository, adminmodule.ProviderConfig{
    Providers: runtimeByProvider,
    // 兼容旧单 Provider 装配：Providers 中不存在 tokenhub 时回退到这两个字段。
    TokenHubBaseURL: deps.Cfg.ProviderABaseURL,
    TokenHubKeySet:  deps.Cfg.ProviderAAPIKey != "",
})

// 由集成入口挂载鉴权中间件，再注册到 "/admin/"：
mux.Handle("/admin/", adminAuthMiddleware(deps.Cfg.AdminToken, adminHandler))
```

测试或本地注入可用 `contract.MockRepository` 替代 `PostgresRepository`，无需数据库。

## 5. 测试

```bash
# HTTP 契约测试（无需数据库）
go -C gateway test ./internal/modules/adminapi/...

# 全量测试与静态检查
go -C gateway test ./...
go -C gateway vet ./...
```

PostgreSQL 测试需要 `TEST_DATABASE_URL`，未设置时自动跳过：

```bash
TEST_DATABASE_URL='postgres://user:pass@host:5432/db?sslmode=disable' \
  go -C gateway test -v ./internal/modules/adminapi/...
```

每个 PostgreSQL 测试在独立 schema 中应用 `001`～`004` 迁移并在结束时删除 schema，不污染公共数据。契约测试覆盖总览字段、六个处理器的错误路径、参数边界回退、空列表 `null`、多 Provider 映射与 `tokenhub` 回退、未知 Provider 零值、API Key 不泄露、记录字段与请求上下文传递；PostgreSQL 测试覆盖六个查询、空表、非法 Token、聚合饱和、排序、时间窗口、成功率、模型/价格排序与 Provider 分组。

## 6. 已知限制（非本模块可单独修复）

以下属于公共契约、迁移或数据模型范畴，本模块仅记录，不自行修改：

- Admin 查询缺少服务端分页、筛选与稳定排序；当前 `ORDER BY created_at DESC` 在时间相同时不保证顺序。
- `/admin/models` 返回全部价格历史版本，且不含价格 `id` 与 `effective_from`。
- 数据库查询失败时，`500` 响应的 `message` 返回底层错误文本，可能泄露内部信息。
- 空列表在部分接口返回 `null`、部分返回 `[]` 的历史不一致，本模块按已发布契约保留 `null`。
- `request_logs.request_id` 为主键，无法表达同一请求的多次 attempt；状态字段无 CHECK 约束。
- 管理端鉴权方案属于 D-08，未确认前不得替换。
