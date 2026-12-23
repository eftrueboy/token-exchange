# inference 公共契约

**状态：** 已建立，待 `modules/inference`、`observability` 与 HTTP 适配层采纳（见 `docs/engineering/inference-refactor.md`）。
**维护方：** 契约窗口唯一维护；其他窗口只读，变更需提交申请。
**位置：** `gateway/internal/contracts/inference/`。

## 1. 契约内容

| 文件 | 内容 |
|---|---|
| `types.go` | `Request`、`Response`、`StreamOutcome`、`StreamSink`、`ProviderResolver`、`Observer`（含 `ProviderRequestCompleted`）、`Service` |
| `error.go` | HTTP 无关错误码 `unknown_alias` / `upstream` / `fact_persistence` / `client_cancelled`，`Error{Code, Cause}` 与 `IsCode` |
| `mock.go` | 标准 `MockService`、`MockObserver`、`MockProviderResolver`、`MockStreamSink`（带调用计数），未配置时显式失败 |
| `contract_test.go` | 调用方经接口调用、参数透传、错误码、Mock 行为、提供方请求完成观测、提供方桩与契约形状 |

## 2. 兼容性

- `types.go` 仅依赖 `contracts/provider` 与 `contracts/facts`；契约与 `modules/inference` 均不出现 `net/http`、Prometheus 或 `store` 类型。
- `StreamSink` 是 HTTP 无关输出接缝（`Start` / `Write` / `Flush`），由 HTTP 适配层把 `http.ResponseWriter` 适配为 `StreamSink`；`Start` 表示提交流式响应头/200，`Write` / `Flush` 语义不变，不缓冲整条 SSE 流。
- `Service` 通过 `Error.Code` 报告 HTTP 无关错误码，HTTP 适配层负责映射到现有语义：`unknown_alias`→404、`upstream`→502、`fact_persistence`→首包前 500（首包后不改已发送 HTTP 状态）、`client_cancelled`→首包前无响应或首包后关闭连接且事实记为 `error` + `client_cancelled`。`Error.Cause` 通过 `Unwrap` 保留原始错误。
- `Response` 携带 `HTTPStatus` / `Body` 与归一化 `Usage` / `Facts`；`Service` 只有在上游流可用且取消检查通过后调用 `StreamSink.Start()`（提交响应头/200），调用成功后将 `StreamOutcome.Started` 设为 `true`。`Started` 表示响应头已提交而非是否成功写出字节——即使 `Start` 后首个 `Write` 失败，`Started` 仍为 `true`；若 `Start` 未被调用，`Started` 为 `false`。`StreamOutcome` 不包含 `Error`，流式终态错误只通过 `Service.Stream` 返回的 `error`（通常为带 Code 的 `*Error`）表达。
- `Observer.ProviderRequestCompleted(providerName string, kind provider.ErrorKind)` 报告单次上游提供方调用结果，供被动健康观测：`kind` 为空字符串表示成功；失败时填 `contracts/provider` 的 `ErrorKind`（`http_4xx` / `http_429` / `http_5xx` / `timeout` / `connection` / `canceled` / `stream_interrupted` / `unknown`）。该信号不触发 Failover、熔断拒绝或主动探测，`Service` / `StreamSink` 签名不变。
- 不改变 `/v1/chat/completions` 请求/响应 Schema、数据库结构、迁移或既有 401/404/500/502 映射；不伪造 `[DONE]`，不新增 SSE 错误事件。

## 3. 影响模块

- `modules/inference`（提供方）：实现 `Service`，经 `ProviderResolver`、`contracts/routing`、`contracts/facts` 与 `Observer` 完成编排。
- `observability`：实现 `Observer`，接管请求完成、事实落库失败与提供方请求完成（`ProviderRequestCompleted`）指标/结构化日志。
- `httpapi`：只依赖本契约，做请求解析、身份读取、`StreamSink` 适配和错误码到 HTTP 的映射，不导入 `modules/inference`。
- 集成窗口：装配 `Service`、`Observer`、`ProviderResolver` 与 Facts 提供方。

## 4. Mock 使用方式

```go
mock := &contractinference.MockService{
    CompleteFunc: func(ctx context.Context, req contractinference.Request) (contractinference.Response, error) {
        return contractinference.Response{HTTPStatus: 200, Body: []byte(`{"id":"1"}`)}, nil
    },
    StreamFunc: func(ctx context.Context, req contractinference.Request, sink contractinference.StreamSink) (contractinference.StreamOutcome, error) {
        sink.Start() // 上游流可用且取消检查通过后提交响应头/200
        _, err := sink.Write([]byte("data: {}\n\n"))
        if err != nil { return contractinference.StreamOutcome{Started: true}, err }
        sink.Flush()
        return contractinference.StreamOutcome{Started: true}, nil
    },
}
svc := mock // 满足 contractinference.Service
```

`MockStreamSink` 默认记录 `StartCalls` / `WriteCalls` / `FlushCalls` / `Started` / `Written`，并可通过 `StartFunc` / `WriteFunc` / `FlushFunc` 覆写行为：

```go
sink := &contractinference.MockStreamSink{}
// 在调用方测试中检查 sink.StartCalls == 1、sink.Started == true，
// 以及 sink.StartCalls == 0 时 outcome.Started == false。
```

`MockObserver` 的 `ProviderRequestCompletedFunc` 可用于断言被动健康观测：

```go
observer := &contractinference.MockObserver{
    ProviderRequestCompletedFunc: func(providerName string, kind contractprovider.ErrorKind) {
        // kind == "" 表示成功，否则为 provider.ErrorKind 分类
    },
}
```

`MockService` 未配置的 `CompleteFunc` / `StreamFunc` 分别返回 `Complete is not configured` / `Stream is not configured`；`MockObserver` 与 `MockProviderResolver` 的方法无 error 返回值，未配置时显式 panic（`RequestCompleted is not configured`、`FactPersistenceFailed is not configured`、`ProviderRequestCompleted is not configured`、`Resolve is not configured`）。

## 5. 提供方实现要求

1. `Complete` / `Stream` 使用本包 `Request` 与 `StreamSink`；自行生成请求与 Attempt 身份，调用 Routing 解析别名，通过 `ProviderResolver.Resolve` 获取 `provider.Provider`。
2. 非流式失败 Usage 为 `unknown`；流式按完整度优先级选择多块 Usage，不补零、不生成 `estimated`，取消可保留合法 `actual` Usage。
3. 所有错误以 `*Error{Code, Cause}` 表达，仅使用上述四个 HTTP 无关错误码；事实最终化委托 `contracts/facts.Service`（10 秒脱离取消上下文），失败通知 `Observer.FactPersistenceFailed`，不自动重试、不 fail-stop。
4. `Stream` 上传出响应体在所有路径关闭；首包前取消 `http_status=0`，首包前最终化失败返回 `fact_persistence`（适配层映射 500），200 后最终化失败不改状态码。只有在上游流可用且取消检查通过后才调用 `StreamSink.Start()` 提交流式响应头（200），`Start` 返回后 `StreamOutcome.Started` 必须为 `true`，即使随后首个 `Write` 失败；未调用 `Start` 时 `Started` 为 `false`。`Write` / `Flush` 语义不变，所有终态错误只经 `Stream` 返回的 `*Error` 传递。
5. `Observer` 实现方把 `RequestCompleted`、`FactPersistenceFailed` 与 `ProviderRequestCompleted` 映射到指标与结构化日志；`FactPersistenceFailed(requestID, attemptID, modelAlias, providerName, phase, err)` 必须把 `requestID` / `attemptID` 写入结构化日志以保持可追踪性；`ProviderRequestCompleted(providerName, kind)` 在成功时传空 `kind`，失败时传从上游错误提取的 `provider.ErrorKind`（不可归类用 `KindUnknown`），仅用于被动健康观测，不做 Failover、熔断拒绝或主动探测；`ProviderResolver` 实现方为未注册名称返回 `(nil, false)`。
6. 实现后补跑真实提供方契约测试、现有 HTTP/事实/Provider 回归、真实 PostgreSQL 测试，以及流式并发与故障注入测试；依赖边界测试需阻止跨层反向依赖。
