# provider 模块

**状态：** 已实现、自测通过；`OpenAICompatible` 泛化提供方及 `TokenHub` 兼容别名已就绪，TokenHub 已通过 `Registry` 装配进 `main` / `inference`。
**风险等级：** R1（只读上游调用泛化、内存注册表与可配置超时预算；无数据库、无新表、无新迁移、无新错误哨兵或 SSE 抽象）。
**范围依据：** `docs/engineering/ENGINEERING_RULES.md` 第二十一章；`gateway/internal/contracts/provider/README.md`。
**代码位置：** `gateway/internal/modules/provider/`。

## 1. 职责

本模块是 OpenAI Compatible 上游 Chat Completions 调用的提供方，负责：

- 以 `OpenAICompatible` 实现 `contractprovider.Provider`（`Name` / `ChatCompletions` / `ChatCompletionsStream`），支持自定义 Provider 名称。
- 以类型别名 `TokenHub = OpenAICompatible` 与 `NewTokenHub(baseURL, apiKey string) *TokenHub` 保持旧 `gateway/internal/provider.TokenHub` 的全部 HTTP 请求与响应语义及调用签名。
- 通过类型别名 `ChatRequest`、`ChatResponse`、`Provider` 暴露公共契约类型。
- 提供并发安全的具名 Provider 注册表 `Registry`，实现 `contractinference.ProviderResolver`，供后续多 Provider 路由按名称解析。

不负责：模型别名解析、鉴权、限流、重试、健康跟踪/熔断/Failover、HTTP 错误映射与 502 脱敏文案（仍由调用方按现状将上游失败映射为 502）、数据库迁移、集成装配、Provider 选择策略。

## 2. 公开接口与依赖

| 名称 | 说明 |
|---|---|
| `Provider` | `contractprovider.Provider` 别名，含 `Name` / `ChatCompletions` / `ChatCompletionsStream` |
| `ChatRequest` | `contractprovider.ChatRequest` 别名，字段 `UpstreamModel`、`Body`，无 JSON tag |
| `ChatResponse` | `contractprovider.ChatResponse` 别名，字段 `Body`、`HTTPStatus`，无 JSON tag |
| `OpenAICompatible` | 泛化具体提供方，字段 `name`、`baseURL`、`apiKey`、`client`；`*OpenAICompatible` 满足 `contractprovider.Provider` |
| `NewOpenAICompatible(name, baseURL, apiKey string) (*OpenAICompatible, error)` | 构造泛化提供方；`name` 去除首尾空白，`baseURL` 先 `TrimSpace` 再 `TrimRight(baseURL, "/")`，两者任一结果为空即返回普通 error 与 `nil`；再用 `net/url` 解析，仅允许 `http`/`https` scheme 且 `Host` 非空，否则返回普通 error 与 `nil` |
| `TokenHub` | `OpenAICompatible` 的类型别名，固定名称 `"tokenhub"` |
| `NewTokenHub(baseURL, apiKey string) *TokenHub` | 兼容构造函数，签名与旧实现一致，内部以固定名称 `"tokenhub"` 调用同一实现 |
| `Registry` | 并发安全的具名 Provider 注册表，`*Registry` 满足 `contractinference.ProviderResolver` |
| `NewRegistry()` | 构造空 `Registry`，返回 `*Registry` |
| `Register(name string, p contractprovider.Provider) error` | 注册具名 Provider；空 name、nil provider 或重复 name 返回明确错误，不覆盖已有实例 |
| `Resolve(name string) (contractprovider.Provider, bool)` | 按名称解析 Provider；未注册返回 `(nil, false)` |
| `Names() []string` | 返回当前已注册名称的升序快照，修改返回值不影响注册表 |

依赖方向：`modules/provider → contracts/provider`、`contracts/inference`（只读）以及 Go 标准库。模块不依赖 `store`、`httpapi`、`main` 或其他业务模块，不形成循环依赖。无第三方依赖、无数据库依赖。

## 3. 行为保持说明

| 项目 | 行为 |
|---|---|
| `Name()` | `OpenAICompatible` 返回构造时传入并去除首尾空白的 `name`；`TokenHub` 固定返回 `"tokenhub"` |
| 构造 | `NewOpenAICompatible` 对 `name` 去首尾空白，对 `baseURL` 先 `TrimSpace` 再 `TrimRight(baseURL, "/")`，两者任一结果为空则返回普通 error（`provider name must not be empty` / `provider base URL must not be empty`）与 `nil`；随后用 `net/url.Parse` 校验，仅允许 `http`/`https`（大小写不敏感）且 `Host` 非空，否则返回普通 error（`provider base URL is invalid` / `provider base URL must be an http or https URL with a host`；`url.Parse` 的原始错误不回显，避免 URL 内嵌凭据外泄）与 `nil`；`NewTokenHub` 保持无 error 返回值与不校验 `baseURL` 的旧行为；`baseURL` 去掉尾部 `/`；`http.Client` 无整体 `Timeout`，`Transport` 设置 `ResponseHeaderTimeout: 30 * time.Second`；新增 `NewOpenAICompatibleWithTimeouts` 显式传入非流式总超时与流式空闲超时（<=0 回退默认 60s / 120s），`NewOpenAICompatible` 与 `NewTokenHub` 委托默认常量 |
| 请求地址 | `POST <baseURL>/chat/completions`，请求体为 `bytes.NewReader(req.Body)` 原样发送；`UpstreamModel` 仅作元数据，不重写 Body |
| 公共请求头 | `Authorization: Bearer <apiKey>`、`User-Agent: curl/8.0`、`Content-Type: application/json` |
| 流式请求头 | 在上述请求头基础上增加 `Accept: text/event-stream` |
| 非流式日志 | 低基数结构化事件 `event=provider_upstream_call provider=<name> status=<code> response_bytes=<n> latency_ms=<n>`；错误分支仅记录 `provider`、`status`、`result=error|read_error` 与 `latency_ms`；不输出 URL、请求体、prompt、API Key 或上游响应正文；流式调用无此日志 |
| 非流式 `< 400` | 整个请求（含响应头与响应体读取）受 `nonStreamTimeout` 约束；读取完整响应体（defer 关闭），返回 `ChatResponse{Body: 原始字节, HTTPStatus: 状态码}`；自有超时归 `KindTimeout`，客户端取消仍归 `KindCanceled` |
| 非流式 `>= 400` | 排空并关闭响应体，返回 `*contractprovider.Error`：`429` 为 `http_429`（解析 `Retry-After` 秒数或 HTTP 日期，非法/过期/溢出为 0），其余 4xx 为 `http_4xx`，5xx 为 `http_5xx`，`HTTPStatus` 为上游状态码；`Cause` 为脱敏错误（`upstream status <code>`），绝不回显上游响应正文 |
| 流式 `< 400` | 返回包裹了空闲超时逻辑的 `io.ReadCloser`（无总超时），每次 Read 受 `streamIdleTimeout` 约束；超时取消内部上游请求上下文并将错误归一化为 `context.DeadlineExceeded`，由调用方（inference）归为 `KindTimeout`；其他读取错误与字节流保持原语义，由调用方关闭与分类 |
| 流式 `>= 400` | 排空并关闭响应体后返回与非流式相同的 `*contractprovider.Error` 分类与脱敏规则 |
| 传输/上下文错误 | `http.Client.Do`、`http.NewRequestWithContext` 与非流式 `io.ReadAll` 失败均分类为 `*contractprovider.Error`：`context.Canceled` → `canceled`，`context.DeadlineExceeded`/`net.Error.Timeout()` → `timeout`，拨号/DNS/TLS/重置/提前 EOF → `connection`，其余 → `unknown`；`HTTPStatus=0`，`Cause` 保留底层错误（剥离 `url.Error` 外层以避免 URL 外泄）并通过 `Unwrap` 支持 `errors.Is` / `errors.As` |

不新增错误哨兵或 SSE 抽象；不修改请求体与响应体的原始字节语义；不改变 HTTP Schema、数据库结构与上游请求行为；不实现健康跟踪、熔断或 Failover。超时预算由 `PROVIDER_NON_STREAM_TIMEOUT` / `PROVIDER_STREAM_IDLE_TIMEOUT` 配置并经 `main` 装配。

## 4. Registry（并发安全注册表）

`registry.go` 提供 `Registry`，用于按名称管理 `contractprovider.Provider` 实例；本次泛化未修改 `Registry` 本身，也未改变 `TokenHub` 的既有行为：

- `NewRegistry()` 返回空注册表；零值 `Registry` 也可直接 `Register` / `Resolve` / `Names`。
- 内部使用 `sync.RWMutex` 保护 map：`Register` 持写锁，`Resolve` 与 `Names` 持读锁，支持并发读写。
- `Register` 拒绝空 name、nil provider 与重复 name，分别返回带描述的普通 error（`provider name must not be empty`、`provider "<name>" must not be nil`、`provider "<name>" already registered`）；失败时不修改已有状态，重复 name 绝不覆盖已有实例。
- `Resolve` 实现 `contractinference.ProviderResolver`，未注册时返回 `(nil, false)`。
- `Names` 返回按字典序升序排列的名称快照；调用方修改切片不影响注册表。
- 不新增导出错误哨兵、全局注册表、删除/替换接口或路由选择逻辑；装配由 `main` 完成，见第 5 节。

示例：

```go
reg := provider.NewRegistry()
_ = reg.Register("tokenhub", provider.NewTokenHub(cfg.ProviderABaseURL, cfg.ProviderAAPIKey))
// 自定义名称的 OpenAI Compatible 提供方：
partner, err := provider.NewOpenAICompatible("partner-a", partnerBaseURL, partnerAPIKey)
if err == nil {
    _ = reg.Register(partner.Name(), partner)
}
p, ok := reg.Resolve("tokenhub") // 可作为 contractinference.ProviderResolver 使用
```

编译期断言见 `registry_test.go` 与 `contract_test.go`。

## 5. 装配状态

集成入口 `gateway/cmd/gateway/main.go` 已由静态单 Provider 解析器切换为 `provider.Registry` 装配：

```go
import provider "token-exchange/gateway/internal/modules/provider"

registry, err := newProviderRegistry(cfg.ProviderABaseURL, cfg.ProviderAAPIKey)
if err != nil {
    log.Fatalf("provider registry: %v", err)
}
var resolver contractinference.ProviderResolver = registry
inferenceSvc := inference.NewService(routingSvc, resolver, factsSvc, observer)
```

- `newProviderRegistry` 构造 `provider.NewRegistry()`，以 `TokenHub.Name()`（`"tokenhub"`）为键注册 `provider.NewTokenHub(cfg.ProviderABaseURL, cfg.ProviderAAPIKey)`。
- 注册失败（空名、nil、重复名）返回明确错误，`main` 通过 `log.Fatalf` 显式终止启动，不静默继续。
- `*Registry` 作为 `contractinference.ProviderResolver` 注入 `inference.NewService`；`modules/inference` 按 `model_aliases.provider` 名称解析 Provider，未注册名称返回 `(nil, false)`。
- `httpapi.Deps.InferenceService` 仍为 `contractinference.Service`，HTTP 层装配与行为不变；编译期接口断言见 `main.go`、`registry_test.go` 与 `contract_test.go`。

## 6. 旧代码移除状态

以下旧文件已从主工作区移除：

- `gateway/internal/provider/provider.go`
- `gateway/internal/provider/tokenhub.go`
- `gateway/internal/provider/tokenhub_test.go`

仓库内无旧包引用；`gateway/internal/contracts/provider` 由契约窗口唯一维护。

## 7. 公共契约采纳状态

`gateway/internal/contracts/provider/` 与 `gateway/internal/contracts/inference/` 只读依赖并正式实现：

- `ChatRequest`、`ChatResponse`、`Provider` 均为契约类型别名；`NewOpenAICompatible` 返回 `*OpenAICompatible`，`NewTokenHub` 返回 `*TokenHub`（`OpenAICompatible` 别名），两者均满足 `contractprovider.Provider`。
- `*Registry` 满足 `contractinference.ProviderResolver`（`Resolve(name string) (provider.Provider, bool)`），与 `MockProviderResolver` 可替换。
- 已核对 `contracts/provider/README.md` 第 5 节五条提供方要求：标识（TokenHub 为 `"tokenhub"`，OpenAICompatible 为构造时传入的名称）、非流式请求头与响应头超时、流式 `Accept` 头与 `< 400` 返回带空闲超时语义的 `io.ReadCloser`、`>= 400` 读取并关闭 Body 后返回结构化 `provider.Error`、无新增哨兵/SSE 抽象，并补跑了提供方契约测试。
- 未发现契约缺陷，无需提交契约变更申请。

## 8. 测试与验证

模块内测试文件：

- `tokenhub_test.go`（httptest + 自定义 `RoundTripper` 单元测试）：原有构造/请求头/日志/别名兼容断言保留；上游与传输错误断言改为结构化分类与 `errors.Is` Cause；补 4xx/429/5xx 分类、429 `Retry-After`（秒数/HTTP 日期/非法与过期/溢出）、传输错误（取消/超时/连接/未知/URL 脱敏）、非流式 Body 读失败分类、响应正文脱敏、非流式总超时与取消区分、流式空闲超时与字节流透传，以及流式返回后不包装为 `provider.Error` 的断言。
- `contract_test.go`（真实提供方契约测试）：原有契约形状与替换性断言保留；上游错误断言改为经 `contractprovider.Provider` 接口获取 `*contractprovider.Error`、`IsKind`、`HTTPStatus` 与 `errors.Is` Cause，并断言不回显上游正文。
- `registry_test.go`（注册表单元与并发测试，8 个测试，未修改）：编译期 `ProviderResolver` 断言、空注册表、空 name/nil/重复注册拒绝且不覆盖、Names 升序与快照隔离、经 `contractinference.ProviderResolver` 调用真实 `TokenHub`、零值可用、32 写 × 16 读并发注册/解析/快照、32 协程竞争同一 name 仅一次成功。

模块窗口执行：

```sh
gofmt -l gateway/internal/modules/provider
go -C gateway test -v ./internal/modules/provider/...
go -C gateway test -race ./internal/modules/provider/...
CGO_ENABLED=1 go -C gateway test -race ./internal/modules/provider/...
go -C gateway test ./...
go -C gateway vet ./...
```

结果：

- `gofmt -l`：无输出（已格式化）。
- `go -C gateway test -v ./internal/modules/provider/...`：PASS，35 个顶层测试（含 2 个默认跳过的 `PROVIDER_REAL_UPSTREAM=1` 门控测试），无失败。
- `go -C gateway test ./...`：PASS，退出码 0，所有包测试通过。
- `go -C gateway vet ./...`：PASS，退出码 0。
- `-race` 测试本地未执行：`go -C gateway test -race` 报 `-race requires cgo`，开启 `CGO_ENABLED=1` 后报 `cgo: C compiler "gcc" not found`；Windows 环境缺少 C 编译器。并发安全性已由 CI 独立 `race` job（`CGO_ENABLED=1`，`ubuntu-latest`）以 `go test -race -count=1 ./...` 验证通过，见 `docs/m1/test-plan.md` §29。

集成窗口补充（`gateway/cmd/gateway/main_test.go`，3 个装配测试：tokenhub 可解析并确认 `*TokenHub` 实例、未知名称不可解析、重复注册返回 `already registered` 且不覆盖原实例）：

```sh
gofmt -l gateway/cmd/gateway
go -C gateway test -v ./cmd/gateway/...
go -C gateway test ./...
go -C gateway vet ./...
```

结果：`gofmt -l` 无输出；装配测试 3/3 PASS；`go -C gateway test ./...` PASS（退出码 0）；`go -C gateway vet ./...` PASS（退出码 0）。

## 9. 已知限制

- 沿用旧实现：无缓存、重试、降级、健康检查或多 Provider 选择；当前仍为单 Provider 原型。
- `Registry` 已接入 `main` / `inference`，但当前仅注册 `tokenhub` 一个 Provider，仍为单 Provider 原型，尚无多 Provider 选择或动态注册逻辑。
- `Registry` 仅接受非 nil 接口值，未对类型化 nil 指针（如 `(*TokenHub)(nil)`）做反射检查；无注销/替换接口，重复 name 只能通过新建 `Registry` 重新装配。
- `NewTokenHub` 为保持原签名与行为，不校验 `baseURL` 是否为空或合法；需要配置校验的装配应使用 `NewOpenAICompatible`。`NewOpenAICompatible` 校验 `name` 与 `baseURL` 清理后非空，并要求 `baseURL` 为 `http`/`https` 且 `Host` 非空，但不做网络可达性或主机名语法的额外校验。
- `TokenHub` 与 `OpenAICompatible` 不支持零值使用：必须通过 `NewTokenHub` 或 `NewOpenAICompatible` 构造，零值的 `client` 为 `nil`、`baseURL` 为空，调用方法会失败或 panic；`Registry` 零值仍可直接 `Register` / `Resolve` / `Names`。
- 非流式日志仅输出低基数结构化事件；`TestOpenAICompatibleNeverLogsSensitiveData` 防回归覆盖成功、上游错误与流式成功路径，断言不输出 URL、请求体、prompt、API Key 与上游错误正文。
- `ResponseHeaderTimeout` 为硬编码 30 秒，不可配置；未通过 30 秒真实等待测试验证，而以客户端配置断言覆盖。
- 流式空闲超时采用内部可取消上下文 + 每次 Read 重置计时器实现（Go 1.27 无客户端 `SetReadDeadline` API）；空闲到期会取消上游请求，不支持在超时后继续同一流。
- 本地 Windows 环境无 `gcc`，未在本机运行竞态检测器；CI 独立 `race` job 在 `ubuntu-latest` 上运行 `go test -race -count=1 ./...`。
