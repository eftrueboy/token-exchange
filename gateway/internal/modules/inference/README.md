# inference 模块

**状态：** 实现与模块内测试、真实提供方契约测试已完成；HTTP 适配层切换与依赖装配由集成窗口处理（本窗口仅修改 `modules/inference/**`）。
**风险等级：** R1/R2（流式事实路径编排迁移，保持当前行为不变）。
**范围依据：** `docs/engineering/inference-refactor.md`、`gateway/internal/contracts/inference/README.md`、`gateway/internal/transport/sse/README.md`。
**代码位置：** `gateway/internal/modules/inference/`。

## 1. 职责

`modules/inference` 是 `contractinference.Service` 的唯一应用编排实现，负责：

- 为每次调用生成独立的 Request/Attempt UUID。
- 通过 `contractrouting.Service` 解析模型别名，通过 `contractinference.ProviderResolver` 获取 `contractprovider.Provider`。
- 改写请求体 `model` 为上游模型；流式请求额外注入 `stream_options.include_usage=true`。
- 非流式上游调用、Usage 归一化、事实最终化与 Observer 通知。
- 流式上游调用、`transport/sse.Reader` 原始字节逐行透传、多块 Usage 归并、终态分类、一次性事实最终化与 Observer 通知。
- 通过 `*contractinference.Error` 的 HTTP 无关错误码向上层报告终态错误。

不负责：HTTP 状态码/Header/Body 写入、`http.ResponseWriter` 适配、SSE 客户端字节写、数据库 SQL、Provider HTTP 实现、Prometheus 指标与结构化日志。

## 2. 公开接口

```go
func NewService(
    routing contractrouting.Service,
    providers contractinference.ProviderResolver,
    facts contractfacts.Service,
    observer contractinference.Observer,
) contractinference.Service
```

`*service` 实现 `Complete(ctx, Request) (Response, error)` 与 `Stream(ctx, Request, StreamSink) (StreamOutcome, error)`。公开契约、DTO、Mock 与错误码均由 `gateway/internal/contracts/inference` 定义，本模块只读依赖。

`NewService` 不返回 error：`observer == nil` 时替换为 no-op；`routing == nil`、`providers == nil`、`Resolve` 返回 `(nil, true)`、`facts == nil` 均在编排内显式防御，不 panic（见 4.1/4.2）。

## 3. 依赖边界

生产源码仅依赖：

- `contracts/inference`、`contracts/facts`、`contracts/provider`、`contracts/routing`
- `transport/sse`
- 标准库与 `github.com/google/uuid`

明确不导入 `net/http`、Prometheus、`store`、`httpapi`、`observability` 或其他业务模块。`TestDependencyBoundary` 解析本包全部非测试源码的 import 并强制检查该边界。

## 4. 错误与事实语义

### 4.1 Complete（非流式）

| 场景 | 事实最终化 | Observer | 返回 |
|---|---|---|---|
| 别名解析失败 / `routing == nil` | 无 | 无 | `CodeUnknownAlias`（保持当前 404 映射） |
| `facts == nil` | 无法最终化（不调用上游） | 仅 `FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, "non_stream", errFactsNotConfigured)` | `CodeFactPersistence` |
| `providers == nil` / Resolve 返回 `(nil,false)` 或 `(nil,true)` / 上游错误 / 空响应 | `FinalizeNonStream`：`error`、502、`upstream_error`、`Usage=unknown` | `RequestCompleted("error", duration, unknown)`；最终化失败再 `FactPersistenceFailed(requestID, attemptID, ..., "non_stream", err)` | `CodeUpstream` 并保留原始 Cause（保持当前 502）；**即使最终化失败也不改返回码** |
| 上游成功且最终化成功 | `FinalizeNonStream`：`success`、上游 HTTPStatus、归一化 Usage | `RequestCompleted("success", duration, usage)` | `Response{HTTPStatus, Body, Usage, Facts}` |
| 上游成功但最终化失败 | 尝试一次，不重试 | 仅 `FactPersistenceFailed(requestID, attemptID, ..., "non_stream", err)`，不调用 `RequestCompleted` | `CodeFactPersistence`（保持当前 500，不泄漏上游响应体） |

`Usage` 来自上游响应 JSON 的 `usage` 字段，经 `facts.NormalizeUsage` 归一化；非流式失败一律 `NormalizeUsage(nil)` 得到 `unknown`，不补零、不伪造 `actual`。

### 4.2 Stream（流式）

1. 解析别名；`routing == nil` 返回 `CodeUnknownAlias`，`facts == nil` 返回 `CodeFactPersistence`。改写 `model` 并注入 `stream_options`。
2. **在 `ProviderResolver.Resolve` 之前**检查 `ctx.Err()`：已取消时不调用 ProviderResolver 或上游，直接最终化 `error`、`client_cancelled`、`http_status=0`、`unknown`，并在 `StreamOutcome.Facts` 返回该固化事实，返回 `CodeClientCancelled`（首包前取消优先于 provider_not_configured）。
3. 解析 Provider（`providers == nil` 或 Resolve 返回 `(nil,false)`/`(nil,true)` 一律按 `upstream_transport_error`、502、`unknown` 最终化并返回 `CodeUpstream`）。调用 `ChatCompletionsStream` 失败时重新检查 `ctx`：取消优先于传输错误；若同时返回非空 `stream` 与 `err`，先关闭 `stream` 避免 Body 泄漏；非取消时最终化 `error`、`upstream_transport_error`、502、`unknown`，返回 `CodeUpstream`。
4. Provider 返回流后再次检查取消（Provider 可能忽略 `ctx`）：已取消时关闭流、不提交 200、不重试，最终化 `error`、`client_cancelled`、`http_status=0`、`unknown`，返回 `CodeClientCancelled`。
5. 仅在以上检查通过后调用 `sink.Start()` 提交 200/SSE 头，随后 `StreamOutcome.Started=true`（即使之后首个 `Write` 失败仍为 `true`）。
6. 使用 `sse.NewReader(stream)` 逐行读取：`Line.Raw` 原样 `Write`/`Flush`，不缓冲整条流、不伪造 `[DONE]`、不新增 SSE 错误事件。任何路径均关闭上游响应体。
7. 多块 Usage 归并：对 `Line.HasUsage` 的块调用 `NormalizeUsage`，按完整度优先级 `complete actual(3) > partial actual(2) > unknown(1) > invalid(0)` 保留更高或同等级的最新结果；未出现任何 Usage 时回落 `NormalizeUsage(nil)`（`unknown`）。**先归并 Usage 再写客户端**，因此写失败行上的合法 Usage 也不会丢失。
8. 终态分类优先级：`ctx` 取消 > 下游写失败 > 正常 `EOF`/`[DONE]` > 上游读错误。对应 `error_code`：`client_cancelled` / `downstream_write_error` / 空 / `upstream_disconnect`（`io.ErrUnexpectedEOF`）、`upstream_timeout`（`context.DeadlineExceeded`）、`upstream_read_error`（其他读错误，含 `context.Canceled`）；成功与所有 200 后终态的 `http_status` 均为 200。取消与读/写错误可保留合法 `actual` Usage。
9. 事实最终化只调用一次 `FinalizeStream`：
   - **首包前**（`Started=false`）无论最终化成功或失败，`StreamOutcome.Facts` 均返回固化的终态事实（含 `http_status=0` 或 502、`error_code` 与 `unknown` Usage），`Started=false`。
   - **首包前**最终化失败：通知 `Observer.FactPersistenceFailed(requestID, attemptID, ..., "stream", err)`，仍通知 `Observer.RequestCompleted("error", duration, unknown)`（保持首包前失败指标语义），返回 `CodeFactPersistence`（适配层映射 500），不重试上游。
   - **200 后**（`Started=true`）最终化失败：只通知 `Observer.FactPersistenceFailed(requestID, attemptID, ..., "stream", err)`，不改已发送的 HTTP 状态、不重试、不 fail-stop，也不返回 `fact_persistence`；Stream 的 error 仅表达 `ctx`/写/读终态（分别是 `CodeClientCancelled` / `CodeUpstream` / `CodeUpstream`）或 `nil`（正常 EOF）。

### 4.3 Observer 调用条件

`observer == nil` 时 `NewService` 注入 no-op Observer，所有通知均安全无副作用；以下为传入非 nil Observer 时的精确条件：

| 方法 | 调用条件 | 不调用条件 |
|---|---|---|
| `RequestCompleted(modelAlias, providerName, status, duration, usage)` | Complete：上游成功且事实最终化成功（`status=success`）、上游/Provider 解析失败（`status=error`，无论最终化是否成功）。Stream：所有进入首包前最终化或 200 后流式循环的终态（含首包前/200 后事实最终化失败，`status` 取固化结果状态）。 | Complete：别名解析失败或 `routing == nil`、`facts == nil`、上游成功但事实最终化失败（保持当前指标语义）。Stream：别名解析失败或 `routing == nil`、`facts == nil`（未形成可记录事实）。 |
| `FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase, err)` | 每次 `FinalizeNonStream` 或 `FinalizeStream` 返回错误时（`phase` 为 `non_stream` 或 `stream`，含冲突）；以及 `facts == nil` 无法最终化时（构造 `errFactsNotConfigured`）。`requestID`/`attemptID` 始终为本次调用生成的 UUID，与最终化事实请求一致。 | 事实最终化成功、别名解析失败或 `routing == nil`、200 后流式循环正常/异常终态但最终化成功。 |
| `ProviderRequestCompleted(providerName, kind)` | 被动健康观测信号，仅在实际调用上游后上报：Complete 上游成功传 `""`、上游失败传分类 `contractprovider.ErrorKind`（`*provider.Error` 保真，上下文取消优先判 `canceled`，无法归类用 `unknown`）；Stream 首包前 `ChatCompletionsStream` 失败传对应 `ErrorKind`；200 后正常结束传 `""`、上游读中断/超时传 `stream_interrupted`/`timeout`。`observability` 侧仅 `http_5xx`/`timeout`/`connection`/`stream_interrupted`/`unknown` 计入连续失败，`http_4xx`/`http_429` 对健康中性，`canceled` 跳过。 | Provider 解析失败/未注册（未发起上游调用）、首包前客户端取消、200 后客户端取消或下游 `sink.Write` 失败（均不计为 Provider 故障）、事实落库失败不影响本信号。 |

## 5. 测试与验证

- `service_test.go`：单元测试，覆盖模型改写、`stream_options` 注入、Usage 完整度优先级、终态分类、非流式成功/未知别名/上游失败/上游失败叠加最终化失败/成功最终化失败、流式首包前取消/上游错误/最终化失败与 `StreamOutcome.Facts`、取消+未注册 Provider（Resolve 精确 0 次）、Provider 调用期间与返回后取消的精确调用计数、取消保留 `actual`、写失败保留 Usage、读错误、200 后最终化失败、nil 依赖与 `(nil,true)` Provider、stream+err 关闭、Observer 通知与依赖边界。
- `contract_test.go`：真实提供方契约测试，经 `contractinference.Service` 接口调用 `NewService` 实现，使用标准 `MockService`/`MockObserver`/`MockProviderResolver`/`MockStreamSink`/`MockProvider`，校验 `Started` 语义、错误码与契约形状。

执行：

```sh
go -C gateway test ./...
go -C gateway vet ./...
```

本模块不直接读写数据库，无真实 PostgreSQL 测试；事实落库与幂等由 `modules/facts` 的真实 PostgreSQL 测试覆盖。

## 6. HTTP 集成注意事项（由集成窗口执行）

1. 在 `main`/`httpapi` 装配 `contractinference.Service`：`inference.NewService(aliasLookup, providerResolver, factsService, observer)`，其中 `providerResolver.Resolve("tokenhub")` 返回 `provider.NewTokenHub(...)`，未注册名称返回 `(nil, false)`。
2. `httpapi` 只依赖 `contractinference.Service`，不得导入 `modules/inference`；由适配层负责读取请求体、鉴权身份、构造 `Request`（`StartedAt` 传入当前时间）、适配 `StreamSink`（`Start` 写 200 与 SSE 头并 `Flush`，`Write`/`Flush` 原样透传）与错误码映射。
3. 错误码映射保持现有语义：`unknown_alias`→404、`upstream`→502、`fact_persistence`→首包前 500（首包后不改已发送状态）、`client_cancelled`→首包前不写响应/首包后关闭连接。流式终态错误（如写失败/读错误返回 `CodeUpstream`）在 `Started=true` 后不得再写 HTTP 错误响应体或 `[DONE]`。
4. `Observer` 实现方把 `RequestCompleted` 映射到 `RequestsTotal`/`RequestDuration`/`TokensTotal`（`usage.Source=="actual"` 时按 `PromptTokens`/`CompletionTokens` 累加），把 `FactPersistenceFailed` 映射到 `FactPersistenceFailures` 与携带 `requestID`/`attemptID` 的结构化日志（兼容 `contractfacts.ErrFactConflict`），把 `ProviderRequestCompleted` 映射到 `gateway_provider_requests_total`、`gateway_provider_health_state` 与脱敏状态变化日志（仅观测，不拒绝请求/不熔断/不 Failover）。
5. HTTP 已切换到 `contractinference.Service`；现有 `httpapi/chat_test.go`、`httpapi/stream_test.go` 全量回归与并发/故障注入测试均已通过。

## 7. 已知限制

- 依赖 `ProviderResolver` 为未来多 Provider 保留接缝，当前仍为单 Provider 原型；上游状态码经 `*contractprovider.Error.HTTPStatus` 暴露给错误分类与被动健康观测，事实 `error_code` 仍沿用 `upstream_error` / `upstream_transport_error`，首包前错误码未细分。
- 流式 `TTFT`、Provider 状态码与细分 `usage_status` 属于后续 R2 范围，本模块不实现。
- 最终化失败不自动重试、不 fail-stop；由 `Observer` 记录并告警。
