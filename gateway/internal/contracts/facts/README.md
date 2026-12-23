# facts 公共契约

**状态：** 已建立，facts 提供方已正式采纳（类型与哨兵统一为契约别名）；归一化与流式最终化（第一阶段）已纳入契约 `Service`；集成装配待集成窗口处理。
**维护方：** 契约窗口唯一维护；其他窗口只读，变更需提交申请。
**位置：** `gateway/internal/contracts/facts/`。

## 1. 契约内容

| 文件 | 内容 |
|---|---|
| `types.go` | `Service`（`FinalizeNonStream`、`FinalizeStream`、`NormalizeUsage`）、`Request` / `Result` / `Usage` DTO、`ErrFactConflict` |
| `mock.go` | 标准 `MockService`，含 `FinalizeNonStreamFunc`、`FinalizeStreamFunc` 与 `NormalizeUsageFunc` |
| `contract_test.go` | 调用方经接口调用与归一化、Mock 参数与错误行为、提供方桩语义、冲突错误语义、`Service` 形状与 DTO 字段镜像 |

## 2. 兼容性

- `Request` / `Result` / `Usage` 的字段名、类型与顺序与 `internal/modules/facts` 原导出 API 一致；提供方现已将这些类型及 `Service`、`ErrFactConflict` 改为本契约的别名，双方使用同一类型与同一哨兵。
- `FinalizeStream(ctx, Request, Result) error` 复用现有 DTO，不新增流式 DTO、列或 HTTP Schema；依据 `docs/m1/streaming-facts-design.md` §10、§12 与 `docs/m1/decisions.md` D-11，M1 确认零迁移方案 1（不新增 `stream` / `ttft_ms` / `error_type` / `usage_status` 列，分析字段与方案 2 延后到 M2/M3）。
- 取消口径：客户端取消落库为 `request_logs.status='error'`、`error_code='client_cancelled'`；取消计入 `success_rate` 分母但不计成功。`usage_events.status='success'` 仅表示事实行写入成功，不表示请求成功。
- 最终化上下文由提供方负责：10 秒有界、脱离调用方取消；最终化失败只记录结构化日志、指标和告警，不自动重试、不 fail-stop。首包前失败返回 500，首包后不得改变已发送的 HTTP 状态；SSE 中断仅关闭连接，不新增 SSE 错误事件、不伪造 `[DONE]`。
- `ErrFactConflict` 文本保持 `request facts conflict with an existing terminal record`；调用方用 `errors.Is(err, contractfacts.ErrFactConflict)` 判断。流式最终化不新增错误分类或哨兵。
- Provider 状态码、首块时间和 TTFT 契约延后，第一阶段不纳入本契约、不落库。
- DTO 不带 JSON tag：它们是服务层类型，不是 HTTP Schema。本轮仅扩展公共契约接口，不改变 HTTP Schema、数据库结构或既有事实行为。
- `FinalizeTimeout` 仍属于模块内部 API，未提升为公共契约。

## 3. 影响模块

- `facts`（提供方）：已正式采纳类型与哨兵别名；需实现 `NormalizeUsage` 与 `FinalizeStream` 才能满足扩展后的 `Service`。该改动属 facts 窗口职责，契约窗口未修改模块。
- `httpapi`（调用方）：只依赖本包的接口与 DTO，通过 `Service.NormalizeUsage` 做归一化、通过 `Service.FinalizeStream` 最终化流式事实，不得导入 `modules/facts`；测试使用 `MockService`。
- 集成窗口：负责把提供方注入调用方，统一错误哨兵，并移除调用方对 `modules/facts` 的直接依赖（见第 5 节）。

## 4. Mock 使用方式

```go
mock := &contractfacts.MockService{
    FinalizeNonStreamFunc: func(ctx context.Context, req contractfacts.Request, result contractfacts.Result) error {
        return nil
    },
    FinalizeStreamFunc: func(ctx context.Context, req contractfacts.Request, result contractfacts.Result) error {
        // 断言 req/result，例如取消时 result.Status="error"、result.ErrorCode="client_cancelled"
        return nil // 或 contractfacts.ErrFactConflict 等错误
    },
    NormalizeUsageFunc: func(raw json.RawMessage) contractfacts.Usage {
        return contractfacts.Usage{Details: raw, Source: "unknown"}
    },
}
svc := mock // 满足 contractfacts.Service，可注入 httpapi 依赖
```

未配置 `FinalizeNonStreamFunc` / `FinalizeStreamFunc` 时分别返回 `FinalizeNonStream is not configured` / `FinalizeStream is not configured`；未配置 `NormalizeUsageFunc` 时 `NormalizeUsage` 直接 panic `NormalizeUsage is not configured`（该方法无 error 返回值，必须显式失败，避免静默返回空 Usage 被误判为已归一化）。

## 5. 验证与集成窗口下一步

**提供方采纳状态：** 类型与哨兵别名已采纳；真实测试位置与主控验证结论见下表。本轮新增 `FinalizeStream` 为流式第一阶段契约能力，提供方实现与 `httpapi` 依赖整改由 facts / 集成窗口执行，契约窗口未修改模块或集成层。

**真实测试位置（facts Worktree）：**

| 位置 | 内容 |
|---|---|
| `gateway/internal/modules/facts/contract_test.go` | 真实提供方契约测试：编译期断言 `*service` 与 `NewService` 满足 `contractfacts.Service`，哨兵与契约同一，经契约接口调用；含 1 个 PostgreSQL 冲突识别测试 |
| `gateway/internal/modules/facts/postgres_test.go` | 4 个 PostgreSQL 测试：幂等与冲突字段、事务回滚、并发幂等、004 唯一索引拒绝重复 |

主控窗口已确认上述真实提供方契约测试与 5 个 PostgreSQL 测试通过；该结论来自主控验证，本契约窗口未直接执行数据库测试。扩展后的 `Service`（含 `FinalizeStream`）需由 facts 窗口补跑真实提供方契约测试，并按流式第一阶段要求完成 R2 独立交叉审核、真实 PostgreSQL、并发与故障注入测试后方可上线。

**集成窗口下一步：**

1. 提供方实现 `FinalizeStream(ctx, Request, Result) error`（以及已纳入契约的 `NormalizeUsage`），复用现有 DTO 与 `request_logs` / `usage_events`、零迁移；取消记录 `error` + `client_cancelled`，冲突返回 `contractfacts.ErrFactConflict`。
2. 集成窗口把 `httpapi` 流式路径改为经注入的 `contractfacts.Service.FinalizeStream` 最终化事实；调用方对 `modules/facts.NormalizeUsage` 的直接调用改为 `Service.NormalizeUsage`，删除 `httpapi` 中 `modules/facts` 的导入。
3. 在集成入口构造满足 `facts.Transactor` 的句柄，用 `facts.NewService(...)` 构造 `contractfacts.Service` 并注入 `httpapi` 依赖。
4. 调用方统一使用 `contractfacts.ErrFactConflict`；旧实现 `gateway/internal/store/facts.go` 仍定义同名但独立的哨兵，不得混用。
5. 装配后移除旧实现 `gateway/internal/store/facts.go`、`usage.go` 及其测试，避免两套实现并存。
6. 运行全量 `go -C gateway test ./...`、`go -C gateway vet ./...`，并按 `docs/m1/partial-facts-scope.md` 在可丢弃库用 `TEST_DATABASE_URL` 复验 PostgreSQL 测试。
