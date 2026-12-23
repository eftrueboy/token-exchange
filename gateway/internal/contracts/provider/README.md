# provider 公共契约

**状态：** 已建立并按 M1 Provider 可靠性范围扩展（结构化错误分类、被动健康观测、502 脱敏；不做 Failover / 熔断拒绝 / 主动探测）。
**维护方：** 契约窗口唯一维护；其他窗口只读，变更需提交申请。
**位置：** `gateway/internal/contracts/provider/`。

## 1. 契约内容

| 文件 | 内容 |
|---|---|
| `types.go` | `ChatRequest`、`ChatResponse`、`Provider` 接口（`Name` / `ChatCompletions` / `ChatCompletionsStream`） |
| `error.go` | `ErrorKind` 八类分类、`Error{Provider,Kind,HTTPStatus,RetryAfter,Cause}`、`NewError`、`IsKind` |
| `mock.go` | 标准 `MockProvider`，含 `NameFunc`、`ChatCompletionsFunc`、`ChatCompletionsStreamFunc` |
| `contract_test.go` | 调用方经接口调用、Mock 参数透传与显式失败、提供方桩、`ErrorKind`/`Error`/`NewError`/`IsKind`、`errors.Is`/`errors.As` 追溯、流中断分类、契约形状 |

## 2. 兼容性

- `ChatRequest{UpstreamModel string, Body []byte}`、`ChatResponse{Body []byte, HTTPStatus int}` 及 `Provider` 的三个方法签名与当前 `gateway/internal/provider` 完全一致，不带 JSON tag。
- 结构化错误为**增量能力**：提供方可以返回 `*Error`，也可以继续返回普通 `error`；接口签名、原始请求/响应字节语义与 `io.ReadCloser` 流式返回均不变。
- **不改变 HTTP 502 映射**：上游 4xx/429/5xx、超时、连接错误、取消、流中断仍由调用方统一映射为 HTTP 502，并对响应正文脱敏（不回显上游错误正文）。429 分类仅用于被动健康观测，不转为客户端 429。
- **不引入 `net/http`**（契约包无该依赖，状态码仅以 `int` 表示）、不新增超时参数、不增加流式事件抽象、不做 Failover、熔断拒绝或主动探测。
- 不改变 HTTP Schema、数据库结构、迁移或上游请求行为。

## 3. ErrorKind 分类语义

| `ErrorKind` | 值 | 分类条件与字段约定 |
|---|---|---|
| `KindHTTP4xx` | `http_4xx` | 上游状态码 400–499 且**非 429**；`HTTPStatus` 填原状态码，`RetryAfter` 一般为 0 |
| `KindHTTP429` | `http_429` | 上游状态码 429；`HTTPStatus=429`，可从上游 `Retry-After` 解析时填 `RetryAfter`，否则为 0；须在 `http_4xx` 之前判定 |
| `KindHTTP5xx` | `http_5xx` | 上游状态码 500–599；`HTTPStatus` 填原状态码 |
| `KindTimeout` | `timeout` | 等待上游连接/响应头/body 超时或 `context.DeadlineExceeded`；`HTTPStatus=0` |
| `KindConnection` | `connection` | 上游响应头之前的拨号、TLS、连接拒绝/重置等传输失败；`HTTPStatus=0` |
| `KindCanceled` | `canceled` | 请求上下文取消（客户端取消），与 `timeout` 区分；`HTTPStatus=0` |
| `KindStreamInterrupted` | `stream_interrupted` | 上游响应头已成功后读取流 body 异常中断（意外 EOF、连接重置、流空闲超时等）；`HTTPStatus=0`，不改变已提交的 HTTP 状态 |
| `KindUnknown` | `unknown` | 无法可靠归类的其他错误 |

`NewError(provider string, kind ErrorKind, httpStatus int, retryAfter time.Duration, cause error) *Error` 构造结构化错误；`Error()` / `Unwrap()` 保证 `errors.Is(err, cause)` 与 `errors.As(err, &target)` 可追溯原始原因；`IsKind(err, kind)` 通过 `errors.As` 匹配包装链中的 `*Error`。

## 4. 影响模块

- `provider`（提供方，待抽取/扩展）：使用 `NewError` 分类上游失败并保留 `Cause`；契约窗口未修改模块。
- `httpapi` / 编排层：经 `contractprovider.Provider` 调用上游，用 `IsKind` / `errors.As` 做被动健康观测与结构化日志，仍按现状脱敏返回 502。
- 集成窗口：构造提供方并注入调用方；被动健康观测指标与脱敏消息由调用方/观测层落地，不引入 Failover 或熔断拒绝。

## 5. Mock 使用方式

```go
mock := &contractprovider.MockProvider{
    NameFunc: func() string { return "tokenhub" },
    ChatCompletionsFunc: func(ctx context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
        return nil, contractprovider.NewError("tokenhub", contractprovider.KindHTTP5xx, 502, 0, errors.New("bad gateway"))
    },
    ChatCompletionsStreamFunc: func(ctx context.Context, req contractprovider.ChatRequest) (io.ReadCloser, error) {
        return io.NopCloser(strings.NewReader("data: {}\n\n")), nil
    },
}
svc := mock // 满足 contractprovider.Provider，可注入 httpapi.Deps
```

`NameFunc` 未配置时 `Name()` 返回 `"mock"`；`ChatCompletionsFunc` 或 `ChatCompletionsStreamFunc` 未配置时分别返回 `ChatCompletions is not configured` / `ChatCompletionsStream is not configured`，避免把未配置的 Mock 误判为成功。

## 6. 提供方实现要求

1. `Name()` 返回现有提供方标识（当前为 `"tokenhub"`）。
2. `ChatCompletions` 沿用现有 HTTP 请求（含 Authorization / User-Agent / Content-Type 头与响应头超时），读取完整响应体；仅当上游状态码 `< 400` 时返回 `ChatResponse`，否则用 `NewError` 按 `http_429` / `http_4xx` / `http_5xx` 分类并返回，`HTTPStatus` 填上游状态码。
3. `ChatCompletionsStream` 沿用现有 HTTP 请求（额外设置 `Accept: text/event-stream` 且不使用整体客户端 `Timeout`）；状态码 `< 400` 时返回 `resp.Body` 交由调用方关闭；读取流 body 出现非预期错误时分类为 `stream_interrupted` 并保留原始错误作为 `Cause`。
4. 传输失败按 `timeout` / `connection` / `canceled` / `unknown` 分类：`context.DeadlineExceeded` 归 `timeout`，`context.Canceled` 归 `canceled`，拨号/TLS/连接重置归 `connection`，其余归 `unknown`；使用 `%w` 包装 `Cause` 保证 `errors.Is` / `errors.As` 可追溯。
5. 不在契约或提供方内实现 Failover、重试决策、熔断拒绝、主动探测或客户端 502 脱敏文案；不改变请求体与响应体的原始字节语义。
6. 实现后补跑提供方契约测试，确认经 `contractprovider.Provider` 接口调用的分类与原始错误传播行为一致。
