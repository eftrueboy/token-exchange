# Provider 健康检查与 Failover 设计（提案）

**状态：** 设计提案；第 12 节决策已批准 P1 的结构化错误分类、被动健康观测、指标与脱敏日志，并已在集成窗口落地（见第 13 节实施状态）。熔断拒绝、自动 Failover、主动探测、多实例状态共享与 4xx/429 透传**未实施**，仍属待确认/延后设计
**风险等级：** 本设计文档为 R0；后续按阶段落地时，错误分类与指标按 R1，熔断并发控制、多实例状态共享、多 attempt 事实模型与 Failover 按 R2 审查
**工作范围：** 仅 `docs/engineering/provider-health-failover-design.md`；本窗口不修改生产代码、公共契约、数据库迁移、配置或 Compose
**依据：** `AGENTS.md`、`docs/engineering/ENGINEERING_RULES.md`（第 2、3、10、12、13、14、15、17、18、20、21 章）、`docs/m1/decisions.md`（D-04/D-09/D-10）、`docs/m1/adr/0004-provider-routing-model.md`、`docs/m1/adr/0006-simplified-m1-r2-scope.md`、`docs/m1/partial-facts-scope.md`、`docs/m1/failure-modes.md`、`docs/m1/state-machines.md`、`docs/m1/streaming-facts-design.md`、`docs/m1/api.md`、`docs/m1/test-plan.md`、`docs/roadmap/PROJECT_ROADMAP.md` 第 4 节（尤其 F 失败处理、G 基础可观测性）、`docs/engineering/ratelimit-design.md`，以及 `contracts/provider`、`contracts/inference`、`modules/provider`、`modules/inference` 与现有故障测试

> **效力与阶段约束（务必先读）：**
> 1. **D-09 已确认方案 B**：M1 为单实例、移除 HA 租约/fencing/幂等执行代际，且明确 **“自动 Failover、重试：M1 不实现；attempt 表保留未来扩展能力”**（`docs/m1/adr/0006-simplified-m1-r2-scope.md:34`）。D-10 进一步将第一阶段实施范围限定为非流式部分事实链路，沿用 `request_logs` / `usage_events` 单表，多 attempt 明确延后（`docs/m1/partial-facts-scope.md:27`）。
> 2. 因此，**本文不构成在 M1 实施自动 Failover 或熔断的授权**。任何落地必须先由项目负责人答复第 10 节门禁问题（尤其 Q1、Q2）：若 Q1 选择 B（建议，保持 D-09、延后至 M2），则 M1 仅执行 P1，P2/P3 不在 M1 实施；若 Q1 选择 A，仍须满足 P2/P3 各自门禁，并按第 21 章由契约窗口、独立迁移窗口、独立集成窗口分别承接。
> 3. **流式安全硬约束**：`StreamSink.Start()` 提交 200 与 `text/event-stream` 响应头之后，禁止切换 Provider、禁止重试上游、禁止改写 HTTP 状态或伪造 `[DONE]`。M1/P2 流式保持**单尝试**（`ChatCompletionsStream` 严格 1 次）；未来获批的流式首包前 Failover 仅限 `!started && attemptCount <= maxAttempts` 的受控区域（见第 6 节）。
> 4. 本窗口未执行任何编译、单元、契约、HTTP、真实上游、并发或故障注入测试；第 9 节矩阵中所有测试状态为**未执行**。

---

## 0. 设计基线（当前代码与文档事实）

| 事实 | 证据 | 对设计的影响 |
|---|---|---|
| Provider 契约不含错误分类、超时参数或 SSE 事件抽象；`status >= 400` 与传输错误均为普通 `error` | `gateway/internal/contracts/provider/types.go:5-7,30-42`、`gateway/internal/contracts/provider/README.md:16-21` | 需要先做公共契约变更申请，才能可靠区分可重试/不可重试错误 |
| `OpenAICompatible` 将上游 `>= 400` 拼成 `fmt.Errorf("upstream status %d: %s", code, body)`，传输错误原样返回；`ResponseHeaderTimeout` 硬编码 30s，无总超时/空闲超时 | `gateway/internal/modules/provider/tokenhub.go:85-93,108-163` | 状态码、错误正文、超时类型在 Provider 层丢失，调用方只能做字符串/粗粒度判断；错误正文可能含敏感信息 |
| 非流式任何上游失败统一落 `error_code=upstream_error`、`http_status=502`、`usage=unknown`，返回 `CodeUpstream` | `gateway/internal/modules/inference/service.go:138-143,171-191` | 没有 attempt 级错误分类，也无法基于事实区分 4xx/5xx/超时/连接失败 |
| 流式首包前上游失败统一落 `error_code=upstream_transport_error`；200 后按 `ctxErr > writeErr > EOF > readErr` 分类 | `gateway/internal/modules/inference/service.go:220-248,293-304,408-450` | 200 后已有终态分类与保留 Usage 的先例；Provider 状态码仍不可见 |
| HTTP 层把 `CodeUpstream` 映射为 502 并回显 `Cause`（含上游原始正文） | `gateway/internal/httpapi/chat_handler.go:100-118`、`docs/m1/api.md:74` | 上游 4xx 被误报 502，且存在敏感正文回显风险；契约变更需评估兼容性 |
| `StreamWriter.Start()` 一次性提交 200/SSE 头并 Flush；HTTP 层用 `outcome.Started || sink.started` 双重防御保证 200 后不写错误状态 | `gateway/internal/httpapi/stream_writer.go:24-31`、`gateway/internal/httpapi/chat_handler.go:78-86`、`gateway/internal/httpapi/stream_test.go:138-197` | 流式安全边界明确且已有回归测试，Failover 只能存在于 `Start()` 之前的严格受控区域 |
| `Registry` 仅支持 `Register/Resolve/Names`，重复注册拒绝覆盖；`main` 通过 `PROVIDERS_JSON` 注册多个 `OpenAICompatible` | `gateway/internal/modules/provider/registry.go:12-71`、`gateway/cmd/gateway/main.go:32-47`、`gateway/internal/config/config.go:91-150` | 多 Provider 实例已可静态配置，但路由仍按 `model_aliases.provider` 静态单选 |
| 事实模型为单表 `request_logs` + `usage_events`，004 唯一索引 `(request_id, attempt_id, event_type)`，重复最终化做完整事实比较，不一致返回 `ErrFactConflict` | `migrations/001_init.sql:24-56`、`migrations/004_usage_idempotency.sql`、`gateway/internal/contracts/facts/types.go:19-23,25-55`、`docs/m1/partial-facts-scope.md:10-14` | **多 attempt Failover 与当前事实写入契约冲突**：一个 `request_id` 只能有一个终态事实，失败 attempt 不能擅自写终态或覆盖 |
| `Observer` 只有 `RequestCompleted` 与 `FactPersistenceFailed`；指标仅 5 个 `gateway_*` 向量 | `gateway/internal/contracts/inference/types.go:69-76`、`gateway/internal/observability/observer.go:23-53`、`gateway/internal/observability/metrics.go:8-54` | 健康状态、熔断迁移、Failover 决策需要新增观测接口与指标 |
| `/admin/providers` 只展示 BaseURL 与 KeyConfigured，不返回 API Key；`/healthz` 不检查任何依赖 | `gateway/internal/modules/adminapi/http.go:11-22,96-119`、`gateway/internal/httpapi/server.go:40-43,69-84` | 健康展示可增量加入 Admin；**不得**把 Provider 健康直接接入 `/healthz` 导致网关被误摘除 |
| D-09 单实例、无自动 Failover/重试；D-07 已批准 Redis 用于基础 RPM 限流 | `docs/m1/decisions.md:19,21,22`、`docs/m1/adr/0006-simplified-m1-r2-scope.md:28-50` | 内存健康状态与 D-09 对齐；Redis 共享健康状态属于 D-07 用途扩展，需另行批准 |
| 现有故障测试覆盖上游 429/传输错误/取消/截断/写失败/200 后不改状态码，但无熔断/Failover 测试 | `gateway/internal/modules/provider/tokenhub_test.go:149-182,259-303`、`gateway/internal/modules/inference/service_test.go:316-350,618-797,949-997`、`gateway/internal/httpapi/stream_test.go:67-219` | 可在现有基线上扩展，但不得削弱既有断言 |

---

## 1. 当前 Provider 错误只返回普通 error 的缺口

### 1.1 缺口清单

1. **无结构化错误语义**：`contractprovider.Provider` 的两个方法只返回 `error`。`OpenAICompatible` 把 HTTP 状态码与响应正文拼成字符串（`tokenhub.go:131,160`），传输错误直接透传（`tokenhub.go:124,128,155`）。调用方无法用 `errors.As` 获取 `HTTPStatus`、`ErrorKind`、`Retryable`，也不能区分 `429` 与 `500`、`DNS/连接失败` 与 `客户端取消`。
2. **熔断缺少输入信号**：熔断器需要按“失败类型 + 时间窗口”计数。当前非流式把所有错误压成 `upstream_error`，流式首包前压成 `upstream_transport_error`，会把客户端取消、业务 4xx 与上游宕机混为一谈，导致误熔断或漏熔断。
3. **Failover 缺少决策依据**：无法判断“该错误换 Provider 是否有意义”。例如 400/401/403/422 属于请求或凭据问题，切换 Provider 通常无益；5xx、超时、连接失败才是候选。
4. **错误信息泄露与语义失真**：`chat_handler.go:112` 将 `Cause` 原文回显给客户端，上游 4xx 正文可能包含内部细节或敏感信息，且被统一映射为 502；`docs/m1/api.md:74` 已记录该已知问题。
5. **超时维度不完整**：仅 `ResponseHeaderTimeout=30s`，非流式 body 卡住无总超时，流式无空闲超时；且当前超时错误与客户端取消在 Provider 层未结构化区分（`tokenhub_test.go:165-182` 仅验证 `context.Canceled` 透传）。
6. **事实与指标失真**：`completeUpstreamFailure` 只能记录单一 `upstream_error`；Prometheus 无按 Provider/错误类型划分的指标，无法回答“哪个 Provider 因何失败”。
7. **契约与测试锁定现状**：`contracts/provider/README.md:18` 与 `contract_test.go:142-196` 明确并要求“不新增错误分类或哨兵、保持三方法签名与原始错误传播”。因此任何分类能力都必须走**契约窗口变更申请**，不能由本窗口或实现窗口私自修改。

### 1.2 建议补齐方向（待契约窗口审批）

在不改变 `Provider` 三个方法签名、不引入 `net/http` 依赖的前提下，在 `contracts/provider` 增加结构化错误类型（示例形状，非既定契约）：

```go
// 仅为建议形状；字段名、是否保留 errors.Is(err, originalCause) 待契约窗口确认。
type ErrorKind string
const (
    KindHTTP4xx           ErrorKind = "http_4xx"
    KindHTTP429           ErrorKind = "http_429"
    KindHTTP5xx           ErrorKind = "http_5xx"
    KindTimeout           ErrorKind = "timeout"
    KindConnection        ErrorKind = "connection"
    KindCanceled          ErrorKind = "canceled"
    KindStreamInterrupted ErrorKind = "stream_interrupted"
    KindUnknown           ErrorKind = "unknown"
)

type Error struct {
    Provider   string
    Kind       ErrorKind
    HTTPStatus int           // 无 HTTP 响应时为 0
    RetryAfter time.Duration // 解析上游 Retry-After（HTTP 日期/秒数），无该头或不可解析时为 0；不使用 net/http 类型
    Cause      error
}
func (e *Error) Error() string { ... }
func (e *Error) Unwrap() error { return e.Cause } // 保持 context.Canceled 等 errors.Is 兼容
```

- `RetryAfter` 仅在保留 `429` 重试建议（Q5）或 Q4 决定透传 `429`/`Retry-After` 时启用；若两者均不批准，可从契约中移除。解析由 `modules/provider` 负责，受 `PROVIDER_FAILOVER_MAX_RETRY_AFTER` 上限约束，避免恶意超大值拖垮预算；契约层不引入 `net/http`。
- `OpenAICompatible` 在 `http.Client.Do` / `io.ReadAll` / 流读取出错处包装为 `*provider.Error`，**不把上游响应正文放入对外展示的消息**（可截断写入脱敏日志，需审批）。
- `modules/inference` 依赖 `errors.As` 读取 `Kind`、`HTTPStatus` 与 `RetryAfter`，将其映射为现有 `contractinference.Error{Code: CodeUpstream}` 及更细的 `facts.Result.ErrorCode`；`contracts/inference` 仍不出现 `net/http`。
- 兼容要求：现有 `contracts/provider/contract_test.go` 与 `tokenhub_test.go` 中“原始错误传播/纯文本错误”断言需由契约窗口统一决定是保留兼容还是显式升版。

---

## 2. 健康状态模型与被动/主动检查取舍

### 2.1 状态模型（建议）

以 **Provider 名称**为初始状态粒度（与 `providers` 配置、`Admin /admin/providers` 对齐；M2 可按 `channel` / `(provider, model)` 细化）：

| 状态 | 含义 | 进入条件 | 退出条件 | 对路由的影响 |
|---|---|---|---|---|
| `healthy`（Closed） | 正常参与候选 | 初始状态；或 `half_open` 探测成功达到阈值 | 失败计数超阈值 → `open`；连续失败接近阈值 → `degraded` | 可参与候选 |
| `degraded`（Closed，告警） | 失败率上升但仍放行 | 窗口内连续失败达到告警阈值（如 3 次），未达熔断阈值 | 成功一次清零；或超阈值 → `open` | 仍可参与候选，指标/日志告警 |
| `open`（熔断打开） | 暂停发送新请求 | 满足熔断条件（第 3 节） | 冷却期结束 → `half_open`（或人工重置，需审批） | 从 Failover 候选中排除；若全部候选均 open，按第 10 节 Q9 决策 |
| `half_open`（半开探测） | 有限流量试探恢复 | `open` 冷却到期 | 探测成功达标 → `healthy`；任一探测失败或超时 → `open` 并重置冷却 | 仅允许受限探测流量 |

**状态机原则**（`ENGINEERING_RULES.md` 第 13 章）：
- 仅允许 `healthy ⇄ degraded`、`healthy/degraded → open → half_open → healthy/open` 的合法迁移；非法迁移拒绝并记录。
- 状态迁移必须由原子操作或锁保护，并保留最近一次迁移原因、时间、计数快照用于审计与排障。
- 健康状态属于 `ENGINEERING_RULES.md` 第 2.3 节的**可重建缓存/瞬态状态**，不是业务事实；权威来源是实际请求观测结果。进程重启后从 `healthy` 起步是可接受的，不得把健康状态写入 `request_logs` / `usage_events`。

### 2.2 被动检查 vs 主动检查

| 维度 | 被动检查（真实请求结果） | 主动检查（周期性探针） |
|---|---|---|
| 数据来源 | 每次真实 Chat Completions 的终态与分类错误 | 定时探针（如 `GET <baseURL>/models` 或最小 `POST /chat/completions`，`max_tokens=1`） |
| 优点 | 反映真实模型推理可用性；无额外配额/费用；无凭据额外暴露；直接驱动熔断 | 无流量时也能发现故障或确认恢复；缩短恢复探测等待 |
| 缺点 | 低流量/空闲期无法发现故障与恢复；需积累足够样本 | 消耗上游配额与费用；`/models` 只能证明连通/鉴权，不能证明模型推理能力；探针失败可能误判；引入定时器和新故障面 |
| 对流式的影响 | 200 后的流中断可作为被动失败样本，但**绝不触发当前请求切换** | 探针与正在进行的长流并存，需控制并发与预算 |
| 对 `/healthz` 的影响 | 不应把单个 Provider 故障映射为网关不健康 | 同上；`GET /healthz` 保持网关自身存活语义，避免多 Provider 场景被反复摘除 |

**建议（待确认）：**
- **第一阶段仅被动检查**（与 D-09 简化范围一致）：所有健康计数与熔断迁移由真实非流式/流式请求的分类结果驱动，零新增上游调用。
- 主动检查作为可选 P5 能力，仅在负责人明确批准探针路径、频率、配额成本后启用；建议默认关闭，且探针结果只影响健康状态，不产生 `request_logs` / `usage_events`。
- 采样信号排除项：**客户端取消**（`context.Canceled`/`context.DeadlineExceeded` 源于客户端请求 ctx）、**下游写失败**、**业务拒绝 4xx（除 408/429 外）**、**事实落库失败**均不计入 Provider 失败计数；否则一个异常客户端或数据库故障会误伤健康 Provider。
- 流式信号口径（与 `service.go:408-436` 的 `classifyStreamResult` 对齐，以终态分类为准，事实落库失败不影响健康计数）：
  - `sink.Start()` 之前失败：按第 4 节分类计入（5xx/超时/连接失败计入失败；取消/业务 4xx/落库失败不计入）。
  - `sink.Start()` 之后正常结束（`io.EOF` / `[DONE]`，`Status=success`）：计入该 Provider **成功**，清零连续失败计数。
  - `sink.Start()` 之后上游读失败/断连/超时（`ctxErr == nil && writeErr == nil && readErr != io.EOF`，`Status=error`）：计入该 Provider **被动失败样本**，影响**后续请求**的熔断状态，但绝不改变当前请求（禁切换、禁重试）。
  - `sink.Start()` 之后客户端取消或下游写失败：**不计入** Provider 失败（客户端侧原因）。

---

## 3. 熔断阈值、半开恢复、多实例状态共享方案

### 3.1 阈值建议（全部待确认，不是既定产品规则）

建议先采用**连续失败阈值 + 滑动窗口失败率**双条件（满足其一即打开），并显式排除 2.2 中的非 Provider 错误：

| 参数 | 建议默认值 | 说明 |
|---|---|---|
| 连续失败阈值 | `5` | 快速熔断明确的宕机/连接失败；每次成功清零连续计数 |
| 滑动窗口长度 | `60s` | 与 `gateway_requests_total` 观测窗口量级一致 |
| 窗口最小请求数 | `20` | 样本不足时仅用连续失败阈值，避免低流量误熔断 |
| 窗口失败率阈值 | `50%` | 仅统计可归因 Provider 的失败（5xx/超时/连接失败/流中断） |
| 冷却时间 | `30s` ± 20% 抖动 | 抖动避免多实例/多 Provider 同时恢复造成瞬时洪峰 |
| 半开最大并发探测 | `3` | 并发探测而非单条串行，避免一个慢请求阻塞恢复判定；必须原子扣减配额 |
| 半开成功阈值 | `2` 次连续成功（或 `2/3`） | 任一探测失败/超时 → 立即回到 `open` 并重置完整冷却 |
| 半开探测超时 | 与单次非流式超时一致（建议 `15s`，见第 8.3 节） | 防止半开探测长期占用连接；超时即配额释放并回到 `open` |

**`half_open` 配额耗尽行为（建议）**：`half_open` 状态仅允许最多 `MAX_PROBES`（默认 3）个并发探测；配额在发起上游调用前原子扣减，在调用失败/超时/成功或上下文结束时释放。若配额已耗尽，后续针对该 Provider 的请求**快速拒绝 502**（`gateway_provider_breaker_rejections_total` 递增、日志 `event=breaker_rejected reason=half_open_quota_exhausted`），**不得**排队等待、不得绕过配额当作正常流量放行，也不得在未获得探测配额时计入成功/失败探测。若该 Provider 是唯一候选且配额耗尽，按 Q9 处理。

> 若负责人偏好最小实现，可只保留“连续失败阈值 + 冷却 + 半开成功阈值”，不引入滑动窗口失败率；需在文档中显式声明该简化行为，不得隐含当作“基于失败率熔断”。`docs/m1/failure-modes.md:40` 明确“具体次数、超时和熔断阈值尚未确定，不得在代码中自行设定为既定产品规则”。

### 3.2 并发与状态迁移安全

- 计数器与状态迁移必须原子化：进程内使用 `sync.Mutex` 或原子 CAS；`open → half_open` 只允许一个实例/一次迁移成功；`half_open` 探测配额在发起上游调用前原子扣减。
- 并发场景必须验证：高竞争下不会同时出现多个 `half_open` 迁移、`open` 后仍放行积压请求、`failed` 计数丢失或双倍递减、配额耗尽时拒绝数精确。
- **熔断状态对流式请求的作用边界**：
  - 新流式请求在 `sink.Start()` 之前：若目标 Provider 处于 `open`（或 `half_open` 配额耗尽），按熔断快速拒绝返回 502、不调用 `ChatCompletionsStream`、不写 200/SSE 头；未来若获批“流式首包前 Failover”，可先在 `!started` 阶段切换至健康候选（见第 6.2 节）。
  - 已经调用 `sink.Start()` 的在途流：熔断打开**不影响当前请求**，不中断已建立的 SSE 连接、不切换 Provider、不重试；流结束按既有 `classifyStreamResult` 分类并上报健康计数，仅影响后续新请求。
- 全部候选均 `open` 时的行为**不作为默认自动放行**：默认（建议）是快速返回 502 并记录 `all_providers_open`，避免对已确认故障的上游继续施压；是否允许“强制探测最不坏 Provider”列入第 10 节 Q9。

### 3.3 多实例状态共享方案

| 方案 | 机制 | 优点 | 缺点与约束 | 适用阶段 |
|---|---|---|---|---|
| **A. 进程内内存状态（推荐当前基线）** | 每个 Gateway 进程维护 `sync.RWMutex` + 滑动窗口计数 | 零新依赖、零网络往返、与 **D-09 单实例约束**一致；重启丢失属可重建状态 | 仅单实例精确；若存在多个网关进程，各自独立收敛，状态可短期不一致；重启后熔断历史清零 | P2（M1 决策修订后） |
| **B. Redis 共享状态** | 复用已批准的 Redis（D-07）；Lua 原子脚本维护计数、状态 CAS、半开探测配额与 TTL | 多实例共享；与现有 Redis 依赖一致；计数属可重建缓存，无需 DB 迁移 | **需批准扩展 D-07 用途**；Redis 不可用需明确 fail-open（视为健康，退回本地缓存状态并记指标）或 fail-closed；引入网络延迟与时钟口径（以 Redis 服务器时间为准） | P4（M2/多实例，R2） |
| **C. PostgreSQL 共享表** | 在数据库中持久化健康快照 | 强一致、可审计 | 每次请求写放大、行锁竞争、需要独立迁移窗口；健康状态不是业务事实，成本不匹配 | **不推荐** |

**关键约束**：`ENGINEERING_RULES.md` 第 14.6 节规定“多实例部署时，不得依赖单进程内存状态保证全局唯一性或全局互斥”。因此：
- 在 D-09 单实例约束未被明确放宽前，方案 A 是唯一与规范一致的选项，且必须声明**不提供跨实例全局一致性**。
- 若未来允许多个活跃网关进程，必须切换到方案 B（或经审批的等价共享机制），并通过真实 Redis 并发与故障注入测试，不得仅凭代码审查认定正确。

---

## 4. Provider 错误分类：HTTP 4xx/5xx、超时、连接失败、取消、流中断

### 4.1 分类与处置表（建议，待契约与负责人确认）

| 类别 | 判定依据 | 可否重试/换 Provider | 是否计入熔断失败 | 事实 `error_code` 建议 | 对外 HTTP 建议 |
|---|---|---|---|---|---|
| `http_4xx`（400/401/403/404/422 等） | `ChatResponse`/`ChatCompletionsStream` 返回 `HTTPStatus` 在 400～499（不含 408/429） | **否**（请求体或凭据问题；换 Provider 通常无益且增加重复计费） | **否**（避免配置错误熔断健康 Provider） | `upstream_http_error`（携带脱敏状态码，需契约确认；当前仅 `upstream_error`/`upstream_transport_error`） | 现状 502；是否改为透传 4xx 或映射 400/401/403 列 Q4 |
| `http_429` | 上游返回 429；解析 `Retry-After` 到 `*provider.Error.RetryAfter` | 可配置（Q5）：默认**不自动重试同 Provider**；若批准 `429` 跨 Provider Failover，需满足 `RetryAfter` 与剩余预算约束（见 5.3） | 待定（429 可能是上游限流保护而非故障，建议默认**不计入**） | `upstream_rate_limited`（新增需审批） | 现状 502；是否透传 429/`Retry-After` 列 Q4 |
| `http_408` | 上游返回 408 | 可配置（建议仅允许一次换 Provider，不重试同 Provider） | 可计入 | `upstream_timeout` | 502（或按 Q4 决策） |
| `http_5xx`（500/502/503/504） | 上游状态码 >=500 | **是**（非流式首包前 Failover 主目标） | **是** | `upstream_http_error`（细分可选） | 502 |
| `timeout` | `net.Error.Timeout()`、`context.DeadlineExceeded`、响应头超时、非流式 body 读超时；**前提是客户端请求 ctx 未取消且非客户端 deadline**（见 4.3） | **是**（仅非流式首包前；不重试同 Provider；须满足 5.3 预算不变量，否则按 Q6 备选明确排除 timeout） | **是** | `upstream_timeout` | 502 |
| `connection` | `net.OpError`、DNS/TLS 错误、连接被拒、对端在响应头前关闭、连接重置 | **是**（仅非流式首包前） | **是** | `upstream_transport_error` / `upstream_disconnect` | 502 |
| `canceled` | **客户端请求 `clientCtx.Err() != nil`**（`context.Canceled` 或客户端 deadline），见 4.3 | **否**（立即终止所有尝试） | **否** | `client_cancelled`，`http_status=0` | 不写响应（首包前） |
| `stream_interrupted` | 200/SSE 已提交后读 body 出错：`io.ErrUnexpectedEOF`、流中连接重置、空闲超时 | **否**，**严禁切换或重试** | 可作为被动失败样本（不影响当前请求） | `upstream_disconnect` / `upstream_read_error` / `upstream_timeout` | 200 已提交，不改状态码 |
| `downstream_write_error` | `sink.Write` 返回错误 | **否** | **否**（客户端侧问题） | `downstream_write_error` | 200 已提交，不改状态码 |
| `unknown` | 无法归类的实现错误 | **否** | 建议计入（保守）或仅告警，需确认 | `upstream_error` | 502 |

### 4.2 分类优先级与实现位置

1. **先判客户端取消**：在任何错误分类前检查 `ctx.Err()`；`context.Canceled` 优先于上游传输/超时错误。现有流式路径已有该优先级（`service.go:244-246,268-270`、`service_test.go:658-718,1178-1223`），非流式 Failover 必须沿用。
2. **再判 HTTP 状态码**：`>=400` 的请求由 Provider 层读取/关闭响应体后返回结构化 `*provider.Error`（含 `HTTPStatus` 与 `Kind`），避免正文外泄；`<400` 保持原始字节语义不变。
3. **再判网络/超时错误**：包装 `http.Client.Do` 与 `io.ReadAll` 的错误，保留 `Unwrap()` 以兼容 `errors.Is(err, context.Canceled)` 等既有断言。
4. **流中断在读取循环中分类**：`ChatCompletionsStream` 返回 `io.ReadCloser` 后，读取错误由 `modules/inference` 的 `classifyStreamResult` 统一裁决（`service.go:408-436`）；Provider 层可提供 `ClassifyStreamReadError(err)` 纯函数供复用，但**不得在流开始后触发切换**。
5. **契约边界**：上述结构化错误类型属于 `contracts/provider` 公共契约变更，必须由契约窗口维护，模块窗口只读采纳；`contracts/inference` 的错误码集合是否扩展（`CodeUpstream` 细分或新增 `CodeProviderRateLimited`）同样由契约窗口审批。

### 4.3 客户端请求 ctx 与网关预算 ctx 的区分（防误判 `client_cancelled`）

Failover 引入网关自有超时后，**不能把网关超时误记为客户端取消**。必须显式区分三层上下文：

| 上下文 | 来源 | 超时/取消含义 |
|---|---|---|
| `clientCtx` | `httpapi` 的 `r.Context()` | 仅它代表客户端意图：断开/中止 → `client_cancelled`；客户端自带 deadline 到期 → 客户端侧超时（非网关故障） |
| `budgetCtx` | 由 `clientCtx` 派生并施加 `PROVIDER_FAILOVER_TOTAL_TIMEOUT`（Go 1.27 的 `context.WithTimeout(clientCtx, total)` 会自动传递客户端取消；可用 `context.AfterFunc(clientCtx, ...)` 记录客户端取消原因） | 所有尝试共享的总预算；到期表示网关预算耗尽，属 `timeout`，**不是** `client_cancelled` |
| `attemptCtx` | 由 `budgetCtx` 派生并施加 `PROVIDER_NON_STREAM_TIMEOUT` | 单次尝试超时；到期表示上游超时，可参与 Failover（受 5.3 预算不变量约束） |

**分类判定顺序（单次入口，禁止在循环内就地丢弃错误）：**

1. 先检查 `clientCtx.Err()`：`context.Canceled` → `canceled`（`client_cancelled`，`http_status=0`，不切换、不计熔断失败）；`context.DeadlineExceeded` → 客户端侧 deadline，终止尝试、不计熔断失败、不 Failover。
2. 仅当 `clientCtx.Err() == nil` 时，再检查 `attemptCtx.Err()` / `budgetCtx.Err()` 或 `errors.Is(err, context.DeadlineExceeded)` / `net.Error.Timeout()` → `timeout`（`upstream_timeout`，计入熔断失败，按预算继续 Failover）。
3. `clientCtx` 与 `budgetCtx` 同时到期时，按第 1 步保守优先判为客户端取消（与现有流式 `ctxErr` 优先规则一致）；需在测试中显式覆盖该竞争。
4. `facts.Finalize*` 继续使用模块内脱离取消的 10 秒有界上下文，不得把 `budgetCtx` 的超时传递给事实落库，也不得因预算到期把落库失败误记为 `client_cancelled`。

---

## 5. 非流式首包前 Failover 的候选顺序、重试上限和幂等边界

> **前置门禁**：本节全部内容仅在负责人修订 D-09、批准多 attempt 事实承载方案（第 10 节 Q1/Q2）后适用；当前 M1 不得实施。

### 5.1 适用范围

- **仅 `POST /v1/chat/completions` 且 `stream=false`**，且尚未向客户端写入任何响应头或响应体。
- 流式请求在 M1/P2 保持**单尝试**（`ChatCompletionsStream` 严格 1 次，见第 6.2 节）；即使未来获批“流式首包前（`sink.Start()` 之前）”有限 Failover，也必须另行审批并单独设计事实记录与取消语义。
- 别名不存在（`CodeUnknownAlias`）、事实落库失败（`CodeFactPersistence`）、鉴权/限流拒绝不属于 Provider Failover 范畴。

### 5.2 候选顺序（建议）

```text
1. routing.LookupAlias(ctx, req.ModelAlias) → {Provider, UpstreamModel}
2. 若未配置显式 fallback 列表 → 候选集合 = [alias.Provider]，不做 Failover
3. 若已配置 fallback：
   候选 = [alias.Provider] + 按配置 priority 升序的备用 Provider
   过滤条件：
     - 支持目标模型/等价上游模型映射（由配置声明，禁止仅凭模型名猜测）
     - 健康状态不为 open（half_open 仅按探测配额参与）
     - 本请求尚未尝试过（按 Provider 名称去重）
     - 已启用且凭据已配置
4. 按候选顺序逐个尝试；静态顺序，不做动态评分/权重最优调度
     （与 PROJECT_ROADMAP.md §4.2 C "暂不实现复杂的动态最优调度" 一致）
```

- 候选来源需与 **D-04 / ADR-0004** 对齐：当前 `model_aliases` 只有单一 `provider` 字段，`migrations/001_init.sql:3-10` 的 `priority` 是别名级字段；显式 fallback 列表与跨 Provider 的 `upstream_model` 映射属于待细化问题（ADR-0004 §6），需先确定配置承载（扩展表 vs 静态配置）再实现。
- 每次尝试均基于同一份原始请求体，仅按该候选的 `UpstreamModel` 重写 `model` 字段（沿用 `replaceModel` 语义）；非流式路径不注入 `stream_options`，不累计修改请求体。

### 5.3 重试上限与预算（建议）

| 参数 | 建议默认值 | 说明 |
|---|---|---|
| 最大尝试次数 | `3`（1 主 + 最多 2 备用） | 同一 Provider 在一次请求内**最多尝试一次**，不对同一 Provider 重试 |
| 单次非流式超时 | `15s`（需批准；当前仅 30s 响应头超时，属于超时行为变化） | 独立覆盖响应头 + body 读取，补齐当前非流式 body 无总超时的缺口 |
| 总请求预算 | `60s`（需批准） | 所有尝试共享，包含路由查询、退避与最终化之外的网关侧开销 |
| 尝试间退避 | `0ms`～`100ms` 抖动 | 切换 Provider 时不强制退避；对 `429` 若获批重试，需等待 `min(provider.Error.RetryAfter, PROVIDER_FAILOVER_MAX_RETRY_AFTER)` 且不超过剩余预算 |
| 可重试类别 | `http_5xx`、`http_408`、`timeout`、`connection`、`http_429`（需确认） | 见第 4 节 |
| 不可重试类别 | `http_4xx`（除 408/429）、`canceled`、`downstream_write_error`、未知实现错误、`fact_persistence` | 立即终止并返回 |

- **超时预算硬不变量（必须启动校验，否则 Failover 无法在 timeout 场景生效）**：
  `PROVIDER_FAILOVER_TOTAL_TIMEOUT > PROVIDER_NON_STREAM_TIMEOUT × PROVIDER_FAILOVER_MAX_ATTEMPTS`（建议留出至少 1 次单次超时的余量用于路由/退避/预算抖动，即默认 `60s > 15s × 3 = 45s`）。违反该不变量时配置加载 fail-fast，不得静默采用使 timeout Failover 形同虚设的组合（如旧提案的 `30s` 总预算 + `30s` 单次超时 + 3 次尝试）。
- **备选方案（若负责人坚持总预算 30s）**：必须同步将 `timeout` 从可重试类别中移除（配置 `PROVIDER_FAILOVER_RETRY_TIMEOUT=false`），并在文档与测试中明确“超时不参与 Failover”；不得同时保留“总预算等于单次超时”与“timeout 可 Failover”。
- **熔断反馈**：每次可归因 Provider 的失败都上报健康状态（即使随后 Failover 成功）；成功仅清零当前成功 Provider 的连续失败计数。这样 Failover 不会掩盖主 Provider 故障。

### 5.4 幂等边界（关键风险）

1. **上游重复执行风险**：Chat Completions 语义上为只读推理，但上游仍可能产生计费、限流计数、日志与模型侧副作用。跨 Provider 重试**不能保证恰好一次上游执行**，必须在用户/负责人层面明确接受该风险。
2. **客户端幂等**：D-09 已明确 **M1 不实现客户端 `Idempotency-Key` 与响应重放**（`ADR-0006:32,40`、`partial-facts-scope.md:34`）。Failover 不得隐含引入响应重放或幂等代际，也不得依赖内存标记做幂等（`ENGINEERING_RULES.md` 第 3.2 节）。
3. **事实幂等硬冲突（当前实现的阻塞项）**：
   - 现有 `facts.Service` 每次调用写入一条 `request_logs` 行与一条 `llm_call` `usage_events` 行，以 `(request_id, attempt_id, event_type)` 唯一索引保证幂等；重复最终化时逐字段比较事实，不一致返回 `ErrFactConflict`。
   - **身份规则（强制）**：`request_id` 必须**全请求共享**（一次用户请求只生成一个 `request_id`），只有 `attempt_id` 区分不同尝试；**严禁按 attempt 生成新的 `request_id`**，否则会把一次请求拆成多条无关联的请求事实，破坏请求计数、追溯与幂等语义。
   - 若对该同一 `request_id` 为每个 attempt 各写一条终态 `request_logs`，将与 PK 冲突；若复用同一 `request_id` 写不同 `Provider`/`ErrorCode` 的终态，将触发 `ErrFactConflict`；若只写最终成功 attempt，则失败 attempt 在事实表中不可追溯。
   - **必须二选一并经审批（Q2）**：
     - **方案 1（零迁移最小改动，需显式豁免）**：一次请求只最终化一次终态事实，写入共享的 `request_id` 与**最终成功/终态 attempt 的 `attempt_id`**；失败 attempt 仅写入结构化日志与指标。**该方案直接违反 `docs/m1/failure-modes.md:35`（“每个 attempt 必须独立记录状态、Provider、错误和耗时”）、`docs/m1/test-plan.md:58`（“一个请求的多个 attempt 可分别查询”）与 `ADR-0006:16`（“请求与尝试分表”）确立的原则**：选择方案 1 必须由项目负责人**显式豁免该原则**并在决策记录中留痕（写明豁免范围、日志/指标补偿手段与未来补齐计划），不得默认视为可接受。
     - **方案 2（R2 完整模型，推荐）**：启用 `ADR-0006` 中的 `requests` / `request_attempts` 分表，共享 `request_id` 下按 `attempt_id` 独立记录每次尝试的状态、Provider、错误与耗时，由独立迁移窗口执行真实 PostgreSQL 迁移、并发测试与独立审核。
4. **取消边界**：Failover 循环每次发起上游调用前及收到错误后均只检查 `clientCtx.Err()`（见 4.3）；客户端取消立即停止后续尝试，按现有语义落 `error/client_cancelled` + `http_status=0`。网关自有 `budgetCtx`/`attemptCtx` 超时不得走该分支，应归为 `timeout`。
5. **事实落库失败**：不得因 Failover 而重试数据库最终化或把失败请求记为成功；沿用 `CodeFactPersistence` 与 `FactPersistenceFailed` 通知语义，且不计入 Provider 熔断失败。

---

## 6. 流式开始后禁止切换的硬约束

### 6.1 不可突破的安全线

**安全线 = `contractinference.StreamSink.Start()` 被调用并返回**（`gateway/internal/httpapi/stream_writer.go:24-31`），此时 HTTP 200 与 `Content-Type: text/event-stream` 已提交并 Flush。此后：

- **禁止**切换 Provider、禁止重试上游、禁止重新调用 `ChatCompletionsStream`；
- **禁止**修改 HTTP 状态码、响应头或已写入的 SSE 字节；
- **禁止**伪造 `[DONE]` 或新增 SSE 错误事件；
- **禁止**把流中断记录为 `success`（沿用 `service.go:408-436` 的分类与 `FinalizeStream` 一次最终化）。

依据：`AGENTS.md:84`、`ENGINEERING_RULES.md` 第 6 章、`docs/roadmap/PROJECT_ROADMAP.md:269,289`、`docs/m1/failure-modes.md:34`、`docs/m1/state-machines.md:115`、`docs/m1/streaming-facts-design.md:111,345-349`、`contracts/inference/README.md:20-21,64`。

### 6.2 建议的硬性实现约束（待批准后落地）

1. **M1/P2 流式单尝试模式**：`modules/inference/service.go` 的 `Stream` 路径保持“一次 `resolveProvider` + 一次 `ChatCompletionsStream` + 一次 `FinalizeStream`”，**不接入 Failover 循环**；核心不变量为 `ChatCompletionsStream` 调用次数严格等于 `1`（由单元/HTTP 测试直接断言）。
2. **未来获批的首包前 Failover 模式（P5，须单独审批）**：仅当 `!started && attemptCount <= maxAttempts`（发起下一次尝试前为 `attemptCount < maxAttempts`）且 `clientCtx.Err() == nil` 且下一候选非 `open` 时，才允许切换；`Start()` 之后从代码结构上杜绝任何再次调用 Provider 的路径。测试用例按模式分别断言：单尝试模式恒为 `1`；获批模式最多 `maxAttempts` 且仅在 `!started` 区间内发生。
3. **通用不变量（两种模式均适用）**：`sink.Start()` 一旦返回，`started = true`，此后**始终禁止切换 Provider**，无例外；项目契约中 `StreamOutcome.Started=true` 表示响应头已提交（即使首个 `Write` 失败也为 `true`，`contracts/inference/README.md:21`），因此**不能**以“是否写出第一个 SSE 数据块”作为安全线，必须以 `sink.Start()` 为准。
4. **健康计数仍可更新**：200 后上游读失败、超时、断开仍可计入 Provider 被动失败计数（见 2.2），客户端取消与下游写失败不计入；均只影响**后续请求**的熔断状态，不影响当前请求。
5. **不伪造终止语义**：上游中途断开时保持已转发字节原样，记录 `error` + 对应 `error_code`，保留已收到的合法 `actual` Usage；HTTP 层继续以 `outcome.Started || sink.started` 双重防御保证不写错误状态（`chat_handler.go:82-86`）。

---

## 7. 与 ProviderRegistry、inference.Service、Observer、Admin API 的接入点

> 下表为**接入点建议**；涉及公共契约的改动均须向契约窗口提交变更申请，装配由独立集成窗口完成，不触碰模块所有权边界（`ENGINEERING_RULES.md` 第 21 章）。

| 组件 | 当前职责与位置 | 建议接入点 | 契约/窗口影响 |
|---|---|---|---|
| `ProviderRegistry` | `modules/provider/registry.go`：`Register/Resolve/Names`，实现 `contractinference.ProviderResolver`；`main.go:32-47` 启动时按 `PROVIDERS_JSON` 构建 | 保持 `ProviderResolver` 不变；在 `modules/provider`（或经审批的独立 `modules/resilience`）新增健康跟踪器 `HealthTracker`，提供 `Record(provider, Kind, success)`、`State(provider)`、`Candidates(names)`、`Snapshot()`；Registry 负责按名称提供候选集合，不内嵌业务路由策略 | 若 `inference` 需经公共接口访问健康状态，需在契约层定义（如 `contracts/providerhealth` 或扩展 `contracts/inference`），由契约窗口审批；不得让 `inference` 直接导入 `modules/provider` |
| `inference.Service` | `modules/inference/service.go`：`Complete` / `Stream` 编排、Usage 选择、终态分类、事实最终化 | `Complete`：新增候选循环与分类驱动的 Failover 决策（受 D-09 门禁与第 5 节约束）；`Stream`：保持单尝试，仅在错误上报点调用健康记录。所有错误仍以 `*contractinference.Error{Code, Cause}` 表达 | 若需传入健康/候选接口，优先通过 `NewService` 可选依赖注入，避免破坏现有 `Service` 契约；错误码是否细分由契约窗口决定 |
| `Observer` | `contracts/inference/types.go:69-76`、`observability/observer.go`：`RequestCompleted`、`FactPersistenceFailed` | 建议扩展接口（或新增独立健康观测接口）增加 `ProviderOutcome(provider, kind, retryable, success)`、`CircuitStateChanged(provider, from, to, reason)`、`FailoverDecision(requestID, from, to, attempt, reason)`；`PrometheusObserver` 映射为指标与 key=value 结构化日志 | 公共契约变更 → 契约窗口；`observability` 实现 → 观测/集成窗口；未扩展前不得把 Prometheus 依赖引入 `modules/inference` |
| Admin API | `modules/adminapi/http.go:96-119` `/admin/providers` 从 `ProviderConfig` 与 `Repository.ListProviders` 组装，仅含 BaseURL/KeyConfigured | 在 `httpapi/server.go` 构造 `adminapi.ProviderConfig` 时注入只读健康快照函数/接口，向 `/admin/providers` 增加 `health_state`、`last_transition_at`、`failure_count`、`cooldown_remaining_ms`、`last_error_kind`；**不新增手动改状态端点**（若需重置/摘除，必须另立审批与审计，见第 10 节 Q11） | 若扩展 `contracts/adminapi/types.go` 响应字段，由契约窗口审批；只读快照不违反 `adminapi` 只读读模型例外，且不得写入 Provider 或其他模块表 |
| `httpapi` | `chat_handler.go`、`stream_writer.go`、`server.go` | 保持 HTTP 适配与错误码映射；仅当负责人批准脱敏/透传后才修改 `writeInferenceError`；流式 200 后防御保持不变 | 不改 `/v1/chat/completions` 请求 Schema；错误结构变更需契约窗口审批 |
| `config` / `main` | `config/config.go`、`cmd/gateway/main.go`、`httpapi/server.go` | 增加开关与阈值配置、解析与校验；`main` 构造健康跟踪器并注入 `inference.NewService` 与 `adminapi.ProviderConfig` | 集成窗口统一装配；`.env.example` 与 `compose.yaml` 同步（如需） |
| `/healthz` | `httpapi/server.go:40-43` | **保持不变**，不纳入 Provider 健康；需反映真实依赖时另案设计 `GET /healthz/ready` 或独立探针 | 避免单 Provider 故障导致网关被负载均衡摘除 |

---

## 8. 指标、日志、配置项和默认值建议

### 8.1 Prometheus 指标（建议，沿用 `gateway_*` 命名与低基数原则）

| 指标 | 类型 | 建议标签 | 用途 |
|---|---|---|---|
| `gateway_provider_health_state` | Gauge | `provider` | 当前状态编码（0=healthy, 1=degraded, 2=open, 3=half_open） |
| `gateway_provider_circuit_transitions_total` | Counter | `provider`, `from`, `to`, `reason` | 熔断迁移次数与原因 |
| `gateway_provider_requests_total` | Counter | `provider`, `result`, `error_kind` | `result`: `success`/`failure`/`rejected_by_breaker`；`error_kind` 取第 4 节枚举 |
| `gateway_provider_failures_total` | Counter | `provider`, `error_kind` | 可归因 Provider 失败计数，驱动告警与阈值核对 |
| `gateway_provider_breaker_rejections_total` | Counter | `provider`, `reason` | 熔断快速拒绝；`reason` 取 `open` / `half_open_quota_exhausted` / `all_providers_open` |
| `gateway_failover_attempts_total` | Counter | `model_alias`, `attempt_index`, `result` | 每次尝试的顺序与结果；`attempt_index` 有界 |
| `gateway_failover_exhausted_total` | Counter | `model_alias` | 候选耗尽或预算耗尽 |
| `gateway_provider_probe_requests_total` | Counter | `provider`, `result` | 仅启用主动探测或半开探测时 |

**标签基数约束**：`provider` 与 `model_alias` 由静态配置界定；**禁止**把 `request_id`、`attempt_id`、`APIKeyID`、`TenantID`、IP、上游错误正文或模型全量自由文本作为指标标签；细粒度排查走结构化日志。

### 8.2 结构化日志（建议，沿用 `observer.go` 的 key=value 风格）

- `event=provider_error provider=... kind=... http_status=... retryable=... request_id=... attempt_id=...`
- `event=provider_health_transition provider=... from=... to=... reason=... failures=... window=... request_id=...`
- `event=breaker_rejected provider=... cooldown_remaining_ms=... request_id=...`
- `event=failover_decision request_id=... from=... to=... attempt=... max_attempts=... reason=...`
- `event=provider_probe provider=... result=... duration_ms=...`（仅主动/半开探测）

**敏感信息红线**（`ENGINEERING_RULES.md` 第 10.6、15.3、17.8 节）：
- 不得记录明文 API Key、Bearer Token、Authorization 头、Provider 密钥、密码、完整请求体或上游错误正文。
- **既有风险需单独整改**：`modules/provider/tokenhub.go:119` 当前 `log.Printf("upstream url=%s body=%s", url, string(req.Body))` 直接打印完整请求体；本设计不擅改该行为，但建议在 P1 错误分类落地时一并评估脱敏（涉及既有测试 `tokenhub_test.go` 的日志断言）。

### 8.3 配置建议与默认值（全部待确认）

| 环境变量（建议） | 默认值 | 说明 |
|---|---|---|
| `PROVIDER_HEALTH_ENABLED` | `false` | 总开关；D-09 未修订前保持关闭，不得默认启用 Failover |
| `PROVIDER_HEALTH_MODE` | `passive` | `passive` / `passive+active`；主动探测默认关闭 |
| `PROVIDER_BREAKER_CONSECUTIVE_THRESHOLD` | `5` | 连续失败熔断阈值 |
| `PROVIDER_BREAKER_WINDOW` | `60s` | 滑动窗口长度 |
| `PROVIDER_BREAKER_MIN_REQUESTS` | `20` | 失败率判定的最小样本数 |
| `PROVIDER_BREAKER_FAILURE_RATE` | `0.5` | 窗口失败率阈值（可关闭，仅用连续失败阈值） |
| `PROVIDER_BREAKER_COOLDOWN` | `30s` | 熔断冷却时间 |
| `PROVIDER_BREAKER_COOLDOWN_JITTER` | `0.2` | 冷却抖动比例 |
| `PROVIDER_BREAKER_HALF_OPEN_MAX_PROBES` | `3` | 半开最大并发探测数 |
| `PROVIDER_BREAKER_HALF_OPEN_SUCCESS_THRESHOLD` | `2` | 半开恢复所需连续成功次数 |
| `PROVIDER_FAILOVER_MAX_ATTEMPTS` | `3` | 单次非流式请求最大尝试数（含主 Provider） |
| `PROVIDER_NON_STREAM_TIMEOUT` | `15s` | 非流式单次尝试总超时（补齐当前仅响应头超时缺口；相对当前 30s 响应头超时属行为变化，需 Q6 批准） |
| `PROVIDER_FAILOVER_TOTAL_TIMEOUT` | `60s` | 所有尝试共享的总预算；**必须满足 `> PROVIDER_NON_STREAM_TIMEOUT × PROVIDER_FAILOVER_MAX_ATTEMPTS`**（默认 `60s > 45s`），否则启动 fail-fast |
| `PROVIDER_FAILOVER_RETRY_TIMEOUT` | `true` | 若设为 `false`（例如坚持总预算 30s），须明确 `timeout` 不参与 Failover；与总预算不变量二选一 |
| `PROVIDER_FAILOVER_RETRY_429` | `false` | 是否允许 `429` 跨 Provider Failover；对应 Q5 与 `*provider.Error.RetryAfter` |
| `PROVIDER_FAILOVER_MAX_RETRY_AFTER` | `5s` | `429` 等待上限，防止超大 `Retry-After` 耗尽总预算 |
| `PROVIDER_HEALTH_SHARED_BACKEND` | `memory` | `memory` / `redis`；`redis` 需批准扩展 D-07 用途且仅多实例时使用 |
| `PROVIDER_ACTIVE_PROBE_INTERVAL` / `TIMEOUT` / `PATH` | `30s` / `5s` / `/models` | 仅 `passive+active` 启用 |

配置加载需做正数/合法 duration 校验并启动 fail-fast（沿用 `config/config.go` 对 `MAX_REQUEST_BODY_BYTES`、`RATE_LIMIT_RPM` 的做法），**尤其必须校验超时预算不变量**；`.env.example` 与文档由集成窗口同步。

---

## 9. 测试矩阵（全部为计划，本窗口未执行任何测试）

| 层次 | 场景 | 预期断言 | 阶段 |
|---|---|---|---|
| 单元 | 错误分类表：4xx/408/429/5xx/超时/连接失败/取消/流中断/未知；429 `RetryAfter` 解析与上限 | 每类得到唯一 `ErrorKind`；客户端取消优先；`RetryAfter` 受 `MAX_RETRY_AFTER` 约束；`errors.Is(err, context.Canceled)` 兼容；不暴露上游正文 | P1 |
| 单元 | `clientCtx` 与 `budgetCtx`/`attemptCtx` 区分 | 自有预算/单次超时且 `clientCtx.Err()==nil` → `timeout`（可 Failover、计入熔断失败），**不得**记为 `client_cancelled`；客户端取消 → `client_cancelled` 且不计熔断失败；两者同时到期的竞争按客户端取消优先 | P1/P3 |
| 单元 | 熔断状态机迁移：`healthy→degraded→open→half_open→healthy/open` | 合法迁移成功、非法迁移拒绝；成功清零连续失败；窗口统计与阈值精确 | P2 |
| 单元 | 半开探测配额耗尽与冷却抖动 | 并发下不超过 `MAX_PROBES`；**配额耗尽时快速拒绝并记录 `half_open_quota_exhausted`，不排队、不绕过配额**；任一探测失败立即重开；冷却时间有界且带抖动 | P2 |
| 单元 | 熔断失败计数**负向断言**：客户端取消、下游写失败、业务 4xx（非408/429）、事实落库失败 | 四类均**不递增** `gateway_provider_failures_total`、不增加连续失败计数、不触发 `open` 迁移；落库失败仅递增 `gateway_fact_persistence_failures_total` | P2 |
| 单元 | 流式被动健康计数：成功 / 200 后上游中断 / 客户端取消 / 写失败 | 流式成功计入 Provider 成功并清零连续失败；200 后上游读失败/断开计入被动失败；客户端取消与写失败**不计入**熔断失败；落库失败不改变健康计数 | P2 |
| 单元 | 候选顺序与过滤：`open`、`half_open` 配额耗尽、去重、无 fallback、模型映射缺失 | 主 Provider 优先；`open` 与已尝试 Provider 不重复入选；无配置时 attempts=1 | P3 |
| 单元 | 重试上限、超时预算与不可重试错误 | 最多 `MAX_ATTEMPTS`；同 Provider 不重试；`timeout` 场景在 `TOTAL > SINGLE × MAX_ATTEMPTS` 下确有 ≥2 次尝试机会；4xx/取消/事实失败立即停止；`429` 等待不超过 `MAX_RETRY_AFTER` 与剩余预算 | P3 |
| 单元 | 配置校验（含超时预算不变量） | 非正阈值、非法 duration、未知 mode 启动 fail-fast；`TOTAL <= SINGLE × MAX_ATTEMPTS` 且 `RETRY_TIMEOUT=true` 时 fail-fast；`RETRY_TIMEOUT=false` 时 timeout 不参与 Failover | P1/P3 |
| 契约 | `contracts/provider`：`MockProvider` 与真实 `OpenAICompatible` 经接口调用返回结构化错误 | 方法签名/字段（含 `RetryAfter`）与契约一致；`Unwrap` 透传；`contract_test.go` 兼容策略按契约窗口定义 | P1 |
| 契约 | `contracts/inference`：`Service`、错误码、扩展 `Observer` | `modules/inference` 不引入 `net/http`/Prometheus/store；Mock 与真实实现行为一致；错误码映射不变或经批准升版 | P1/P2 |
| 契约 | `contracts/adminapi`：健康字段与只读快照 | 不返回 API Key；字段缺失/未启用时向后兼容 | P2 |
| HTTP（`httptest`） | 错误映射与脱敏（**有对外行为变化**） | 上游 4xx/5xx 的对外状态与文案符合 Q4 决策；不回显上游响应正文；401/404/413/429 既有语义不变 | P1 |
| HTTP | **流式首包前失败 / 熔断拒绝（未调用 `Start`）** | 上游首包前 5xx/超时/连接失败或 `open` 快速拒绝时返回 502、无 `text/event-stream`、事实 `error` + `http_status=502`；客户端取消不写响应且 `http_status=0`；`ChatCompletionsStream` 调用次数符合模式（单尝试模式为 0 或 1） | P2/P3 |
| HTTP | **流式 `Start()` 后保持 200（加强现有 `stream_test.go`）** | 上游 5xx/超时/断连/读失败时 `WriteHeader` 恰 1 次且为 200；不切换 Provider、不重试、不伪造 `[DONE]`、不新增 SSE 错误事件；保留合法 Usage；单尝试模式 `ChatCompletionsStream` 严格 1 次；未来获批模式仅在 `!started` 区间内≤ `maxAttempts` | P2/P3/P5 |
| HTTP | `open` 状态对流式请求的作用边界 | `open` 时新流式请求在 `Start()` 前拒绝 502、不写 200；已 `Start()` 的在途流不被熔断中断、不切换，按既有分类最终化 | P2 |
| HTTP | 非流式 Failover 成功与耗尽 | 主失败→备成功返回 200；**所有尝试共享同一 `request_id`，仅 `attempt_id` 区分**；终态事实按 Q2 方案记录（方案 1 需负责人豁免记录）；耗尽返回明确 502；上游调用次数符合上限 | P3 |
| HTTP | 客户端取消中断 Failover | 取消后不再调用备用 Provider；无响应体；事实为 `client_cancelled` + `http_status=0`；熔断失败计数不变 | P3 |
| HTTP | 熔断快速拒绝与 `/admin/providers` 展示 | `open` / `half_open` 配额耗尽不调用 Provider；Admin 展示状态与时间戳且不含密钥；`/healthz` 不受影响 | P2 |
| 真实上游（httptest 仿真） | 4xx/429/5xx/响应头超时/body 卡住/连接重置/流中重置 | 分类准确；Body 全部关闭无泄漏；超时有上界；流中断不重试；429 `RetryAfter` 生效 | P1/P2/P3 |
| 真实上游（门控 `PROVIDER_REAL_UPSTREAM=1`） | 两个真实 OpenAI 兼容 Provider 的非流式主备与流式单尝试 | 仅显式门控执行；`max_tokens=1` 与有界超时；不输出 API Key；如实记录环境/耗时/结果 | P3/P5 |
| 并发（`-race`，需 CGO 与 gcc） | 32 协程竞争熔断阈值、半开探测配额、状态迁移 | 状态单调合法；探测数不超限；配额耗尽拒绝数精确；无数据竞争；无 panic | P2（R2） |
| 并发 | 真实 PostgreSQL 多 attempt 事实（若选 Q2 方案 2） | 共享 `request_id`、按 `attempt_id` 独立记录；唯一约束/事务/锁顺序成立；并发最终化无混合态；`ErrFactConflict` 正确 | P3（R2） |
| 故障注入 | 上游持续 5xx/超时/连接重置、Redis 不可用、DB 写失败、进程重启 | 熔断按策略打开/恢复；Redis 故障按 fail-open 且指标告警；事实不丢不重复；重启后内存状态清零行为符合声明 | P2/P3/P4 |
| 故障注入 | 全部候选 `open`、主备同时故障 | 按 Q9 决策返回 502 或受限探测，不发生级联放大或无限循环 | P3 |
| 真实 Redis 与双实例（P4） | 两 Gateway 实例共享 Redis 健康状态，Lua 原子性 | 跨实例阈值一致；Redis 重启后可重建；故障注入下 fail-open 行为一致 | P4（R2） |

**测试真实性说明：** 现有 CI 的 `backend` job（`.github/workflows/ci.yml:46`）设置 `CGO_ENABLED: "0"` 用于静态构建，另设独立 `race` job 以 `CGO_ENABLED=1` 在 `ubuntu-latest` 运行 `go test -race -count=1 ./...`（提交 `47cb651`，运行 `51424124628` 已通过）；本地 Windows 模块记录显示环境缺少 gcc（`modules/provider/README.md:146`），本机仍无法执行 `-race`。真实 PostgreSQL/Redis 用例已有 `TEST_DATABASE_URL` / `TEST_REDIS_ADDR` 门控，真实上游已有 `PROVIDER_REAL_UPSTREAM` 门控，设计阶段均不得记为通过。

---

## 10. 分阶段实施建议与待项目负责人确认的问题

### 10.1 分阶段实施建议（全部以门禁通过为前提）

| 阶段 | 前置门禁 | 内容 | 风险等级与审核 |
|---|---|---|---|
| **P0：决策与契约申请** | 负责人答复 Q1～Q6；契约窗口审批契约增量 | 修订或明确 D-09 范围；确定多 attempt 事实承载方案（如选方案 1 须完成原则豁免留痕）；向契约窗口提交 `contracts/provider`、`contracts/inference`、`contracts/adminapi`（如需要）变更申请 | 决策/契约层；未经审批不得进入 P1 |
| **P1：错误分类、脱敏与可观测性（有对外行为变化）** | P0 完成；Q3/Q4 获批 | `OpenAICompatible` 包装结构化错误（含 `RetryAfter`）；分类指标与结构化日志；**对外行为变化**：502 错误消息脱敏（不再回显上游正文）、4xx/429 映射按 Q4 调整、非流式单次超时按 Q6 调整；**不启用熔断/Failover**；补单元/契约/HTTP 回归测试并同步更新受影响断言。**已按第 12 节决策落地 P1 的约定子集（结构化错误分类、被动健康观测、低基数指标与脱敏状态变化日志），4xx/429 透传与单次超时调整不在 M1 范围** | R1（若涉及 HTTP 错误契约或超时契约则按 R2 评估）；依赖边界测试、错误分类全表测试、对外行为变化回归 |
| **P2：被动健康与内存熔断** | **Q1 选择 A（修订 D-09 授权在 M1 实施，否则本阶段与 P3 整体延后至 M2）**；P1 验证通过；D-09 单实例确认（Q8）；Q6 参数批准 | 进程内健康状态机、失败计数、熔断快速拒绝、半开配额与恢复、流式成功/中断被动计数、Admin 只读健康展示；**仍关闭 Failover，流式保持单尝试**；补并发与故障注入 | 并发控制按 **R2**：并发测试、故障注入、独立交叉审核 |
| **P3：非流式首包前 Failover** | **Q1 选择 A**；P2 稳定；Q2 事实方案落地（方案 2 含必要迁移审批；方案 1 须有负责人显式豁免记录）；Q5/Q6/Q7 确定；超时预算不变量校验通过 | 候选顺序、重试上限与总预算（含 `clientCtx`/`budgetCtx` 区分、`RetryAfter`、取消与幂等边界）；**流式路径保持单尝试不变**；补 HTTP/真实上游/故障注入测试 | **R2**：真实 PostgreSQL（若改事实模型）、独立审核、人工批准 |
| **P4：多实例共享状态（M2）** | 明确允许多个活跃网关进程；批准扩展 D-07 Redis 用途 | Redis Lua 原子计数与状态 CAS、TTL 与故障策略、双实例并发与故障注入 | **R2**：真实 Redis 并发与故障注入、独立审核、人工批准 |
| **P5：主动探测与流式扩展（可选，非 M1）** | P4 通过；单独审查流式安全与事实语义 | 低频主动探针；或评估“流式首包前（`Start()` 前）有限 Failover”；**任何情况下不解除 `Start()` 后禁切换约束** | R2；独立审核与人工批准 |

**明确不在本设计授权内**：流式开始后切换 Provider、客户端幂等键与响应重放、HA 租约/fencing、动态最优调度、修改 `/healthz` 语义、新增数据库迁移、手动变更熔断状态的 Admin 写接口、把健康状态写入业务事实表。

### 10.2 待项目负责人确认的问题

| 编号 | 问题 | 可选方案与建议 | 影响 |
|---|---|---|---|
| **Q1（门禁）** | **D-09 明确“M1 不实现自动 Failover、重试”。是否修订 D-09 授权 M1 实施熔断/非流式 Failover，还是 M1 仅做错误分类与健康指标，将熔断/Failover 延后至 M2？** | A. 修订 D-09，M1 依次实施 P1→P2→P3；B. **建议 B**：保持 D-09，M1 仅 P1（分类+脱敏+指标，无自动切换），**P2/P3 整体延后至 M2 并按 M2 门禁重新评审**；仅当 M1 演示明确需要自动 Failover 时选 A | 决定所有后续阶段的合法性与 R2 审核成本；P2/P3 门禁与 B 选项严格一致 |
| **Q2（门禁，R2）** | 多 attempt 的失败事实如何承载？ | 方案 1：沿用单表，共享 `request_id`、仅最终化终态事实（写入终态 attempt 的 `attempt_id`），失败 attempt 只记日志/指标；**该方案违反 `failure-modes.md:35`、`test-plan.md:58`、`ADR-0006:16` 的“每个 attempt 独立记录”原则，选择时必须由负责人显式豁免并留痕**；方案 2（推荐）：启用 `requests`/`request_attempts` 分表，共享 `request_id` 下按 `attempt_id` 独立记录（独立迁移窗口 + 真实 PG 测试）。**若选 Q1-A 则必须二选一；两种方案均严禁按 attempt 生成 `request_id`** | 决定是否需要数据库迁移、独立审核与人工批准；当前单表事实契约不支持多 attempt 终态 |
| **Q3（契约门禁）** | 是否批准在 `contracts/provider` 增加结构化错误类型（含 `RetryAfter`），并如何处理现有“原始错误传播”断言？ | A. 新增 `*provider.Error`（保留 `Unwrap`，显式升版契约测试）；B. 不改契约，仅在 `modules/provider` 内部包装并用可选接口暴露分类（不推荐，破坏模块边界） | 决定 P1 能否落地；`RetryAfter` 与 Q4/Q5 联动，二者都不批准时可移除 |
| **Q4** | 对外 HTTP 错误是否脱敏与透传？ | 是否停止回显上游响应正文；`upstream 4xx` 是否仍统一 502，还是透传 4xx/429 与 `Retry-After`；是否新增统一 `code` 字段 | 涉及 `contracts/httpapi/error.go` 与 `docs/m1/api.md` 契约，影响前端错误态；P1 明确标注为行为变化 |
| **Q5** | `429` / `408` 是否计入熔断失败、是否触发跨 Provider Failover？ | 建议 429 不计入熔断、默认 `PROVIDER_FAILOVER_RETRY_429=false`；若批准重试则使用 `*provider.Error.RetryAfter` 并受 `MAX_RETRY_AFTER` 与总预算约束；408 计入并可切换 | 决定错误分类表、熔断灵敏度与 `RetryAfter` 字段是否保留 |
| **Q6** | 第 3 节熔断阈值、冷却、半开参数与第 8.3 节默认值（含 `15s` 单次超时、`60s` 总预算与预算不变量）是否批准？ | 建议连续失败 5 次或 60s 窗口 ≥20 请求且失败率 ≥50% → 冷却 30s±20% → 半开 3 并发/2 次成功恢复；总预算 `60s > 15s × 3`；若坚持 `30s` 总预算则须同时设 `PROVIDER_FAILOVER_RETRY_TIMEOUT=false`（timeout 不参与 Failover） | 未经确认不得写入代码作为既定产品规则（`failure-modes.md:40`）；单次超时 `15s` 相对现状 30s 响应头超时属行为变化 |
| **Q7** | Failover 候选顺序与模型映射来自哪里？ | 沿用 `model_aliases.priority` / 扩展表 / 静态 `PROVIDERS_JSON` 显式 fallback；跨 Provider 的 `upstream_model` 等价性由谁声明？ | 与 D-04 / ADR-0004 §6 待细化问题强相关；语义不一致时禁止自动切换 |
| **Q8** | 是否允许多个活跃网关进程共享同一数据库？ | D-09 当前禁止横向扩展同一写入数据库；若仅允许单实例 → 方案 A 内存状态；若允许多实例 → 方案 B Redis 共享并批准扩展 D-07 用途 | 决定是否需要多实例一致性与 R2 并发验证 |
| **Q9** | 全部候选 `open` 时如何降级？ | 建议快速返回 502 并告警；备选：受限强制探测“最不坏 Provider” | 影响可用性与级联故障风险 |
| **Q10** | 是否启用主动探测？ | 建议 M1/M2 首期仅被动；若启用需批准探针路径、频率、配额成本与凭据使用边界 | 决定额外上游费用与误判风险 |
| **Q11** | Admin API 是否仅只读展示健康，还是允许手动重置/摘除？ | 建议仅只读展示；若需手动操作，必须设计授权、二次确认与审计记录（`ENGINEERING_RULES.md` 第 10、15 章） | 影响 `contracts/adminapi` 与审计范围 |
| **Q12** | 模块归属与窗口分工如何确定？ | 健康/熔断放在 `modules/provider` 还是独立 `modules/resilience`（路线图 §4.3 建议名）；契约变更由契约窗口、装配由集成窗口、迁移由独立迁移窗口 | 遵循第 21 章，避免越界写入与重复建设 |

---

## 11. 本窗口执行与验证声明

- 本窗口仅在授权 Worktree 内新增 `docs/engineering/provider-health-failover-design.md`；**未修改任何生产代码、公共契约、数据库迁移、配置、Compose、CI 或其他文档**；主仓库与其他 Worktree 仅只读。
- 未执行任何编译、单元、契约、HTTP、真实 PostgreSQL/Redis、真实上游、并发或故障注入测试；第 9 节所有用例状态均为**未执行**。
- 文中所有阈值、错误类型、状态模型、契约增量与实施阶段均为**待确认建议**；在 Q1/Q2/Q3 门禁通过前，不得据此修改生产代码或宣称已实现健康检查、熔断或 Failover。

## 12. 项目负责人确认决策（2026-12-23）

1. **M1 范围：** 只实施 P1 的结构化 Provider 错误分类、被动健康观测、指标与日志。
2. **不实施：** 自动 Failover、多 attempt 事实模型、主动探测、熔断拒绝、Redis 健康状态共享、4xx/429 透传。
3. **健康检查：** 仅根据真实请求结果被动更新，不产生额外上游调用。
4. **HTTP 映射：** 保持现有 502 行为，只脱敏上游错误正文，不改变客户端状态码契约。
5. **流式：** 保持单尝试，`sink.Start()` 后禁止切换和重试。
6. **后续门禁：** P2/P3 如需实施，必须另行修订 D-09、批准多 attempt 事实承载并完成 R2 审核。

本节取代前文关于 M1 范围尚未确认的门禁表述；未选择的扩展方案继续保留为未来设计。

## 13. 实施状态（P1 被动健康观测，2026-12-23）

按第 12 节决策，M1 已落地 P1 的被动健康观测子集，**未实施**任何熔断拒绝、自动 Failover、主动探测、多实例共享状态、Admin 健康字段或 4xx/429 透传：

| 组件 | 已实施内容 |
|---|---|
| `contracts/provider` | `ErrorKind`（`http_4xx`/`http_429`/`http_5xx`/`timeout`/`connection`/`canceled`/`stream_interrupted`/`unknown`）、`*Error`（含 `Unwrap`，脱敏 Cause）与 `IsKind` |
| `contracts/inference` | `Observer.ProviderRequestCompleted(providerName string, kind provider.ErrorKind)`；标准 `MockObserver.ProviderRequestCompletedFunc` |
| `modules/provider` | `OpenAICompatible` 将上游 `>=400` 与传输/读错误包装为 `*provider.Error`，502 响应不再回显上游正文；方法签名与流式单尝试不变 |
| `modules/inference` | `noopObserver` 实现新方法；`Complete` 成功传空 `kind`、上游失败按 `ErrorKind` 上报；`Stream` 首包前失败按 `ErrorKind` 上报、200 后终态正常结束传空 `kind`、上游读中断/超时上报 `stream_interrupted`/`timeout`；客户端取消与下游写失败计为 `canceled` 或跳过，**不计为 Provider 故障**；无法归类用 `unknown`；事实落库失败不影响健康计数 |
| `observability` | `PrometheusObserver` 以 `sync.Mutex` 维护进程内被动健康状态：仅 `http_5xx`/`timeout`/`connection`/`stream_interrupted`/`unknown` 计入连续失败（0～2 `healthy`、3～4 `degraded`、≥5 `unavailable`），成功清零；`http_4xx`/`http_429` 仍计入 `gateway_provider_requests_total{result=failure}` 但对健康中性（不增加连续失败、不改变状态、不输出状态变化日志）；`canceled` 整条信号跳过（不计请求结果、不进入健康状态）；新增 `gateway_provider_requests_total{provider,result=success\|failure}` 与 `gateway_provider_health_state{provider,state=healthy\|degraded\|unavailable}`（当前状态 1、其余 0）；仅在状态变化时输出脱敏 `event=provider_health_transition provider=... from=... to=... consecutive_failures=... reason=...` 日志 |

**健康口径：** 业务级 4xx/429 代表请求本身或上游限流，不等同于 Provider 故障，因此只体现在请求计数中；`canceled`（客户端取消）与下游写失败、事实落库失败均不进入健康统计；200 后客户端取消不报告 `ProviderRequestCompleted` 信号。状态与 Gauge 在同一临界区更新，保证并发下观测一致。

**边界与限制：** 健康状态为进程内可重建缓存，不写入 `request_logs`/`usage_events`，不接入 `/healthz`，不影响路由或 HTTP 502 映射；服务重启后从 `healthy` 起步，不提供跨实例一致性。上文第 2～9 节中的熔断阈值、滑动窗口、半开探测、冷却抖动、Failover 预算与 Redis 共享方案仍为**未实施的设计建议**，P2/P3 须按第 12 节第 6 条另行修订 D-09、批准多 attempt 事实承载并完成 R2 审核。

**已执行验证：** `go -C gateway test ./...`、`go -C gateway vet ./...`（详见集成窗口完成报告）；未执行 `-race`、真实 PostgreSQL/Redis、真实上游或故障注入测试。
