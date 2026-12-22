# facts 模块

**状态：** 模块已实现并集成；正式实现含 `FinalizeNonStream`、`FinalizeStream`、`NormalizeUsage` 的 `internal/contracts/facts.Service`。主控已在本地 PostgreSQL 验证 7 个模块测试通过，HTTP 与 inference 集成回归通过。
**风险等级：** R2（事实链路）。本次仅搬迁、重构、契约对齐与流式第一阶段提供方实现，未改变事实语义、数据库结构或 API Schema。
**范围依据：** `docs/m1/partial-facts-scope.md`、`docs/m1/decisions.md` D-10；工程规范第二十一章。
**代码位置：** `gateway/internal/modules/facts/`。

## 1. 职责

本模块是非流式与流式第一阶段 Chat Completions 请求事实链路的唯一写入方，负责：

- 将一次已终结的请求结果与其唯一一条 `llm_call` Usage 写入同一本地数据库事务。
- 基于现有数据库唯一约束实现幂等：相同事实重复最终化为空操作；不同事实返回冲突。
- 对上游 Usage 做分类归一化，不补零、不伪造 Token。
- 使用脱离客户端取消、上限 10 秒的上下文完成落库。
- 流式取消由调用方固化 `Result.Status="error"`、`Result.ErrorCode="client_cancelled"`，模块不自行推断客户端上下文。

不负责：请求/尝试分表、历史迁移、Provider 状态码/首包时间/TTFT、价格与计费、对账、HA、对外部契约做破坏性变更。

## 2. 公开接口

公开契约由 `gateway/internal/contracts/facts`（契约窗口唯一维护）定义；本模块导出类型为其别名，保证提供方与调用方使用同一类型与同一哨兵：

| 名称 | 说明 |
|---|---|
| `Service` | `contractfacts.Service` 别名，含 `FinalizeNonStream`、`FinalizeStream` 与 `NormalizeUsage` |
| `Request` | `contractfacts.Request` 别名，请求身份与路由事实 |
| `Result` | `contractfacts.Result` 别名，终态结果与 `Usage` |
| `Usage` | `contractfacts.Usage` 别名，归一化后的 Usage 事实 |
| `ErrFactConflict` | `contractfacts.ErrFactConflict` 别名，调用方可用 `errors.Is` 识别 |
| `NewService(Transactor) Service` | 模块构造函数，返回 `contractfacts.Service`；`(*service).FinalizeStream` 复用 `FinalizeNonStream` 的事务、幂等、冲突与 10 秒脱离取消上下文逻辑 |
| `NormalizeUsage(json.RawMessage) Usage` | 包级便利 API，返回契约 `Usage`；`*service.NormalizeUsage` 实现契约方法并委托此函数 |
| `FinalizeTimeout` | 模块内部 API，10 秒上限常量 |
| `Transactor` | 模块内部 API，只要求 `Begin(ctx) (pgx.Tx, error)` |

依赖方向：`modules/facts → contracts/facts`（只读依赖）与 `infra/pgx`；集成层注入 `Transactor`（`*pgxpool.Pool` 满足）。模块不依赖 `httpapi`、`store`、`lifecycle` 或其他业务模块。

## 3. 依赖

- `token-exchange/gateway/internal/contracts/facts`：只读公共契约，提供 `Service`、`Request`/`Result`/`Usage` DTO、`ErrFactConflict` 与 `MockService`。
- `github.com/jackc/pgx/v5`：仅用于 `pgx.Tx` 类型与事务。`*pgxpool.Pool` 可直接注入。
- 数据库：沿用 `request_logs`、`usage_events`、迁移 `004_usage_idempotency.sql` 的唯一索引 `(request_id, attempt_id, event_type)`；依赖 `gen_random_uuid()`（`pgcrypto`）。
- 不引入新框架、新依赖、新表或新迁移。

## 4. 错误语义

| 场景 | 返回 | 调用方处理 |
|---|---|---|
| `status` 不是 `success`/`error` | `invalid non-stream status ...` | 视为编程错误；事务未开始 |
| `UpstreamModel` 为空 | `upstream model is required` | 视为编程错误；事务未开始 |
| `Usage.Details` 非合法 JSON | `usage details must be valid JSON` | 视为编程错误；事务未开始 |
| `Usage.Source` 非 `actual`/`unknown`/`invalid` | `invalid usage source ...` | 视为编程错误；事务未开始 |
| `FinalizeNonStream` 中 `Status=error` 且 `Usage.Source != unknown` | `error status requires unknown usage source ...` | 非流式失败请求强制 unknown，不得伪造 Usage |
| `FinalizeStream` 中 `Status=error` 且 `Source=actual` 但 Token 非法/缺失或 Details 非对象 | `actual usage requires ...` / `usage details must be a JSON object` | 流式错误不得伪造 actual 或携带非法 Token；仅保留已收到且合法的 Usage |
| `Usage.Details` 不是 JSON 对象 | `usage details must be a JSON object` | 视为编程错误；事务未开始 |
| `Source=actual` 但无合法 Token 或任一 Token 非法 | `actual usage requires a valid prompt_tokens or completion_tokens and no illegal token` | 视为编程错误；事务未开始 |
| `Source=unknown` 但 `prompt_tokens`/`completion_tokens` 非缺失或 `null` | `unknown usage must not contain prompt_tokens/completion_tokens` | 视为编程错误；事务未开始；未知 Usage 不得携带 Token |
| `Source=invalid` 但未保留 `raw_payload` 或非法 Token 值 | `invalid usage must preserve raw_payload or an illegal token value` | 视为编程错误；事务未开始 |
| 已存在同一 `request_id` 的终态事实但字段不同 | `ErrFactConflict` | 不覆盖既有事实；记录日志，不得返回成功 |
| 数据库 Begin/插入/锁行/提交失败 | 带阶段前缀的包装错误（如 `commit facts: ...`） | 显式失败；不得静默吞掉、不得返回成功响应 |
| 相同事实重复最终化 | `nil` | 幂等成功，不新增行 |

模块不变量（在事务开始前校验，不要求与 `NormalizeUsage` 输出逐字节一致）：
- 通用：`Details` 必须是 JSON 对象；`Source=unknown` 时 `prompt_tokens`/`completion_tokens` 只能缺失或为 `null`，允许保留无关字段；`Source=invalid` 时必须保留字符串 `raw_payload` 或非法 Token 值。
- `Source=actual` 时至少有一个合法非负 `int64` 的 `prompt_tokens`/`completion_tokens`，且任一出现的 Token 字段都不得非法。
- **流式错误 Usage 例外**（项目负责人已确认）：`FinalizeNonStream` 中 `Status=error` 强制 `Usage.Source=unknown`；`FinalizeStream` 中 `Status=error` 允许保留 `Source=actual`，前提是已收到且合法的 Token 通过 `actual` 校验；未收到合法 Usage 时仍为 `unknown`，非法数据只能分类为 `invalid`（保留原文），不得伪造 `actual`。该例外同时适用于流式取消（`client_cancelled`）与流式上游断开/失败。

事务边界与锁顺序固定为 `request_logs → usage_events`。任何错误回滚本次写入；不自动重试上游、不重试提交结果不确定的事务。非流式失败与无合法 Usage 的流式取消/失败落库为 `status=error`、`usage_source=unknown`；带合法 Usage 的流式取消/失败落库为 `status=error`、`usage_source=actual`，不伪造成功 Usage。流式取消的 `error_code=client_cancelled` 由调用方固化。`usage_events.status='success'` 仅表示事实行写入成功，不代表请求成功。最终化上下文由模块内部构造：`context.WithTimeout(context.WithoutCancel(parent), 10s)`，调用方传入 `r.Context()` 即可。

## 5. 已知限制

- 流式第一阶段仅提供 `FinalizeStream` 事实最终化能力；集成入口尚未切换到该契约，旧流式路径仍可能把失败记为成功。Provider 状态码、首包时间、TTFT、SSE 中断错误分类与用法完整性状态延后。
- 不实现完整 R2 设计：无 `requests`/`request_attempts` 分表、无历史回填、无状态机细化、无客户端 Idempotency-Key 与响应重放。
- 不实现提交结果不确定查询、自动重试或 fail-stop；失败显式返回并记录日志。
- `usage_source=actual` 仍可能表示部分 Token；未拆分“用量完整性状态”。
- 无对账、无 advisory lock/HA/fencing。
- 目标数据库必须已应用迁移 `004_usage_idempotency.sql`；否则幂等仅由应用层比较保证。
- 旧实现 `gateway/internal/store/facts.go`、`usage.go` 及其测试已从主工作区移除；当前仅保留 `modules/facts` 一套写入实现。

## 6. 装配说明（由集成窗口执行，本模块不修改）

1. `store.Store.Begin(ctx)` 已提供事务入口，`*store.Store` 满足 `facts.Transactor`；`main` 通过 `facts.NewService(st)` 构造服务并注入 `inference`。
2. 将该句柄通过 `facts.NewService(...)` 构造为 `facts.Service`，注入 `httpapi.Deps`。
3. 在 `chat.go` 的非流式成功/失败分支中，用 `facts.NormalizeUsage`、`facts.Request`、`facts.Result` 组装参数，调用 `facts.Service.FinalizeNonStream(r.Context(), ...)`；可移除原 `persistNonStreamFacts` 中的 `WithoutCancel`/`WithTimeout`，模块内部已保证 10 秒脱离取消上下文。
4. 流式路径改为经注入的 `contractfacts.Service.FinalizeStream` 最终化事实，取消时由调用方固化 `Result.Status="error"`、`Result.ErrorCode="client_cancelled"`，并传入归一化 Usage：已收到且合法的 Usage 保留 `actual`，否则为 `unknown`；上游断开/失败同样可保留合法 `actual`。鉴权中间件、路由与 Admin 装配保持不变。
5. 装配后运行全量 `go -C gateway test ./...` 与 `go -C gateway vet ./...`，并按 `partial-facts-scope.md` 执行真实 PostgreSQL 测试。

示意（仅说明依赖方向，不代表已修改集成入口）：

```go
factsSvc := facts.NewService(pool) // pool 满足 facts.Transactor
err := factsSvc.FinalizeNonStream(r.Context(), facts.Request{
    RequestID: lc.RequestID, AttemptID: lc.AttemptID,
    TenantID: lc.TenantID, UserID: lc.UserID, APIKeyID: lc.APIKeyID,
    ModelAlias: lc.ModelAlias, Provider: lc.Provider, UpstreamModel: lc.UpstreamModel,
}, facts.Result{
    Status: "success", HTTPStatus: resp.HTTPStatus, LatencyMs: latency,
    Usage: facts.NormalizeUsage(parsed.Usage),
})
```

## 7. 公共契约采纳状态

`gateway/internal/contracts/facts/` 已由契约窗口建立，本模块只读依赖并正式实现该契约：

- `Service`、`Request`、`Result`、`Usage`、`ErrFactConflict` 均为契约类型/哨兵的别名；`NewService` 返回 `contractfacts.Service`，`*service` 实现 `FinalizeNonStream`、`FinalizeStream` 与 `NormalizeUsage`，满足 `contractfacts.Service`。
- 契约 README 第 5 节待配合事项 1（哨兵身份）、2（类型切换）、3（真实提供方契约测试）已由本模块与 `contract_test.go` 解决。
- 未发现契约缺陷，无需提出契约变更申请。
- 调用方统一使用 `contractfacts.ErrFactConflict`；旧 store 哨兵与旧实现已移除。

## 8. 迁移申请

无需新增迁移。流式第一阶段沿用现有 `request_logs`、`usage_events` 与 `004_usage_idempotency.sql`，不新增 `stream`/`ttft_ms`/`error_type`/`usage_status` 列。迁移的生产预检、重复键检查与维护窗口演练仍未完成，属于主控窗口/迁移窗口职责，本次未执行。

## 9. 测试与验证

模块内测试文件：

- `usage_test.go`：Usage 分类、非法 Token 保留原文、边界值（无 DB）。
- `api_test.go`：入参校验与两条校验路径的非流式/流式模块不变量（`TestFinalizeNonStreamInvariants`、`TestFinalizeStreamInvariants`，覆盖流式 error+actual 放行、非法 Token/伪造 actual 拒绝、非流式 error+actual 拒绝）、`NormalizeUsage` 输出满足两条路径不变量、上下文脱离调用方取消且带 10 秒上限、固定合法 UUID fixture 校验（无 DB，`capturingTransactor` 不触碰真实数据库）。
- `contract_test.go`：真实提供方契约测试——编译期断言 `*service` 与 `NewService` 满足 `contractfacts.Service`、`ErrFactConflict` 与契约哨兵同一、经契约接口调用 `FinalizeNonStream`、`FinalizeStream`（含取消上下文脱离）与 `NormalizeUsage`（与包级函数逐字段比对）；含 2 个 PostgreSQL 测试（非流式冲突识别、流式成功/幂等/冲突/取消+actual/失败+actual，缺 `TEST_DATABASE_URL` 跳过）。
- `postgres_test.go`：5 个真实 PostgreSQL 测试——非流式幂等与冲突字段、事务回滚（断言错误必须包装 `insert usage fact` 与 `injected usage failure`，命中 `usage_events` 拒绝触发器且回滚后计数为 0）、并发幂等、004 唯一索引拒绝重复、`TestFinalizeStreamPostgres`（流式成功、重复幂等、冲突、取消 `error`+`client_cancelled`+actual 字段断言与冲突、失败+actual、取消+unknown）；缺少 `TEST_DATABASE_URL` 时自动跳过。

**当前状态：** 上一轮 4 个真实 PostgreSQL 测试已由主控确认通过；本轮流式错误 Usage 例外调整后本窗口未执行真实 PostgreSQL 测试（`TEST_DATABASE_URL` 未设置，7 个测试均 SKIP），不得将本轮数据库测试记为已通过，仍由主控窗口统一复验。

执行真实数据库测试：

```sh
TEST_DATABASE_URL='postgres://user:password@host:5432/database?sslmode=disable' \
  go -C gateway test -v ./internal/modules/facts
```

测试会创建并删除随机命名的 `fact_test_*` 临时 schema，不接触业务 schema；需具备建 schema 与 `pgcrypto` 扩展权限。
