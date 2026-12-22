# Inference 应用模块重构方案

**状态：** 已完成并同步主工作区；全量测试、真实 PostgreSQL 与独立审核通过

**风险等级：** R1/R2（流式事实路径保持不变，但涉及编排迁移）

**目标：** 将 `httpapi/chat.go` 的推理编排职责迁入 `modules/inference`，使 HTTP 层只做协议适配。

## 1. 当前问题

`gateway/internal/httpapi/chat.go` 当前混合以下职责：

- HTTP 请求解析与错误响应。
- 请求身份和生命周期创建。
- 模型别名解析。
- Provider 调用。
- 非流式响应处理。
- SSE 循环、Usage 截获和优先级。
- 流式终态分类。
- 事实最终化。
- Prometheus 指标和日志。

这些问题导致协议、业务策略和基础设施无法独立测试与替换。

## 2. 目标结构

```text
contracts/
  inference/       推理应用服务契约、StreamSink、Observer、ProviderResolver
  auth/
  routing/
  provider/
  facts/

modules/
  inference/      非流式/流式应用编排、Usage 选择、终态分类、事实映射
  auth/
  routing/
  provider/
  facts/

transport/
  sse/            SSE 行/事件读取、Usage 提取、结束标记
  httpjson/

observability/
  metrics.go
  observer.go    Prometheus Observer 与结构化日志实现

httpapi/
  server.go
  chat_handler.go OpenAI 兼容 HTTP 适配
  stream_writer.go http.ResponseWriter 的 StreamSink 适配
```

## 3. 职责边界

### 3.1 HTTP 适配层

只负责：

- 读取和校验 HTTP 请求。
- 从上下文取得身份。
- 调用 `contractinference.Service`。
- 将结果映射为 HTTP 状态码、Header 和 Body。
- 将 `http.ResponseWriter` 适配为 `StreamSink`。

不得负责：

- Provider 选择。
- SSE Usage 优先级。
- 流式错误分类。
- 事实映射和最终化。
- 指标记录。

### 3.2 `modules/inference`

负责：

- 生成请求/Attempt 身份。
- 调用 Routing 解析别名。
- 通过 `ProviderResolver` 获取 Provider。
- 改写请求体和流式 Usage 参数。
- 非流式和流式编排。
- Usage 多块选择。
- 流式终态分类。
- 调用 Facts 最终化。
- 通知 Observer。

不负责：

- HTTP 状态码写入。
- SSE 字节写客户端。
- 数据库 SQL。
- Provider HTTP 实现。

### 3.3 `transport/sse`

负责纯协议能力：

- 按行读取 SSE。
- 保留原始字节。
- 识别 `data:`。
- 提取 `usage` JSON。
- 识别 `[DONE]`。
- 返回读取错误，不解释业务终态。

当前阶段保持单行 `data:` 语义；多行 `data:` 作为后续协议增强，不在本次混入。

### 3.4 `observability`

定义 `Observer` 契约实现：

- 请求完成指标。
- Token 指标。
- 事实最终化失败指标。
- 结构化日志。

`inference` 只依赖 `contractinference.Observer`，不直接依赖 Prometheus 全局变量。

## 4. 公共契约草案

```go
type Request struct {
    TenantID   string
    UserID     string
    APIKeyID   string
    ModelAlias string
    Body       []byte
    Stream     bool
    StartedAt  time.Time
}

type Response struct {
    HTTPStatus int
    Body       []byte
    Usage      facts.Usage
    Facts      facts.Result
}

type StreamOutcome struct {
    Started bool
    Facts   facts.Result
}

type StreamSink interface {
    Write([]byte) (int, error)
    Flush()
}

type ProviderResolver interface {
    Resolve(name string) (provider.Provider, bool)
}

type Observer interface {
    RequestCompleted(modelAlias, providerName, status string, duration time.Duration, usage facts.Usage)
    FactPersistenceFailed(modelAlias, providerName, phase string, err error)
}

type Service interface {
    Complete(ctx context.Context, req Request) (Response, error)
    Stream(ctx context.Context, req Request, sink StreamSink) (StreamOutcome, error)
}
```

约束：

- `inference` 通过接口依赖 Routing、Provider、Facts、Observer。
- `ProviderResolver` 为未来多 Provider 保留稳定接缝。
- `StreamSink` 不依赖 `net/http`。
- HTTP 适配器负责把 Service 错误映射为现有 HTTP 语义。

## 5. 设计模式使用

| 模式 | 位置 | 目的 |
|---|---|---|
| Adapter | HTTP StreamSink、Provider、Postgres Repository | 隔离外部协议和基础设施 |
| Strategy | ProviderResolver、未来路由策略 | 支持单 Provider 到多 Provider 演进 |
| Decorator | Observer、未来 Provider 指标包装 | 不侵入业务编排 |
| Factory/Registry | ProviderResolver 实现 | 管理 Provider 实例 |
| State Machine | 流式终态分类 | 明确取消、写失败、EOF、读错误优先级 |
| Unit of Work | Facts Service | 请求与 Usage 同事务提交 |

不引入通用 DI Container、EventBus 或 Plugin Framework。

## 6. 性能约束

- 不缓冲整个 SSE 流。
- 每次读取后尽快写客户端并 Flush。
- 只对 `data:` 中的 Usage 做 JSON 解析。
- 保持背压，不创建无界 goroutine/队列。
- Provider Body 在所有路径关闭。
- 最终化使用 Facts 模块的 10 秒脱离取消上下文。
- 不为分层增加多次全量 Body 复制。

## 7. 必须保持的行为

- `/v1/chat/completions` 请求和响应 Schema 不变。
- 401、404、500、502 映射不变。
- 非流式错误 Usage 为 `unknown`。
- 流式取消/断开可保留合法 `actual` Usage。
- Usage 完整度优先级不变。
- 首包前取消 `http_status=0`。
- 首包前最终化失败返回 500，并记录请求错误指标。
- 200 后最终化失败不改状态码、不重试、不 fail-stop。
- 不伪造 `[DONE]`，不新增 SSE 错误事件。
- 首包前失败也写请求和 Usage 事实。

## 8. 迁移步骤

1. 建立 `contracts/inference` 和 Mock。
2. 建立 `transport/sse` 纯协议 Reader 和测试。
3. 建立 `modules/inference`，先迁移非流式。
4. 迁移流式编排、Usage 选择和终态分类。
5. HTTP 改为薄适配，`StreamSink` 包装 ResponseWriter。
6. Observer 接管指标和日志。
7. 删除 `httpapi/chat.go` 中的业务编排和无调用的 Store 查询。
8. 增加依赖边界测试、基准测试和全量回归。

每一步保持现有测试通过；流式步骤按 R2 独立审核。

## 9. 验收标准

- HTTP 只依赖 `contracts/inference`，不导入 `modules/inference`。
- `modules/inference` 不依赖 `net/http`、Prometheus 或 Store。
- `transport/sse` 可独立测试原始字节透传和 Usage 提取。
- 现有 HTTP、事实、Provider 测试全部通过。
- 真实 PostgreSQL 测试通过。
- 流式并发与故障注入测试保持通过。
- 无死 Store 查询。
- 依赖边界测试阻止跨层反向依赖。

## 10. HTTP 集成实施记录（integration-inference 窗口）

### 10.1 已落地文件

| 文件 | 变更 |
|---|---|
| `gateway/internal/observability/observer.go` | 新增 `PrometheusObserver` / `NewObserver`，实现 `contractinference.Observer`：`RequestCompleted` 映射 `RequestsTotal`/`RequestDuration`/`TokensTotal`（仅 `usage.Source=="actual"` 累加 token）；`FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase, err)` 映射 `FactPersistenceFailures` 并输出含 `phase`、`request_id`、`attempt_id`、`model_alias`、`provider` 的 `fact conflict phase=...` / `persist facts failed phase=...` 结构化日志（兼容 `contractfacts.ErrFactConflict`）。 |
| `gateway/cmd/gateway/main.go` | 使用 `provider.NewRegistry()` 注册 TokenHub，作为 `contractinference.ProviderResolver` 注入；构造 `observability.NewObserver()` 与 `inference.NewService(routingSvc, resolver, factsSvc, observer)`，注入 `httpapi.Deps.InferenceService`。注册失败启动时 fail-fast。 |
| `gateway/internal/httpapi/server.go` | `Deps` 收敛为 `InferenceService`（`contractinference.Service`），移除 `Provider`/`FactsService`/`AliasLookup`。 |
| `gateway/internal/httpapi/chat_handler.go` | 替换旧 `chat.go`：解析 HTTP body/model/身份，构造 `contractinference.Request`，调用 `Complete`/`Stream`，按 `IsCode` 映射 `unknown_alias`→404、`upstream`→502、`fact_persistence`→500、`client_cancelled`→不写响应；`Started=true` 后不写任何 HTTP 错误状态或响应体。 |
| `gateway/internal/httpapi/stream_writer.go` | `http.ResponseWriter` 的 `StreamSink` 适配：`Start` 写 200 与 SSE 头并 `Flush`，`Write`/`Flush` 原样透传。 |
| `gateway/internal/httpapi/chat_test.go`、`stream_test.go`、`server_test.go`、`stream_writer_test.go` | 测试改为 `MockService`/`MockStreamSink`，覆盖身份与 body 透传、错误码映射、首包前/首包后状态保护、流式头与 Flush、流不支持 Flusher 与装配路径。 |
| `gateway/internal/observability/observer_test.go` | 覆盖指标标签/增量与冲突/非冲突日志文案（含 `request_id`、`attempt_id`、`phase`）。 |
| `gateway/internal/httpapi/dependency_boundary_test.go` | 静态解析非测试源码 import：禁止 `httpapi` 导入 `modules/inference`、`modules/inference` 导入 `httpapi`/`observability`/`store`/`net/http`/Prometheus、`contracts` 导入 `modules`。 |
| `gateway/internal/store/queries.go` | 删除无调用的 `InsertRequestLog`/`InsertUsageEvent`/`nullIfempty`，确认无代码引用。 |

### 10.2 验证与残留风险

- 契约扩展 `FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase, err)` 后，主控已完成 `modules/inference` 同步；主工作区全量 `go -C gateway test ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...` 均通过，真实 PostgreSQL 回归通过。
- Observer 结构化日志按契约携带 `request_id`、`attempt_id`、`phase`，另附 `model_alias`、`provider`，保留原有 `fact conflict` / `persist facts failed` 文案前缀与指标标签。
- `httpapi` 在 `w` 未实现 `http.Flusher` 时仍保留 500 `streaming unsupported`（在调用 `Service.Stream` 之前）；`Deps.InferenceService == nil` 时保留 500 `alias lookup is not configured`。
- `contracts/inference`、`modules/inference`、`modules/provider` 与架构文档已同步当前装配状态；Provider Registry 集成已完成。
