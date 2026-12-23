# M1 流式事实设计：缺口、状态机与事务边界

**状态：** 第 10 节决策已批准；流式事实闭环第一阶段（零迁移方案）已集成，单元/HTTP 测试通过；真实 PostgreSQL、并发与故障注入验收由主控统一执行，未完成前不得上线。第 11 节记录集成实施状态。
**风险等级：** R2（涉及请求/用量事实、数据库约束、并发与取消语义）
**日期：** 2026-12-22
**证据类型：** 对 `AGENTS.md`、`docs/engineering/ENGINEERING_RULES.md`、`docs/m1/partial-facts-scope.md`、`docs/m1/state-machines.md`、`docs/m1/failure-modes.md`、`docs/m1/decisions.md`、`docs/m1/adr/0002-request-usage-consistency.md`、`docs/m1/adr/0005-cancellation-usage-semantics.md`、`docs/m1/adr/0006-simplified-m1-r2-scope.md`、`docs/m1/r2-simplified-review.md` 及当前 `gateway/internal/httpapi/chat.go`、`gateway/internal/modules/facts/`、`gateway/internal/contracts/facts/types.go`、`gateway/internal/store/queries.go`、`gateway/internal/provider/tokenhub.go`、`migrations/001_init.sql`、`migrations/004_usage_idempotency.sql` 的静态审查

> 本文只做设计，不修改任何 Go 代码、公共契约、数据库迁移或历史事实。文中所有状态名、字段、错误分类、迁移与落库策略均为**建议方案**，不是已实现能力。D-05、D-07、D-08 保持待确认，本文不替项目负责人定案；`docs/m1/r2-design-simplified.md` 当前为 `Blocked by Review v4`，不得作为实施依据。已批准的第一阶段范围仅为非流式部分事实链路（`docs/m1/partial-facts-scope.md`），流式事实明确延后。

---

## 1. 当前流式事实缺口与不变量

### 1.1 当前流式实现链路（代码证据）

`gateway/internal/httpapi/chat.go:195-281`：

```text
检查 Flusher -> Provider.ChatCompletionsStream(r.Context())
  -> 首包失败：仅递增指标，返回 502，不写 request_logs / usage_events
  -> 设置 200 + SSE 头并 Flush（此时已不可改 HTTP 状态码）
  -> bufio 按行 ReadString('\n')：原样转发 -> Flush -> 仅解析单行 "data:" JSON 截获 usage
  -> 读错误或写错误均 break，丢弃具体错误
  -> 固定 InsertRequestLog(dbCtx, ..., "success", 200, latency, "")，忽略错误
  -> 固定写 success 指标，以 float64 累加 Token 指标
  -> usageJSON 为空时置 "{}"，InsertUsageEvent(dbCtx, ...)，忽略错误
```

`gateway/internal/store/queries.go:9-36` 的两次写入均为普通 `INSERT`，无 `ON CONFLICT`、无事务、无结果校验。`InsertUsageEvent` 仅在 `{}`/`null`/空时把 `usage_source` 置 `unknown`，其余置 `actual`；`status` 恒为 `success`。

### 1.2 缺口清单

| 编号 | 缺口 | 代码证据 | 影响 |
|---|---|---|---|
| G1 | 流式首包失败完全不写请求日志 | `chat.go:203-213` | 请求事实缺失，成功率分母失真 |
| G2 | 循环退出原因全部丢失，固定写 `success` | `chat.go:225-260` | 客户端取消、上游断开、写客户端失败、读失败均被记为成功 |
| G3 | 请求日志与 Usage 分两次写入且错误被忽略 | `chat.go:260,279`；`store/queries.go:9-36` | 事实静默丢失，日志与用量可能不一致，无幂等 |
| G4 | 写库使用无界 `context.Background()` | `chat.go:258` | 数据库故障时 goroutine/连接可能长期挂起 |
| G5 | 流式绕过 `facts.NormalizeUsage`；Token 指标用 `float64` | `chat.go:265-279` | 非法/缺失/浮点 Token 未分类，可能污染聚合与指标 |
| G6 | 无 `stream`、`ttft_ms`、`error_type`、`usage_status` 列；状态无 CHECK | `migrations/001_init.sql:24-53`、`004_usage_idempotency.sql` | 无法区分取消与失败，无法记录 TTFT 与错误分类 |
| G7 | SSE 仅支持单行 `data:`；多行 `data:`、末尾无换行、多个 usage 块无明确优先级 | `chat.go:235-250` | Usage 或结束事件丢失，后续 usage 块覆盖前序块 |
| G8 | 无终态固化与竞争裁决；取消与成功竞争无定义 | `chat.go:225-255` | 重复最终化或取消/成功并发时状态不确定 |
| G9 | 200/SSE 头已发出后，最终化失败无法回退 HTTP 状态码 | `chat.go:216-220` | 无法用 500 告知客户端持久化失败 |
| G10 | 指标与 Admin 口径错误 | `chat.go:262-272`；`modules/adminapi/postgres.go:51-115` | 取消/断开计入成功；`success_rate` 只识别 `success`/`error` |
| G11 | 无流式中间状态或启动收敛；进程崩溃后流中事实缺失 | `chat.go` 全局 | 未完成请求无痕丢失；完整 R2 收敛设计仍 `Blocked by Review v4` |
| G12 | 上游请求体完整打印、上游错误正文可能回显 | `provider/tokenhub.go:47,84`；`chat.go:211` | 敏感请求内容与上游响应泄露风险（需单独确认整改） |

### 1.3 必须遵守/建议确立的业务不变量

以下 I1～I9 中，I1、I4、I5、I6 有已确认决策依据；其余为设计建议，须审批后实施：

| 编号 | 不变量 | 依据/状态 |
|---|---|---|
| I1 | 同一 `(request_id, attempt_id, event_type='llm_call')` 至多一条最终用量事实 | 已由 `004_usage_idempotency.sql` 唯一索引保证；`ADR-0002` 已确认 |
| I2 | 请求终态与对应 Usage 在同一本地事务提交，或不提交；数据库错误不得静默吞掉，不得把失败记录为成功 | `AGENTS.md` §6、`ENGINEERING_RULES.md` §4、`ADR-0002` 已确认；流式尚未实现 |
| I3 | 终态不可被普通更新覆盖；相同事实重复最终化幂等成功，事实冲突返回 `ErrFactConflict` | 非流式 `modules/facts/service.go` 已实现；流式建议沿用 |
| I4 | 请求状态与 Usage 状态分离：取消不等于成功，也不等于 Usage 未知；已确认的实际 Usage 必须保留，不得补零 | `D-06` / `ADR-0005` 已确认方向 |
| I5 | Token 只接受非负 `int64` 整数；缺失为 `unknown`，非法为 `invalid` 并保留原始 JSON | `partial-facts-scope.md` §1 已实现于非流式；流式建议复用 `NormalizeUsage` |
| I6 | 流式响应已经开始（已发送 200/SSE 头）后，不得修改 HTTP 状态码、不得切换 Provider 或重放上游 | `AGENTS.md` §6、`failure-modes.md` §2 已确认 |
| I7 | 最终事务使用脱离客户端取消的有界上下文；取消原因在进入数据库前固化为终态与错误分类 | `r2-simplified-review.md` v4 阻塞 1、建议约束 |
| I8 | 锁顺序固定为 `request_logs → usage_events`，与现有非流式 `facts` 一致 | `partial-facts-scope.md` §3 已实现于非流式 |
| I9 | 不通过删除、覆盖或合并历史行解决兼容问题；原始 Usage 保留且 Admin 聚合不得因非法值崩溃 | `ENGINEERING_RULES.md` §2、§19；`partial-facts-scope.md` §2 |

---

## 2. 流式状态机（设计建议）

### 2.1 阶段划分与状态定义

当前实现没有 `accepted/running` 落库，请求在一开始生成 `request_id` 与 `attempt_id`（`chat.go:59-69`），流式最终只写终态。建议概念状态如下（**状态命名与是否落库待负责人选择，见 §6**）：

| 阶段 | 概念状态 | 进入条件 | 退出条件 |
|---|---|---|---|
| 准入 | `accepted` | 通过鉴权、JSON 与别名校验，生成 request/attempt 身份 | 调用上游前 |
| 上游建连 | `running` | 调用 `ChatCompletionsStream` | 收到上游响应头或失败 |
| 流式输出 | `running`（+ `output_started`） | 已向客户端写 200 与 SSE 头 | 读到结束标记/EOF 或任一异常信号 |
| 终态 | `succeeded` / `failed` / `cancelled` | 最终事务提交 | 终态不可迁移 |

建议合法迁移：`accepted → running → {succeeded, failed, cancelled}`；`accepted → {failed, cancelled}`（首包前失败/取消）。终态不接受普通更新覆盖。非法迁移（例如 `succeeded → failed`、`accepted → succeeded`）必须拒绝。

**术语澄清：** 当前代码中 `200 + SSE 头` 在读取上游任何 SSE 数据块之前就发出（`chat.go:216-220`）。因此下文将“首包失败”定义为**尚未向客户端发送 200 时上游建连/响应头失败**；“首包后”指 200 已发出后的 SSE 读取与转发阶段。TTFT 应基于首个实际内容块，而非仅 200 响应头（见 §5.2）。

### 2.2 观测信号与分类优先级（建议）

流式循环退出的原因可能同时出现（例如客户端断开同时导致写失败和上游 `context.Canceled`）。建议在**单个最终化入口**按固定优先级裁决，并在进入数据库前固化结果：

1. `r.Context().Err() == context.Canceled` → **客户端取消**（`client_cancelled`）。Go `net/http` 在客户端断开时通常同时使 `r.Context()` 取消并使 `w.Write` 返回错误，优先识别客户端意图。
2. `w.Write` 或 `flusher.Flush` 返回非 nil 且 `r.Context()` 未取消 → **下游写失败**（`downstream_write_error`）。
3. `reader.ReadString` 返回 `io.EOF`（或按确认的 SSE 结束规则读到 `[DONE]` 且无其他错误）→ **正常完成**。
4. `reader.ReadString` 返回 `context.Canceled` / `context.DeadlineExceeded` 且系上游侧超时或取消 → **上游读取超时/取消**（`upstream_timeout` / `upstream_read_error`）。
5. `reader.ReadString` 返回其他非 EOF 错误（含 `io.ErrUnexpectedEOF`、连接重置、未按预期结束）→ **上游断开或读取失败**（`upstream_disconnect` / `upstream_read_error`）。

裁决必须基于保存下来的 `readErr`、`writeErr`、`ctxErr` 三个变量，不再像 `chat.go:229-254` 那样在循环内直接丢弃。服务端主动超时、限流或进程退出属于“网关主动关闭”，当前 M1 未实现对应超时与收敛，列为后续能力。

### 2.3 场景迁移矩阵（建议）

| 场景 | 触发条件 | 请求终态 | `error_type` | HTTP 客户端可见语义 | Usage 处理 |
|---|---|---|---|---|---|
| **正常完成** | 读到 `[DONE]` 或干净 EOF，且无写失败/取消 | `succeeded`（兼容列 `success`） | NULL | 200 已发，SSE 原样完成 | `NormalizeUsage(usageJSON)`：有合法 usage → `actual`；无 → `unknown`；非法 → `invalid` |
| **客户端取消（首包前）** | 200 未发送时 `r.Context()` 已取消 | `cancelled`（兼容列见 §6） | `client_cancelled` | 无响应（客户端已断开） | `unknown`（`{}`），不得伪造零值 |
| **客户端取消（首包后，Usage 前）** | 200 已发，读/写循环中 `r.Context().Err()==Canceled` | `cancelled` | `client_cancelled` | 连接关闭；取消上游请求 | 未收到 → `unknown` |
| **客户端取消（Usage 后）** | 已截获合法 usage 后取消 | `cancelled` | `client_cancelled` | 连接关闭；取消上游请求 | 已确认实际 Usage 保留为 `actual`（D-06） |
| **上游断开** | 200 已发，读取遇到 `io.ErrUnexpectedEOF`/连接重置/缺结束标记 | `failed`（兼容列 `error`） | `upstream_disconnect` | 200 已发不可改；**不得伪造 `[DONE]`**；是否追加错误事件待确认 | 已收到合法 usage 保留 `actual`；否则 `unknown` |
| **首包失败** | 200 未发送，`ChatCompletionsStream` 返回错误（建连失败、响应头超时、上游 4xx/5xx） | `failed`（`error`） | `upstream_transport_error` / `upstream_timeout` / `upstream_http_error`（需 Provider 契约暴露状态码） | 502（写库失败时可为 500） | `unknown`（`{}`），不写虚假 `actual` |
| **读取失败** | 200 已发，`ReadString` 返回非 EOF 的读取/超时错误 | `failed`（`error`） | `upstream_read_error` / `upstream_timeout` | 同“上游断开”，不可改状态码 | 已收到合法 usage 保留 `actual`；否则 `unknown` |
| **下游写失败** | 200 已发，`w.Write`/`Flush` 失败且非客户端取消 | `failed`（`error`） | `downstream_write_error` | 连接不可写 | 已收到合法 usage 保留 `actual`；否则 `unknown` |
| **Usage 缺失** | 流正常结束但无 `usage` 块或为 `null`/`{}` | 由流结果单独决定 | 由流结果单独决定 | 不变 | `usage_source='unknown'`，`usage_details='{}'` |
| **Usage 非法** | 收到 usage，但 JSON 非法或 Token 为负数/浮点/字符串/超 `int64` | 由流结果单独决定 | 由流结果单独决定 | 不变 | `usage_source='invalid'`，保留原始 JSON 或 `raw_payload` |
| **Usage 部分** | 仅有 `prompt_tokens` 或 `completion_tokens` 之一且合法 | 由流结果单独决定 | 由流结果单独决定 | 不变 | `usage_source='actual'`，完整性为 `partial`（记录方式见 §5.1） |

**竞争与幂等：** 终态一旦由最终事务提交，同一 `(request_id, attempt_id)` 的后续/迟到事件只写诊断日志或指标，不改变已提交状态；相同事实重复最终化幂等返回 `nil`，不同事实返回 `ErrFactConflict`。M1 不实现自动重试与 Failover（`ADR-0006`），流式输出开始后严禁切换 Provider。

---

## 3. 请求日志与 Usage 的事务边界和幂等方案

### 3.1 事务边界（建议）

沿用已批准的 `D-02` 方案 A（同库本地事务，不引入 Outbox）与 `modules/facts/service.go` 的实现模式：

1. **事务外完成全部流式 I/O**：读上游、转发客户端、分类错误函数、归一化 Usage；**事务不跨越整个流式周期**。
2. **流结束后一次性最终化**：在脱离客户端取消的有界上下文中开启单个事务（`request_logs → usage_events` 固定锁顺序）：
   - `INSERT INTO request_logs(...) ON CONFLICT (request_id) DO NOTHING`；
   - `SELECT ... FROM request_logs WHERE request_id=$1 FOR UPDATE`，逐字段比较 attempt、身份、模型、终态、HTTP 状态、延迟、错误分类；不一致返回 `ErrFactConflict`；
   - `INSERT INTO usage_events(...) ON CONFLICT (request_id, attempt_id, event_type) DO NOTHING`；
   - `SELECT ... FROM usage_events WHERE request_id=$1 AND attempt_id=$2 AND event_type='llm_call' FOR UPDATE`，比较 `usage_details = $3::jsonb`、`usage_source`、身份、`resource_id` 与 `status`；不一致返回 `ErrFactConflict`；
   - `COMMIT`；任何步骤失败回滚整笔事务。

现有 `contractfacts.Service` 仅有 `FinalizeNonStream`。流式复用该事务与校验语义需要**契约变更申请**（例如扩展 `FinalizeStream` 或统一 `Finalize` 并增加流式元数据；由契约窗口唯一写入，本窗口不修改）。

### 3.2 幂等方案

| 要素 | 方案 |
|---|---|
| 业务标识 | `request_id`（UUID）与 `attempt_id`（UUID）在准入时生成一次（`chat.go:59-69`），最终化与重复最终化不得重新生成 |
| 请求幂等键 | `request_logs.request_id` 主键（`001_init.sql:25`） |
| 用量幂等键 | `(request_id, attempt_id, event_type='llm_call')`，由 `004_usage_idempotency.sql` 唯一索引保证 |
| 重复处理 | 同一事实重复最终化 → 幂等成功；任何事实字段不同 → `ErrFactConflict`，不覆盖 |
| 事件 ID | `event_id` 仅在真正插入新行时由 `gen_random_uuid()` 生成；冲突路径不产生新行 |
| 不变量保护 | 数据库唯一约束 + 单事务 + 行锁 + 条件化冲突判断，不依赖进程内 Mutex 或内存标记 |
| 客户端 Idempotency-Key | 延后（`ADR-0006`），本设计不引入 |

### 3.3 数据库不可用与提交结果不确定

- **首包前（200 未发送）**：最终化失败必须显式返回错误（事务与事实写入失败时返回 500，不返回 502 伪造上游错误）；此时 HTTP 状态仍可安全更改。
- **首包后（200 已发送）**：不得再改 HTTP 状态码；最终化失败必须记录结构化错误日志（含 `request_id`、错误分类、不含敏感体）并递增事实持久化失败指标，触发告警；不得静默忽略。
- **提交结果不确定**：不得假定事务未提交或盲目重放上游；由同一 `request_id`/`attempt_id` 的幂等最终化与查询确认。是否执行有限次重试（仅死锁/序列化失败/短暂连接错误、统一 10 秒预算）以及持续失败时是否 fail-stop 交由启动收敛处理，属于**待批准项**，不自行写入实现规则（D-12 已确认 M1 不实施 fail-stop，见 §13）。
- 当前 `partial-facts-scope.md` §2 已明确“事务自动重试、提交结果不确定查询确认、进程 fail-stop 延后”，因此上述为后续建议而非既有能力。

---

## 4. 10 秒脱离取消上下文是否适用，及流式开始后的落库策略

### 4.1 适用性结论：适用，且必须替换当前无界后台上下文

- 非流式已实现 `facts.FinalizeTimeout = 10 * time.Second` 与 `context.WithTimeout(context.WithoutCancel(parent), FinalizeTimeout)`（`modules/facts/api.go:26,69-71`），流式应保持一致。
- `failure-modes.md` §4 明确“写库上下文必须有超时，不能无限期使用后台上下文”；`r2-simplified-review.md` v4 阻塞 1 明确“最终事务必须使用脱离客户端取消的有界上下文，取消原因在进入数据库前固化”。
- 当前 `chat.go:258` 使用 `context.Background()`，既无超时也未脱离语义约束（无界），必须改为有界脱离上下文；且**取消原因必须在进入数据库前固化为 `status`/`error_type` 及 Usage 分类**，不能在事务执行中依赖客户端 `ctx.Err()` 的动态变化。
- 注意 10 秒是单次最终化的总预算上限，不是提交成功保证；事务内语句与锁等待均受该上下文约束，超时返回错误后按 §3.3 处理，不得吞掉。

### 4.2 流式开始后的落库策略（建议）

| 时点 | 落库策略 | 失败处理 |
|---|---|---|
| 首包前（200 未发送） | 与最终化同事务写请求结果与 Usage；事务成功后再写响应 | 返回 500（或按确认的 502 错误策略），日志与指标记录 |
| 200/SSE 头已发送 | 流结束后**一次性**最终化：同事务写请求终态 + 一条 Usage 事实，使用 10 秒脱离上下文 | 不改已发 HTTP 状态码；不发送伪造 `[DONE]`；记录日志、指标与告警 |
| 取消发生时 | 上游使用 `r.Context()` 已自动取消；最终化用脱离上下文写 `cancelled` 与已确认 Usage | 同“流式开始后失败处理” |
| 流式进行中 | **建议第一阶段不中途落库**：当前单表无 `accepted/running` 与 observation 模型，完整 R2 设计仍 `Blocked by Review v4` | 进程在流结束前崩溃会导致该请求事实缺失，须作为残余风险披露并由负责人决定是否接受 |

采用“结束时一次性最终化”的原因：满足 I2（请求与 Usage 同事务）、I3（终态幂等）、I7（脱离取消的有界上下文），且不引入未批准的新表、观察状态机或 Outbox 基础设施；已收到的实际 Usage 在取消/断开/读取失败时均通过同一最终化路径保存，不会因取消而丢失。

---

## 5. 部分 Usage、TTFT、error_type、usage_status 的记录规则

### 5.1 部分 Usage 与 Usage 状态（建议）

- 复用并扩展 `facts.NormalizeUsage` 的分类语义（`modules/facts/usage.go:18-51`）：
  - 缺失、`null`、空对象 `{}` → `usage_source='unknown'`，`usage_details='{}'`；
  - 非法 JSON → `usage_source='invalid'`，`usage_details={"raw_payload": "<原文>"}`；
  - 合法 JSON 但 `prompt_tokens`/`completion_tokens` 为负数、浮点、字符串、非整数或超出 `int64` → `usage_source='invalid'`，保留原始 JSON；
  - 至少一个合法非负 `int64` Token 字段 → `usage_source='actual'`，原始 JSON 规范化保留。
- **完整性分级（建议）**：`complete` = 输入与输出均已知；`partial` = 至少一个已识别 Token 已知；`unknown` = `unknown`/`invalid` 且无可识别 Token。缺失字段保持 `null`/不存在，**不得补零**；`total_tokens` 仅在输入与输出均已知时派生，不得从 partial 推导。
- **多条 usage 块优先级（待确认）**：当前 `chat.go:246-249` 以最后一个非空 `usage` 覆盖前序值。可选规则 A：保持“最后一个非空块”；规则 B：按完整度优先（`complete > partial > invalid`），同完整度取最新；规则 C：任何后续 `invalid` 覆盖为 `invalid`。本设计不擅自选定，建议至少明确“不得静默丢弃已确认的实际 Usage”，并配套测试。
- **estimated**：`ADR-0005` 列出 `estimated` 状态，但 M1 无经确认的估算规则，建议**不生成 `estimated`**，也不以估算值填补缺失 Token。
- **Usage 状态与请求状态正交**：请求 `cancelled`/`failed` 时，若已截获合法 usage 仍记 `actual`；无则 `unknown`；非法则 `invalid`。

### 5.2 TTFT（建议，是否落库待确认）

- 定义建议：`ttft_ms = 首个实际内容 SSE 数据块的转发时刻 - 请求开始时刻`（`start` 见 `chat.go:30`）。仅发送 200/SSE 头或仅含 `role` 空增量、`[DONE]`、纯 usage 块不计作首内容；具体判定（首个非空 `choices[].delta.content` vs 首个非 usage 的 `data:` 块）需负责人确认。
- 当前 `request_logs` 无 `ttft_ms` 列。记录选项见 §6（新增列 vs 仅指标 vs 不记录）。在选定前，代码不得私自写入非约定字段或把 TTFT 混入 `usage_details`。

### 5.3 error_type（建议）

用于区分终态原因的诊断分类，与请求终态（`status`）正交；建议值域：

| `error_type` | 含义 | 对应场景 |
|---|---|---|
| `upstream_http_error` | 上游返回 HTTP 4xx/5xx | 首包失败（需 Provider 契约暴露状态码） |
| `upstream_transport_error` | 上游建连/传输失败 | 首包失败 |
| `upstream_timeout` | 上游响应头或读取超时 | 首包失败、读取失败 |
| `upstream_disconnect` | 上游流中途非预期结束/连接重置 | 上游断开 |
| `upstream_read_error` | 其他 SSE 读取/解析错误 | 读取失败 |
| `client_cancelled` | 客户端主动取消 | 首包前/后取消 |
| `downstream_write_error` | 写客户端或 Flush 失败 | 下游写失败 |

- 当前非流式使用 `error_code='upstream_error'`（`chat.go:97`），流式首包失败若沿用 `error_code` 将丢失细分类型。建议将细分分类写入 `error_type`（若新增列）或约定 `error_code` 的枚举扩展（若不新增列），由负责人统一口径。
- 事实持久化失败是网关内部诊断，不应覆盖请求终态；应走独立指标/日志与告警（见 §3.3）。

### 5.4 usage_status 与现有字段语义（建议）

- `usage_events.usage_source` 已承载 `actual`/`unknown`/`invalid`，建议继续作为 Usage 质量状态；`usage_events.status` 当前恒为 `success`，建议明确其只表达“事实行写入成功”或停止将其解读为请求成功，避免与 `request_logs.status` 混淆。
- 若负责人选择新增 `usage_status` 列（§6 方案 2），应明确其与 `usage_source` 的映射/去重关系，避免同一事实出现两套冲突状态。
- Admin 聚合（`modules/adminapi/postgres.go:69-88`）继续只合计 `event_type='llm_call' AND usage_source='actual'`，使用 `safeTokenNumber` 并做 `int64` 饱和；`partial` 与 `invalid` 不得导致 500。取消是否计入 `success_rate` 分母属于待确认口径。

---

## 6. 与现有 `request_logs` / `usage_events` 的兼容方案及是否需要新迁移

### 6.1 现有结构约束基线

- `request_logs`：`request_id UUID PRIMARY KEY`；`status TEXT NOT NULL`、`http_status INT`、`latency_ms INT`、`error_code TEXT`，无 CHECK、无外键、无 `stream`/`ttft_ms`/`error_type`/`usage_status`。
- `usage_events`：`event_id UUID PRIMARY KEY`；`usage_details JSONB NOT NULL DEFAULT '{}'`、`usage_source TEXT NOT NULL`、`status TEXT NOT NULL`；`004` 新增唯一索引 `(request_id, attempt_id, event_type)`。
- `001`～`004` 不修改；`004` 使用普通 `CREATE UNIQUE INDEX`，若历史存在重复键则迁移失败，不得自动删除或合并（`partial-facts-scope.md` §4）。生产迁移预检与维护窗口演练**仍未执行**。

### 6.2 候选兼容方案（由负责人选择）

| 方案 | 结构变化 | 状态表达 | 优点 | 限制 |
|---|---|---|---|---|
| **方案 1：零迁移兼容（沿用现有列）** | 不新增迁移；仅改流式事实写入路径，复用 `contractfacts.Service` 事务与 `004` 唯一索引 | `request_logs.status` 仍用 `success`/`error`；`error_code` 承载 `client_cancelled`/`upstream_disconnect` 等分类；`usage_events.usage_source` 用 `actual`/`unknown`/`invalid`，`status='success'` | 零迁移、零历史数据影响、可与非流式事实共用事务与幂等；最快降低 P0 风险 | Admin 无法独立识别 `cancelled` 与 `error`；无 `ttft_ms` 列；`error_type` 与 `error_code` 混用；与 `D-06`/`state-machines.md` 建议的独立 `cancelled` 终态不完全一致 |
| **方案 2：轻量扩展迁移 005（Expand）** | 仅新增迁移（由独立迁移窗口编号与审核）：`request_logs` 增加 `stream BOOLEAN`、`ttft_ms INT`、`error_type TEXT`、`usage_status TEXT` 等必要列；按需增加 `status`/`usage_source`/`error_type` CHECK；不改主键、不删旧列、不回填或伪造历史值 | 请求终态可表达 `succeeded`/`failed`/`cancelled` 或将 `cancelled` 保留在兼容列由 Admin 识别；Usage 质量状态独立 | 与 `D-02`、`D-06`、`ADR-0005` 及验收第 7 项对齐；Admin 可展示 TTFT、错误分类、取消率 | 需维护窗口、备份、历史数据 CHECK 预检、失败回滚/前向修复方案；按 R2 与第十九章执行；历史行新列为 NULL 并显示“未知”，不推断历史流式标记 |
| **方案 3：完整 R2 新表模型** | `requests`/`request_attempts`/`usage_observations`/`usage_facts`/`usage_current` 等 | 完整 request/attempt 分层与观察确认 | 长期目标 | `r2-design-simplified.md` 当前 `Blocked by Review v4`，**不得作为本阶段实施依据** |

### 6.3 结论与迁移判断

- **是否需要新迁移取决于负责人选择的方案**：选择方案 1 则**不需要新迁移**；选择方案 2 则**需要新迁移 005**，且 001～004 不修改、历史数据不回填、单选一列/CHECK 前必须完成历史值预检。
- 无论哪种方案，**004 唯一索引是流式幂等的前提**，其生产预检、备份与维护窗口演练仍为上线前置条件。
- **契约变更申请（非本窗口实施）**：
  1. `contracts/facts.Service` 需扩展流式最终化入口或泛化 `Finalize` 以承载流式元数据（如 `ttft_ms`、`error_type`、`usage_status`、流标记）；标准 Mock 与契约测试需同步更新。
  2. `provider.Provider.ChatCompletionsStream` 若需精确区分 `upstream_http_error` 或统计首块时间，需暴露上游 HTTP 状态码与响应头/首块时间；当前只返回 `io.ReadCloser`，无法在流式路径内分类上游 4xx/5xx。
  3. 若方案 2 新增列，`adminapi` 只读读模型与 Admin HTTP Schema 需按已批准只读例外扩展查询（仍禁止写入事实表）。

---

## 7. 测试矩阵（计划，全部未执行）

本设计窗口**未运行任何测试**；下表为实施阶段必须补齐的验收矩阵。执行时需如实记录命令、环境、退出码、通过/失败/跳过/未执行原因（见 `docs/m1/test-plan.md` §9）。

| 层级 | 用例组 | 关键场景 | 预期断言 |
|---|---|---|---|
| **单元测试** | SSE 解析 | 单行 `data:`、多行 `data:`、末尾无换行、`[DONE]`、空行、注释行、非 JSON `data:` | 结束事件不丢失，Usage 提取符合确认的优先级规则，不误判 EOF |
| **单元测试** | 错误分类与优先级 | `ctxErr`、`writeErr`、`readErr`、`io.EOF`、`io.ErrUnexpectedEOF`、超时组合 | 输出唯一确定的终态与 `error_type`；取消优先于写失败，写失败优先于读错误 |
| **单元测试** | Usage 归一化 | 缺失、`null`、`{}`、合法整数、仅单边 Token、负数、浮点、字符串数字、`int64` 溢出、非法 JSON | `actual`/`unknown`/`invalid` 分类正确，原文保留，不补零、不伪造 total |
| **单元测试** | 状态迁移 | 所有合法迁移与非法迁移（终态覆盖、`accepted→succeeded` 等） | 非法迁移被拒绝 |
| **契约测试** | `contracts/facts` | 流式最终化契约与 `MockService`、非流式契约一致性 | 提供方与调用方行为一致；`ErrFactConflict` 可被 `errors.Is` 识别 |
| **契约测试** | `provider` / `httpapi` | 流接口错误与状态码语义；`httpapi` 仅依赖契约 | 不依赖模块内部实现；首包失败分类可验证 |
| **HTTP/Handler** | 流式终态 | 首包失败、正常完成、 Usage 前/后取消、上游断开、写客户端失败 | HTTP 状态码语义正确（首包前 502/500；首包后 200 不回退）；不伪造 `[DONE]`；事实写入恰一次 |
| **真实 PostgreSQL** | 事务与约束 | 注入 `usage_events` 插入失败触发器；重复最终化；冲突事实；004 唯一索引拒绝重复；锁顺序 | 回滚后 `request_logs=0, usage_events=0`；相同事实幂等，冲突返回 `ErrFactConflict`；唯一约束实际建立并生效 |
| **真实 PostgreSQL** | Admin 聚合 | `partial`/`invalid`/`unknown`/`actual` 混合与超大 Token 求和 | `GET /admin/overview` 不 500，非法 Token 不入合计，求和饱和到 `MaxInt64`；状态口径符合确认结果 |
| **真实 PostgreSQL** | 迁移（如方案 2） | 空库顺序执行 001～005、重复执行、CHECK 违例、历史数据预检 | 迁移可重复、约束生效、历史行不被改写或伪造 |
| **并发测试** | 竞争最终化 | 多 goroutine 对同一 `(request_id, attempt_id)` 以相同/不同事实最终化 | 相同事实仅一笔记录；不同事实仅一个成功、其余 `ErrFactConflict`；无非法终态 |
| **并发测试** | 取消与成功竞争 | 客户端取消与正常 EOF/Usage 到达竞争 | 终态与 Usage 状态组合合法（如 `cancelled + actual`、`succeeded + unknown`），不出现 `succeeded` 掩盖取消 |
| **故障注入** | 上游故障 | 响应头超时、4xx/5xx、流中连接重置、空 EOF、读取超时 | 不记 `success`；已收到 Usage 保留；错误分类正确 |
| **故障注入** | 下游/客户端 | 首包前、首包后、Usage 前、Usage 后取消；写客户端失败 | 上游请求被取消；终态不为 `success`；10 秒脱离上下文事务仍可完成 |
| **故障注入** | 数据库故障 | 最终化期间数据库不可用、事务中断、提交结果不确定 | 不静默吞错；首包前返回 500；首包后记录日志与失败指标；幂等重放不产生重复事实 |
| **故障注入** | 进程退出 | 流式中途收到退出信号并重启 | 已提交事实不丢失不重复；未完成请求按确认的收敛策略处理（未批准前仅记录残余风险） |

建议验证命令（实施阶段执行，非本窗口已执行）：

```sh
go -C gateway test -count=1 ./...
go -C gateway vet ./...
TEST_DATABASE_URL='postgres://user:password@host:5432/database?sslmode=disable' \
  go -C gateway test -v ./internal/modules/facts
```

---

## 8. 分阶段实施建议与必须人工批准的风险点

### 8.1 分阶段实施建议

| 阶段 | 范围 | 前置条件与验证 |
|---|---|---|
| **P0：回归固定（R1/R2 准备）** | 为现有流式行为补回归测试，固定当前 HTTP 契约与 SSE 现状；不改事实模型与 Schema | `decisions.md` §2 允许；先补测试再改实现 |
| **P1：流式事实闭环（R2，方案 1 或方案 2 由负责人选定）** | 流式错误分类与优先级、`10s` 脱离取消上下文事务最终化、复用 `facts.NormalizeUsage`、幂等与 `ErrFactConflict`、首包失败写日志、指标与 Admin 口径修正；不引入新基础设施、不改 D-05/D-07/D-08 | 契约变更申请获批；真实 PostgreSQL、并发与故障注入测试；不同模型独立交叉审核；人工批准；检查 Git Diff 与数据库约束实际建立 |
| **P2：可观测字段与 Admin 展示（如选方案 2）** | 迁移 005、TTFT、`error_type`、`cancelled` 终态与只读读模型扩展 | 独立迁移窗口编号与审核；备份、历史数据预检、维护窗口演练；R2 人工批准 |
| **P3：明确延后，不在本设计授权内** | 完整 R2 分表/观察确认/对账（Blocked by Review v4）、启动收敛与 fail-stop、生产迁移预检与演练、多 Provider 路由、限流（D-07）、管理端鉴权（D-08）、演示凭据策略（D-05） | 均需单独决策、设计、审核与审批；不得借本设计顺带实施 |

### 8.2 必须人工批准的风险点

1. **Schema 与迁移决策**：方案 1（零迁移）或方案 2（新增 005 及 CHECK 约束）；若选方案 2，批准列定义、历史 NULL 语义、回滚/前向修复方案与维护窗口；004 生产预检与锁影响仍未验证。
2. **状态与 Admin 口径**：是否将 `cancelled` 作为独立终态；取消是否计入 `success_rate` 分母；`error_type` 与 `error_code` 的关系。
3. **客户端可见语义**：上游断开/读取失败后仅关闭连接，还是追加明确的 SSE 错误事件（不得伪造 `[DONE]`）；追加错误事件是否破坏 OpenAI 兼容客户端契约。
4. **Usage 与 TTFT 规则**：多条 usage 块优先级；partial 完整性的记录位置；TTFT 起止定义与落库位置；是否确认不生成 `estimated`。
5. **最终化失败处理**：10 秒预算内是否允许有限次安全重试；首包后持久化失败是仅告警还是 fail-stop 并由启动收敛处理；恢复流程与责任边界。
6. **公共契约变更**：`contracts/facts.Service` 与 `provider.Provider` 的扩展申请须经契约窗口与负责人批准，本窗口不修改契约。
7. **敏感信息整改**：`provider/tokenhub.go:47` 打印完整请求体、`chat.go:211` 回显上游错误正文，是否在本阶段一并脱敏（涉及安全与审计，需授权范围）。
8. **未确认决策边界**：D-05（演示凭据）、D-07（Redis 范围）、D-08（管理端登录）仍待确认；本设计不触碰鉴权、限流或演示凭据，不得据此推定任何选择。
9. **合并与上线门禁**：R2 独立交叉审核、真实 PostgreSQL 约束验证、并发与故障注入测试、迁移预检与演练未完成前不得标记 M1 验收通过或上线。

### 8.3 待项目负责人选择的问题

1. 选择 **方案 1（沿用现有列、零迁移）** 还是 **方案 2（新增轻量迁移 005）**？是否需要 `cancelled` 独立终态、`ttft_ms` 与 `error_type` 列？
2. `cancelled` 是否计入 Admin `success_rate` 分母？`usage_events.status` 与 `usage_source` 的语义如何统一？
3. 多条 usage 块采用“最后一个非空块”还是“完整度优先（complete > partial > invalid）+ 最新”？
4. 流式上游断开/读取失败后，客户端侧只关闭连接，还是发送明确的 SSE 错误事件？
5. TTFT 以“首个非空 `choices[].delta.content`”还是“首个非 usage 的 `data:` 块”为准？是否需要落库？
6. 200 已发送后最终化持续失败时，采用“记录指标与告警并继续”还是“fail-stop 等待启动收敛”？是否允许统一 10 秒预算内的有限次安全重试？
7. 是否批准向契约窗口提交 `contractfacts.Service`（流式最终化）与 `provider.Provider`（上游状态码/首块时间）的变更申请？
8. 是否将 `tokenhub.go` 请求体日志脱敏与上游错误正文回显整改纳入本阶段授权范围？

---

## 9. 本窗口验证状态

- 本窗口仅做设计，未修改 Go 代码、公共契约、迁移或历史数据；未运行单元、契约、PostgreSQL、并发或故障注入测试。
- 目标文件：`docs/m1/streaming-facts-design.md`（新建 R0 文档，内容涉及 R2 设计结论，需按 R2 流程审批后实施）。

## 10. 项目负责人确认决策（2026-12-22）

以下选择已确认，作为第一阶段实施边界：

1. **Schema：** 采用方案 1，零迁移。暂不新增 `stream`、`ttft_ms`、`error_type`、`usage_status` 列；分析字段留待后续 005。
2. **取消与 Admin 口径：** `request_logs.status='error'`，`error_code='client_cancelled'`；取消计入 `success_rate` 分母但不计成功。`usage_events.status='success'` 仅表示事实行写入成功，不表示请求成功。
3. **SSE 中断：** 上游断开或读取失败后仅关闭连接，不新增 SSE 错误事件，不伪造 `[DONE]`，不改变已发送的 200。
4. **Usage 优先级：** 多个 Usage 块按完整度优先 `complete > partial > unknown`，同级别取最新；没有任何有效值时保留最后一个 `invalid`。不得补零或生成 `estimated`。
5. **契约：** 仅批准 `contracts/facts.Service` 增加 `FinalizeStream(ctx, Request, Result) error`；`Result` 暂复用现有字段。Provider 状态码、首块时间、TTFT 契约延后。
6. **最终化失败：** 使用 10 秒脱离取消上下文；失败只记录结构化日志、指标和告警，不自动重试、不 fail-stop。首包前返回 500，首包后不改 HTTP 状态。
7. **流式错误 Usage：** 流式取消或上游断开后，已收到且通过归一化的合法 Usage 保留为 `actual`；请求终态仍为 `error`。非流式错误保持 `Status=error ⇒ Usage.Source=unknown` 的既有不变量。
8. **TTFT：** 第一阶段不落库；如后续仅做指标，以首个非空 `choices[].delta.content` 为准。
9. **敏感信息：** 请求体日志脱敏与上游错误正文回显整改不在本次流式事实授权内，另行安排。

第一阶段实施仍需 R2 独立交叉审核、真实 PostgreSQL、并发与故障注入测试；未满足前不得上线。

---

## 11. 集成实施状态（2026-12-22，集成窗口）

本节由集成窗口记录第 10 节决策在第一阶段的实现落地状态，**不修改第 10 节已确认决策**。

### 11.1 已实现

- **Provider 装配**：`main.go` 改用 `internal/modules/provider` 构造 `TokenHub`，注入的 `httpapi.Deps.Provider` 与 `Deps.FactsService` 均为公共契约类型；旧 `internal/provider/provider.go`、`tokenhub.go`、`tokenhub_test.go` 已在确认无引用后删除。
- **首包前失败/取消**：`handleStream` 在调用 `ChatCompletionsStream` 前检查 `r.Context()`；调用期间客户端取消且上游返回错误时，重新检查上下文并落 `error`+`client_cancelled`（不再误记为 `upstream_transport_error`），客户端已断开不再写响应。上游返回流后、发送 200/SSE 头前再次检查 `r.Context()`；若 Provider 忽略 ctx 仍返回流且客户端已取消，则落 `error`+`client_cancelled`+`unknown`、不发送 200、不重试上游。首包前 `client_cancelled` 未发送响应，`request_logs.http_status` 记为 0（不再是 502）。非取消的首包前失败用 `FactsService.NormalizeUsage(nil)` 与 `FinalizeStream` 落 `status=error`、`error_code=upstream_transport_error`、HTTP 502 的请求与 Usage 事实；此路径最终化失败返回 500。
- **200 后流式循环**：保存 `readErr`/`writeErr`/`ctxErr`，按 `ctx 取消 > 写失败 > 正常 EOF/[DONE] > 读错误` 单一入口分类，经 `FinalizeStream` 一次性落库：取消 `error`+`client_cancelled`，写失败 `error`+`downstream_write_error`，断连 `error`+`upstream_disconnect`，读超时/取消 `error`+`upstream_timeout`/`upstream_read_error`，正常完成 `success`。先解析当前行 Usage 再 `w.Write`，写失败行上的合法 Usage 仍保留 `actual`；读错误分类统一用 `errors.Is`，避免包装错误误分类。
- **Usage 归并**：逐 `data:` 块调用 `FactsService.NormalizeUsage`，按 `complete > partial > unknown > invalid` 且同级别取最新归并；无有效值时保留最后 `invalid`；无 usage 块时落 `unknown`。不补零、不生成 `estimated`。
- **不变量**：不伪造 `[DONE]`、不新增 SSE 错误事件、200 后不改状态码/不切 Provider；SSE 正文原样转发。
- **最终化失败**：首包后仅记录结构化日志（含 `request_id`/`attempt_id`/`phase`，不含敏感体）、递增 `gateway_fact_persistence_failures_total`，不重试、不 fail-stop；首包前返回 500。首包前最终化失败也递增 `gateway_requests_total{status=error}` 与 `RequestDuration`，保持 500、不重试。
- **指标**：`RequestsTotal` 用最终 `status` 标签（取消/失败计入分母但不计成功）；`TokensTotal` 用 `usage.PromptTokens`/`CompletionTokens`（`int64`，仅 `source=actual`）替代原 `float64` 解析。

### 11.2 测试与验收状态

- **主控窗口已执行并通过**：`go -C gateway test ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`，以及真实 PostgreSQL 测试复验。
- **本集成窗口定向验证**：`go -C gateway test -count=1 ./internal/httpapi/...` PASS；`go -C gateway vet ./internal/httpapi/...` PASS。
- 流式单元/HTTP 测试（当前代码中的实际名称）：`gateway/internal/modules/inference/service_test.go` 的 `TestStreamSuccess`、`TestStreamPreFirstChunkCancellation`、`TestStreamCancelDuringProviderCall`、`TestStreamCancelAfterProviderReturnsStream`、`TestStreamPreFirstChunkUpstreamError`、`TestStreamPreFirstChunkFinalizationFailure`、`TestStreamClientCancellationRetainsActualUsage`、`TestStreamWriteFailureRetainsUsage`、`TestStreamReadError`、`TestStreamUsageChunkPriority`、`TestStreamFinalizationFailureAfterHeaders`、`TestStreamTerminalErrorWithFinalizationFailureAfterHeaders`、`TestStreamPreFirstChunkOutcomeFacts`，`gateway/internal/httpapi/stream_test.go` 的 `TestStreamSuccessForwardsVerbatim`、`TestStreamPreFirstChunkErrorMapping`、`TestStreamAfterStartNeverWritesHTTPErrorStatus`，以及 `gateway/cmd/gateway/streaming_facts_regression_test.go` 的 `TestStreamingFactsHTTPRegressionPostgres`（HTTP 级流式事实回归）。原 `TestStreamFacts*` 为重构前历史命名，现已不存在。
- 主控已执行并通过：`modules/facts/postgres_test.go` 的 4 个 `FinalizeStream` 并发/回滚/竞争用例与 HTTP 级流式事实回归，见 `docs/m1/test-plan.md` §32。进程退出收敛已由 D-12 决定 M1 披露接受、不实施 fail-stop（见 §13）；方案 1 与 `contracts/facts.Service` 的 `FinalizeStream` 扩展已于 2026-12-24 经 D-11 复核确认（见 §12）。仍未执行/未批准：004 生产迁移窗口、R2 独立审核与人工批准。

### 11.3 残留风险与未解决事项

- 流式 SSE 仍按单行 `data:` 解析，多行 `data:`、末尾无换行、非 JSON `data:` 的边界行为未扩展；属设计 G7 遗留，未在本次第一阶段授权内变更。
- 客户端取消时 `http.Flusher.Flush()` 无错误返回值，无法独立捕获 flush 失败；写失败以 `w.Write` 返回为准。
- 非取消的首包前失败 `error_code` 为 `upstream_transport_error`；调用期间取消为 `client_cancelled`。Provider 未暴露上游状态码，`upstream_http_error`/`upstream_timeout` 细分延后（第 10 节第 5 项）。
- 并发与故障注入测试、004 唯一索引生产预检与演练、R2 独立交叉审核和人工批准仍由主控统一验收；未满足前不得上线。

## 12. 2026-12-24 方案 1/2 决策复核与文档对齐（D-11）

- 负责人复核确认：M1 继续采用 **方案 1（零迁移）**，与 §10 已批准边界一致；取消口径沿用 §10 第 2 项——`request_logs.status='error'`、`error_code='client_cancelled'`，计入 `success_rate` 分母但不计成功；`usage_events.usage_source` 保持 `actual`/`unknown`/`invalid`，已确认合法 Usage 在取消后仍保留。
- **方案 2（新增迁移 005）明确延后到 M2/M3** 计量计费阶段，本轮不创建 005、不新增 `stream`/`ttft_ms`/`error_type`/`usage_status` 列、不增加 CHECK 约束、不改主键与历史数据。
- 已知差距（不得描述为已实现）：`docs/m1/adr/0005-cancellation-usage-semantics.md`（D-06）要求的独立 `cancelled` 终态与路线图 §4.2 G 要求的 `error_type`/`first_token_latency`/`stream`/`usage_status` 观测字段，在 M1 以 `request_logs.error_code` 与 `usage_events.usage_source` 等价表达；Admin 总览当前不展示按 `error_code` 的取消率细分与 TTFT。
- 对应决策记录：`docs/m1/decisions.md` D-11。流式中途进程退出收敛/fail-stop 由 D-12 定案（见 §13）；仍需批准：004 生产迁移维护窗口、R2 独立交叉审核与人工批准。

## 13. 2026-12-24 D-12 进程退出收敛策略确认

- 负责人选择 **方案 A**：M1 明确披露并接受「流式中途进程退出丢失未最终化事实」的残余风险，不新增 Schema、不引入 fail-stop、不实现优雅关闭或启动收敛；B（零迁移有限优雅关闭 + fail-stop）与 C（完整启动收敛）延后到 M2/M3，且 C 实施前须先关闭 `r2-simplified-review.md` v4 阻塞。
- 代码现状保留 §10 第 6 项：首包后最终化失败仅记录结构化日志、指标与告警，不自动重试、不 fail-stop；`gateway/cmd/gateway/main.go` 无信号处理与优雅关闭。
- 已提交事实不丢不重（10s 脱离取消上下文事务、004 唯一索引与幂等已验证）；未最终化的在途流式请求在进程退出时可能无痕丢失，必须作为已知 P0 残余风险在上线说明中持续披露，不得据此宣称 M1 已验收通过。
- 对应决策记录：`docs/m1/decisions.md` D-12。本轮无代码、契约或 Schema 变更。
