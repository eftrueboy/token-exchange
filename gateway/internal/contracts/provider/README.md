# provider 公共契约

**状态：** 已建立，待 provider 提供方与集成窗口采纳（行为保持抽取）。
**维护方：** 契约窗口唯一维护；其他窗口只读，变更需提交申请。
**位置：** `gateway/internal/contracts/provider/`。

## 1. 契约内容

| 文件 | 内容 |
|---|---|
| `types.go` | `ChatRequest`、`ChatResponse`、`Provider` 接口（`Name` / `ChatCompletions` / `ChatCompletionsStream`） |
| `mock.go` | 标准 `MockProvider`，含 `NameFunc`、`ChatCompletionsFunc`、`ChatCompletionsStreamFunc` |
| `contract_test.go` | 调用方经接口调用、Mock 参数透传与显式失败、提供方桩、原始错误传播、契约形状 |

## 2. 兼容性

- `ChatRequest{UpstreamModel string, Body []byte}`、`ChatResponse{Body []byte, HTTPStatus int}` 及 `Provider` 的三个方法签名与当前 `gateway/internal/provider` 完全一致，不带 JSON tag。
- 不新增错误分类或哨兵：上游 `status >= 400` 与传输错误仍以普通 `error` 返回；流式调用错误仍由调用方映射为 502（`upstream error: ...`）。
- 不新增超时参数、上下文策略或流式事件抽象：`ChatCompletionsStream` 返回原始 `io.ReadCloser`，由调用方负责关闭并逐行读取 SSE。
- `ChatRequest.UpstreamModel` 为调用方提供的上游模型元数据；现有实现直接使用已替换模型的 `Body` 发送请求，本次保持该行为。
- 不改变 HTTP Schema、数据库结构、迁移或上游请求行为。

## 3. 影响模块

- `provider`（提供方，待抽取）：实现 `Provider` 并采纳本包类型；契约窗口未修改模块。
- `httpapi`（调用方）：通过注入的 `contractprovider.Provider` 发起非流式与流式调用。
- 集成窗口：构造提供方并注入 `httpapi.Deps.Provider`。

## 4. Mock 使用方式

```go
mock := &contractprovider.MockProvider{
    NameFunc: func() string { return "tokenhub" },
    ChatCompletionsFunc: func(ctx context.Context, req contractprovider.ChatRequest) (*contractprovider.ChatResponse, error) {
        return &contractprovider.ChatResponse{Body: []byte(`{"id":"1"}`), HTTPStatus: 200}, nil
    },
    ChatCompletionsStreamFunc: func(ctx context.Context, req contractprovider.ChatRequest) (io.ReadCloser, error) {
        return io.NopCloser(strings.NewReader("data: {}\n\n")), nil
    },
}
svc := mock // 满足 contractprovider.Provider，可注入 httpapi.Deps
```

`NameFunc` 未配置时 `Name()` 返回 `"mock"`；`ChatCompletionsFunc` 或 `ChatCompletionsStreamFunc` 未配置时分别返回 `ChatCompletions is not configured` / `ChatCompletionsStream is not configured`，避免把未配置的 Mock 误判为成功。

## 5. 提供方实现要求

1. `Name()` 返回现有提供方标识（当前为 `"tokenhub"`）。
2. `ChatCompletions` 沿用现有 HTTP 请求（含 Authorization / User-Agent / Content-Type 头与响应头超时），读取完整响应体；仅当上游状态码 `< 400` 时返回 `ChatResponse`，否则返回普通 `error`。
3. `ChatCompletionsStream` 沿用现有 HTTP 请求（额外设置 `Accept: text/event-stream` 且不使用整体客户端 `Timeout`）；状态码 `< 400` 时返回 `resp.Body` 交由调用方关闭，否则读取并关闭响应体后返回普通 `error`。
4. 不新增错误哨兵、超时参数或 SSE 事件抽象；不修改请求体与响应体的原始字节语义。
5. 实现后补跑提供方契约测试，确认经 `contractprovider.Provider` 接口调用行为一致。
