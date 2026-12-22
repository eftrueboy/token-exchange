# 架构说明

## 核心链路
```mermaid
graph LR
    Client[客户端] -->|API Key| Gateway
    Gateway -->|1. 鉴权| PostgreSQL[(PostgreSQL)]
    Gateway -->|2. 路由别名| PostgreSQL
    Gateway -->|3. 改写请求| Provider[TokenHub / OpenAI]
    Provider -->|4. SSE流或完整返回| Gateway
    Gateway -->|5. 截获Usage| PostgreSQL
    Gateway -->|6. 返回SSE/JSON| Client
```

## 当前模块结构

```text
internal/
  contracts/
    auth/            API Key 鉴权服务契约与 Mock
    routing/         模型别名路由服务契约与 Mock
    facts/           非流式与流式事实服务契约与 Mock
    provider/        上游 Provider 契约与 Mock
    inference/       推理应用服务契约、StreamSink、Observer、ProviderResolver
    adminapi/        Admin DTO、Repository 接口与 Mock
    httpapi/          公共错误响应类型
  infra/
    database/        共享 Querier 接口
  modules/
    auth/            API Key 哈希、active 查询与身份解析
    routing/         model_aliases 只读路由查询
    facts/           非流式与流式请求/Usage 原子最终化
    provider/        OpenAI Compatible HTTP/SSE 提供方与具名 Provider Registry
    inference/       非流式/流式推理应用编排、Usage 选择、终态分类
    adminapi/        六个 Admin Handler 与只读 PostgreSQL Repository
  transport/
    httpjson/        公共 JSON 响应写入
    sse/             SSE 原始行读取、Usage/[DONE] 识别
  observability/
    metrics.go
    observer.go      Prometheus Observer 与结构化日志
  store/             共享连接池与事务入口
  httpapi/           集成入口、Bearer 中间件与 OpenAI 兼容 HTTP 适配
```

## 模块边界

- `auth` 拥有 `api_keys` 的鉴权查询，所有 Key 查询失败统一映射为 `contractauth.ErrInvalidCredentials`。
- `routing` 拥有 `model_aliases` 的别名解析，错误原样返回，由 HTTP 层保持现有 404 映射。
- `facts` 是非流式与流式 `request_logs`、`usage_events` 的唯一写入方；请求终态与 Usage 在同一事务中提交，流式取消/断开可保留合法 `actual` Usage。
- `provider` 实现通用 OpenAI Compatible HTTP/SSE 调用及具名 Provider `Registry`（实现 `contractinference.ProviderResolver`）；`main` 将 `Registry` 注入 `inference.NewService`，`httpapi` 只依赖 `contractinference.Service`。
- `inference` 负责请求身份、别名解析、Provider 调用、非流式/流式编排、Usage 选择、终态分类和 Facts 最终化；不依赖 `net/http`、Prometheus 或 Store。
- `transport/sse` 只处理 SSE 协议行、Usage 提取和 `[DONE]` 识别，不解释业务终态。
- `observability.Observer` 接管请求、Token 和事实持久化失败指标及结构化日志。
- `adminapi` 是经批准的只读读模型，可查询 `request_logs`、`usage_events`、`model_aliases`、`model_prices`，不得写入。
- 公共契约由契约窗口维护；模块只读依赖契约，`httpapi` 不导入模块内部 API。
- `main` 负责构造 PostgreSQL Repository、Module Service、Provider `Registry` 并注入 `httpapi.Deps`；优先读取 `PROVIDERS_JSON`，未设置时回退到旧 `PROVIDER_A_*` 单 TokenHub 配置。配置或注册失败以 `log.Fatalf` 显式终止启动。

## 已集成的行为

- Bearer API Key 鉴权、401 文案和错误结构保持不变。
- 模型别名查询保持单 Provider 现状，数据库错误仍映射为 404。
- 非流式 Chat 通过 `contractfacts.Service` 完成归一化与事实最终化。
- 流式 Chat 通过 `contractfacts.Service.FinalizeStream` 完成原子最终化；取消记录 `error + client_cancelled`，200 后最终化失败只记录日志和指标。
- Admin API 的六个路由、参数回退、响应字段、空列表 `null` 和错误结构保持不变；`/admin/providers` 的 `base_url` 与 `key_configured` 由 `httpapi` 根据 `PROVIDERS_JSON` 构造的具名 Provider 运行时信息填充，未设置时回退到旧 `PROVIDER_A_*` 的 `tokenhub` 字段，且不返回 API Key。
- Provider 解析由 `provider.Registry` 承担：可注册多个具名 OpenAI Compatible 实例，未注册名称解析返回 `(nil, false)`；启动配置或注册失败显式终止进程。当前路由仍按 `model_aliases.provider` 静态选择，不包含自动 Failover。

## 已移除的旧实现

- `internal/auth/auth.go`
- `store.KeyInfo`、`store.GetAPIKeyInfo`
- `store.Alias`、`store.LookupAlias`
- `store/facts.go`、`store/usage.go` 及对应旧测试
- `internal/provider/provider.go`、`tokenhub.go` 及旧测试
- `httpapi/chat.go`（业务编排已迁入 `modules/inference`）
- `store/queries.go` 与无引用的 `lifecycle.go`

## 验证状态

- `go -C gateway test -count=1 ./...`：通过；含 `cmd/gateway/main_test.go` 装配测试 3 个（`"tokenhub"` 可解析、未知名称不可解析、重复注册失败）。
- `go -C gateway test ./...`、`go -C gateway vet ./...`：通过。
- `go -C gateway build ./...`：通过。
- 真实 PostgreSQL：`modules/auth` 4 个、`modules/routing` 2 个、`modules/facts` 7 个、`modules/adminapi` 9 个测试通过。
- 独立审核：facts、adminapi、auth、routing 及集成均未发现代码层面阻塞。
- 未新增数据库迁移。生产迁移 `004` 的预检与维护窗口演练仍未完成，是上线前置条件。
