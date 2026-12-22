# M1 基础限流设计（提案）

**状态：** D-07 与 M1 限流参数已确认，实施中；设计文档保留方案对比与未决扩展项

**风险等级：** 涉及并发控制的部分按 R2 处理；仅错误结构与指标扩展按 R1 处理（见 `docs/m1/decisions.md` 第 4 节）

**范围：** 仅 M1 推理网关 `POST /v1/chat/completions` 的入站基础限流；不修改生产代码、公共契约、数据库迁移或 Compose
**依据：** `AGENTS.md`、`docs/engineering/ENGINEERING_RULES.md`（尤其第 2、3、12、14、15、17、20、21 章）、`docs/roadmap/PROJECT_ROADMAP.md`、`docs/m1/decisions.md`（D-07）、`docs/m1/api.md`、`docs/m1/acceptance.md`、`docs/m1/test-plan.md` 及当前 `auth` / `inference` / `httpapi` 代码

> **效力说明：** 本文所有方案均为“建议/待确认”，不是已实现能力，也不是已批准决策。文中不引入任何新的已确认事实模型、错误码或基础设施依赖。

## 0. 当前代码与文档事实（设计基线）

| 事实 | 证据 | 对限流设计的影响 |
|---|---|---|
| 无 RPM 限流；`docs/m1/api.md` 明确列出“缺少限流 429 契约” | `docs/m1/README.md:47`、`docs/m1/api.md:220`、`docs/m1/acceptance.md:36,67` | 本设计为从零新增能力 |
| D-07「Redis 范围」待确认：M1 接入限流 / 暂时移除；当前建议为 M1 用于基础限流 | `docs/m1/decisions.md:19`、`docs/m1/acceptance.md:88` | **D-07 是实施前置门禁**，未确认不得引入 Redis 客户端或限流实现 |
| Compose 已含 Redis 7（含密码与健康检查），gateway 依赖 Redis 健康，但网关代码未使用 Redis | `compose.yaml:16-17,53-71`、`README.md:21,63`、`.env.example:7` | Redis 基础设施已存在但后端无配置/客户端；启用属引入新依赖，需批准 |
| 鉴权链路 `authMiddleware(chatHandler)`，将 `contractauth.KeyInfo{APIKeyID, TenantID, UserID}` 注入 `r.Context()` | `gateway/internal/httpapi/server.go:20,38-40,82-106`、`gateway/internal/contracts/auth/types.go:31-35` | 限流中间件应置于鉴权之后，可直接获得 Key/租户/用户 ID，且不需要原始 Key 或哈希 |
| `api_keys` 表无配额列，也没有独立限流策略表 | `migrations/002_api_keys.sql:1-8` | M1 没有可持久化的每 Key/每租户配额来源；限额需先以静态配置提供，动态配额属于后续阶段 |
| 请求体在 `chat_handler.go` 中整段 `io.ReadAll`，仅解析 `model`/`stream`；之后调用 `inference.Service.Complete/Stream` | `gateway/internal/httpapi/chat_handler.go:23-86` | 限流点可在读请求体之前，提前拒绝以节省资源；请求体大小限制是独立缺口，不在本设计内闭合 |
| 推理编排顺序：`LookupAlias` → facts 检查 → `resolveProvider` → `prov.ChatCompletions[Stream]` →（`sink.Start()` 提交 200/SSE）→ SSE 循环 → `FinalizeStream` → `Observer.RequestCompleted` | `gateway/internal/modules/inference/service.go:104-169,196-304`、`gateway/internal/httpapi/stream_writer.go:24-31` | 限流拒绝发生在编排之前，因此不会产生 `request_logs` / `usage_events`；200 之后不得再写 429 |
| 现有错误结构 `{"error":{"message":"...","type":"..."}}`，`httpjson.WriteError` 固定 `type="gateway_error"`；鉴权失败在 `server.go` 中直接写 `type="invalid_request_error"` | `gateway/internal/contracts/httpapi/error.go:3-10`、`gateway/internal/transport/httpjson/response.go:10-16`、`gateway/internal/httpapi/server.go:108-112` | 429 建议复用现有两层结构；扩展字段或新 `type` 需遵循契约窗口规则 |
| 当前无平台 `request_id` 响应头、无统一错误码字段 | `docs/m1/api.md:12-13` | 429 响应与日志的关联 ID 需负责人决定是否新增（涉及契约变更） |
| Prometheus 现有指标 `gateway_requests_total{model_alias,provider,status}`、`gateway_request_duration_seconds`、`gateway_tokens_total`、`gateway_fact_persistence_failures_total` | `gateway/internal/observability/metrics.go:8-44`、`observer.go:25-53` | 新增限流指标应沿用 `gateway_*` 命名与低基数标签原则 |
| 配置结构体 `config.Config` 无 Redis 地址与限流参数；`main.go` 统一装配依赖 | `gateway/internal/config/config.go:18-29`、`gateway/cmd/gateway/main.go:45-79` | 配置项与装配由集成窗口实施，本窗口仅给出参数建议 |
| 路线图要求“基础 RPM 限流”，先单维度再扩展 Key/租户/模型/Provider 多维；测试计划要求“RPM 限流返回标准 429” | `docs/roadmap/PROJECT_ROADMAP.md:272-280`、`docs/m1/test-plan.md:69` | 定义 M1 最小目标与后续演进边界 |

---

## 1. M1 最小限流目标与非目标

### 1.1 目标（建议）

1. 在 `POST /v1/chat/completions` 上具备**基础 RPM 准入控制**，超过阈值时在上游调用之前拒绝，返回标准 `429` 与 `Retry-After`。
2. 限流键来自已鉴权身份（不接触明文 API Key、Key 哈希或请求体敏感内容）。
3. 拒绝请求具备可观测性：结构化日志与 Prometheus 指标，可按维度/结果聚合，不泄露凭据。
4. 与现有鉴权、事实写入、流式 200/SSE 提交边界互不破坏；**不得在 200/SSE 已提交后写 429**。
5. 在 D-07 确认前，方案必须同时给出「单实例内存」与「Redis 多实例」两条可选路径，避免把未确认的 Redis 方案写成既定事实。

### 1.2 非目标（M1 明确不做）

- **不作配额计费或资金控制**：不读取/修改账户余额、预付费额度；计费额度与授信属于 M3/M5 职责（`ENGINEERING_RULES.md` 第 1.2.1 节）。限流是入口保护，不是计费事实。
- **不做 TPM 限流与 Token 估算**：上游 Token 用量在请求结束后才知道，且可能是 `unknown`/`invalid`（`docs/m1/api.md`、`docs/m1/adr/0002-request-usage-consistency.md`）；预估计数无法保证原子准确性。TPM 应待 M2/M3 计量与多维配额阶段。
- **不做按模型/按 Provider 的多维限流**：M1 仍是单 Provider 原型与单行 `model_aliases` 映射（`docs/m1/README.md:39,46`）。
- **不做动态 Key/租户配额管理 API 或数据库迁移**：`api_keys` 表当前无配额列，M1 以静态配置起步。
- **不做 IP 鉴权前防刷、请求体大小限制、超时、熔断、Failover**：这些是独立缺口（`docs/m1/acceptance.md:67-68`），不得借限流顺带实现。
- **不把限流计数器当幂等或事实存储**：`ENGINEERING_RULES.md` 第 3.2 节明确幂等不得仅依赖内存标记或 Redis 临时标记；限流计数属于可重建缓存/瞬态状态（`ENGINEERING_RULES.md` 第 2.3 节），不是业务事实，重启或 Redis 丢失导致计数重置是可接受且必须声明的行为。

---

## 2. 限流键：API Key / 租户 / IP 的取舍

| 候选键 | 优点 | 缺点与风险 | M1 建议 |
|---|---|---|---|
| **API Key ID**（`KeyInfo.APIKeyID`） | 已由 `apiKeyAuthMiddleware` + `auth.Service` 权威解析；稳定、可脱敏、不依赖网络层；单 Key 滥用可精确隔离；与当前 `api_keys.id` 对齐 | 同一租户多 Key 时无法限制租户总量；Key 轮换/重建会导致计数重置 | **推荐作为 M1 主维度**（单维度 RPM） |
| **租户 ID**（`KeyInfo.TenantID`） | 业务归属清晰，能聚合同一租户下多个 Key；未来 M2 虚拟 Key/配额模型天然以租户为粒度 | 当前演示库仅 `tenant_demo_01` 一个租户，实际等价于全局阈值；单租户内一个异常 Key 会影响同租户其他 Key；同样需静态限额来源 | **推荐作为 M1 可选替代/第二层**，若负责人希望按租户保护则选它；不建议与 Key 同时启用而未定义“与/或”语义 |
| **用户 ID**（`KeyInfo.UserID`） | 可区分同租户内用户 | 与租户类似，配额归属未定 | 暂不采用 |
| **IP** | 可在鉴权前拦截无效 Key 洪泛或撞库 | 代理/NAT 后失真，存在 `X-Forwarded-For` 伪造风险（需可信代理白名单）；共享出口 IP 会误伤正常用户；当前鉴权失败统一 401 且未区分 DB 错误，IP 维度会引入新的安全配置面 | **不作为 M1 主维度**；鉴权前 IP 限流仅在负责人明确要求时另案设计 |

**键规范化建议（待确认）：**

- 命名空间格式：`rl:<scope>:<dimension>:<subject>`，例如 `rl:m1:rpm:key:<APIKeyID>`、`rl:m1:rpm:tenant:<TenantID>`；`scope` 便于后续变更算法或阈值时隔离旧计数。
- 只使用服务端解析出的 `APIKeyID` / `TenantID` 字符串，**绝不**使用明文 Bearer Token、SHA-256 Key 哈希或客户端提交的 `tenant_id`/`user_id`（`ENGINEERING_RULES.md` 第 15.1、15.3 节）。
- 若担心 ID 进入外部 Redis 日志，可对 ID 再做一次带盐哈希作为存储键片段；但日志中的关联仍用不透明 ID，禁止记录凭据。
- 主体缺失（未鉴权）时不得进入限流键生成路径；鉴权失败仍返回 401，优先级高于 429。

---

## 3. 维度：RPM / TPM / 并发数，以及 M1 建议

| 维度 | 准入时机 | 准确性 | 实现成本 | 对流式请求的意义 | M1 建议 |
|---|---|---|---|---|---|
| **RPM**（每分钟请求数） | 请求进入时，上游调用前 | 高（请求计数在准入点完全确定） | 低 | 控制新建流数量，但不限制长连接存活时长 | **M1 必做**（路线图与测试计划明确要求） |
| **并发数**（in-flight 请求数） | 请求进入时获取槽位，请求结束时释放 | 高（槽位由进入/退出事件精确界定，但进程崩溃需靠 TTL 兜底） | 中（释放路径必须覆盖所有终态；并发控制按 R2 审查） | 长 SSE 流会长期占用槽位，是保护网关连接与上游并发的关键手段 | **建议 M1 第二阶段可选启用**；若启用，必须与 RPM 在一次原子准入决策中完成，避免“RPM 已扣分但并发被拒” |
| **TPM**（每分钟 Token 数） | 请求前只能估算；请求后才知道实际用量 | 低（流式 usage 在末尾到达，且可能为 `unknown`/`invalid`） | 高（需事后扣减/回滚、跨阶段计量配合） | 无法在首包前准确拦截 | **M1 不做**，延后至 M2/M3（计量与多维配额阶段） |

**维度组合语义（若同时启用 RPM + 并发）：**

1. 建议由单一 `Acquire` 方法做一次原子决策：同时检查并发余量与 RPM 余量，**两者都通过才同时提交计数与占用槽位**；任一不足则不放行且不消耗 RPM。
2. 单实例内存实现用一把 `sync.Mutex`（或分段锁内分别锁两个状态）即可保证原子性；Redis 实现使用单个 Lua 脚本，避免两次网络往返之间的竞态。
3. 若拆成两个独立检查，必须明确补偿顺序（先检查并发余量但不占用 → 再原子扣 RPM → 再原子占并发，失败时回滚 RPM），并承认补偿窗口内的瞬时不一致；**不推荐**。
4. 被 429 拒绝的请求不占用并发槽位，也不产生任何事实记录。

---

## 4. 算法：固定窗口 / 滑动窗口 / 令牌桶的取舍

| 算法 | 行为 | 优点 | 缺点 | `Retry-After` 计算 |
|---|---|---|---|---|
| **固定窗口计数**（Fixed Window） | 按自然分钟或其他对齐窗口计数，窗口边界清零 | 实现最简单，O(1) 状态；Redis 只需 `INCR` + `EXPIRE`；`Retry-After` 精确 | 窗口边界可出现接近 **2× 阈值**的突发；相邻窗口计数不平滑；整点同步重置 | 精确到下一窗口边界秒数 |
| **滑动窗口计数**（Sliding Window Counter，两桶加权） | 当前桶 + 上一桶按时间比例加权估算过去 60s 请求量 | 突发显著低于固定窗口；每键仅 2 个计数，内存与 Redis 成本可控；实现复杂度适中 | 是加权近似而非精确逐请求计数；`Retry-After` 为保守估计 | 保守取“使加权值降到阈值以下的最早时间”，或退化为当前桶剩余时间 |
| **滑动窗口日志**（Sliding Window Log） | 保存每键时间戳队列，剔除窗口外记录 | 精确、无边界突发 | 每键 O(N) 内存与清理开销；高并发下内存与 GC 压力大 | 精确（最早一条记录过期时间） |
| **令牌桶**（Token Bucket） | 按速率补充令牌，桶容量限制突发 | 平滑、可显式设定突发容量；`Retry-After` 可精确计算；适合后续 TPM/多速率 | 需要维护 `tokens` 与 `last_refill` 两个状态；Redis 需 Lua 保证原子补充与扣减 | 精确（补足 1 个令牌所需时间） |

**建议（待确认）：**

- **M1 首选：滑动窗口计数（两桶加权）用于 RPM**。理由：实现比滑动窗口日志/令牌桶轻，能避免固定窗口 2× 边界突发这一最明显的滥用漏洞；且仅按 Key/租户 ID 计数，单实例内存与 Redis Lua 都容易落地。
- **最低成本备选：固定窗口计数**。若负责人要求把 M1 限流压到最小改动且明确接受边界 2× 突发，可选此方案，但必须在文档中显式声明该行为，不得隐含当作“严格每分钟 N 次”。
- **令牌桶延后至 M2/M3**：当引入 TPM、按模型/Provider 多维限流与显式突发配额时，令牌桶的收益更高。
- 无论选择哪种算法，都应定义：窗口长度（建议 60s）、阈值来源（静态环境变量）、时钟来源（服务端单调/墙钟统一；Redis 方案以 Redis 服务器时间为准，避免多实例时钟漂移）、计数溢出与 TTL 清理策略。

---

## 5. 单实例内存与 Redis 多实例方案（D-07 门禁）

> **强制门禁：`docs/m1/decisions.md:19` 中 D-07 仍为“待确认”。在项目负责人正式确认 D-07 之前，不得实施下列任一方案，不得新增 Redis 客户端依赖、限流配置、`compose.yaml` 改动或 `main.go` 装配代码。本节仅为方案对比与设计建议。**

### 5.1 方案 A：单实例内存限流（不启用 Redis）

- **适用场景**：M1 单实例部署，或 D-07 选择“暂时移除 Redis / 不引入后端 Redis 依赖”。
- **结构建议**（遵守模块化边界，不预设归属窗口）：
  - `contracts/ratelimit/`（若需要跨模块公共契约）：`Limiter` 接口 `Acquire(ctx, subject) (Lease, error)`、`Release(ctx, lease)`；`Lease` 携带 owner token/句柄，释放必须幂等并校验归属，由契约窗口维护。仅 RPM 阶段可简化，但启用并发槽位前必须先具备 lease 语义。
  - `modules/ratelimit/`（或 `httpapi` 内部中间件，待负责人定归属）：固定/滑动窗口计数、并发槽位、内存回收与结构化日志。
  - 装配：`httpapi/server.go` 在 `authMiddleware` 之后包装 `chatHandler`；`cmd/gateway/main.go` 注入实例。按 `ENGINEERING_RULES.md` 第 21 章，装配变更属集成窗口，公共契约变更属契约窗口。
- **并发与内存**：受保护 map + `sync.Mutex`（或分段锁）；每键记录后写 `expiresAt`，定期清理或命中时惰性清理；设置 `max_keys` 上限与超限策略（拒绝新键或淘汰最旧过期键），避免 key 膨胀导致 OOM。
- **优点**：零新依赖、无网络往返、无额外故障域；符合“不得擅自引入新基础设施”（`ENGINEERING_RULES.md` 第 12.4 节）。
- **局限**：仅单实例有效；多副本、滚动发布或重启后计数清零，全局阈值被副本数放大；进程崩溃时并发槽位随进程消失（无遗留 TTL 问题）。

### 5.2 方案 B：Redis 多实例共享限流（仅 D-07 确认“M1 接入限流”后可选）

- **前置条件**：D-07 明确选择 M1 接入 Redis；批准新增 Go Redis 客户端依赖（当前 `gateway/go.mod` 无 Redis 客户端，`.env.example` 仅有 `REDIS_PASSWORD`，`config.Config` 无 `REDIS_URL`）；批准配置与 Compose 装配调整。
- **状态归属**：Redis 计数与并发槽位属于 `ENGINEERING_RULES.md` 第 2.3 节的**可重建缓存**，不是业务事实；权威数据来源是限流策略配置与准入事件本身，丢失后可直接重建（从空计数开始），无需 DB 迁移或数据修复。
- **原子性**：
  - RPM：使用单个 Lua 脚本完成“读取当前/上一窗口计数 → 判断是否超限 → 未超限时 `INCR` + `PEXPIRE` → 返回 `allowed`、`retry_after_ms`”，避免多命令竞态。
  - 并发（若启用）：Lua 脚本原子 `INCR` 并检查上限；释放时用带 owner token 的 Lua 脚本做“值匹配后 `DECR`”，防止误释放他人槽位；槽位设置 TTL（例如大于请求最大预期时长）兜底进程崩溃，但 TTL 到期可能提前释放长流槽位，需与负责人确认流超时策略。
  - 多维组合：在同一 Lua 脚本内完成 RPM 与并发的联合判定与提交。
- **键与 TTL**：`rl:<scope>:<dimension>:<subject>`；窗口键 TTL 设为窗口长度 + 小抖动（防止大量键同秒过期）；并发槽位键单独命名空间。
- **可用性策略（待决策）**：Redis 超时（建议 50ms 级）或不可用时：
  - **失败放行（fail-open）**：优先保障网关可用性，记录 `gateway_rate_limit_checks_total{result="error"}` 与告警日志；风险是滥用流量在 Redis 故障期间不受控。
  - **失败拒绝（fail-closed）**：优先保护上游与资源，Redis 故障期间所有请求返回 429/503；风险是 Redis 成为单点故障源。
  - 本设计**不代为定案**，列为待确认问题 Q6。
- **与 `/healthz` 的关系**：当前 `/healthz` 不检查任何依赖（`docs/m1/api.md:200-206`）。若采用 fail-open，把 Redis 纳入健康检查会导致 Redis 故障时网关被摘除，与 fail-open 目标冲突；若采用 fail-closed，则健康检查应反映 Redis 状态。两者需一并决策。

### 5.3 方案选择矩阵

| 维度 | 方案 A：单实例内存 | 方案 B：Redis 多实例 |
|---|---|---|
| D-07 依赖 | 无需 Redis，仍须批准“实施限流”本身 | 必须 D-07 选择“M1 用于基础限流” |
| 新依赖 | 无 | Redis 客户端库、配置、网络访问 |
| 全局精确性 | 仅单实例 | 多实例共享 |
| 故障面 | 无新增 | Redis 不可用/超时，需 fail-open/closed 决策 |
| 并发槽位崩溃恢复 | 随进程释放 | 需 TTL 兜底，存在长流误释放风险 |
| 数据库迁移 | 无 | 无 |
| M1 推荐度 | **仅作为 D-07 确认后的候选路径；未确认前不得实施** | 仅确认多实例部署与 D-07 后采用 |

---

## 6. 429 错误结构、Retry-After、指标与日志

### 6.1 HTTP 429 响应（建议，需契约窗口确认）

复用现有 `contracthttp.ErrorResponse` 结构（`gateway/internal/contracts/httpapi/error.go`）：

```json
{
  "error": {
    "message": "rate limit exceeded",
    "type": "rate_limit_error"
  }
}
```

- `Content-Type: application/json`。
- `Retry-After: <integer-seconds>`：必填，非负整数且至少为 `1`（避免 0 引发客户端紧循环）；按所选算法计算（固定窗口=至窗口重置；滑动窗口计数=保守估计；令牌桶=补足 1 令牌时间）。
- 可选附加响应头（**建议但需批准**，属于 HTTP 契约增量）：`X-RateLimit-Limit`、`X-RateLimit-Remaining`、`X-RateLimit-Reset`（Unix 秒）。不带任何 Key/租户明文。
- 可选 JSON 扩展字段（例如 `code: "rate_limit_exceeded"`、`retry_after_seconds`）：**不得由本窗口直接修改 `contracts/httpapi/error.go`**；需向契约窗口提交变更申请（第 21.3 节），明确兼容性、Mock 与测试影响。
- 错误消息固定为泛化文案，不泄露内部阈值细节、租户/Key 标识或 Redis 错误。
- 鉴权失败（401）优先级高于 429；非法 JSON/缺少 `model`（400）在 429 之后判断（若限流点置于读请求体之前）。

### 6.2 429 与事实记录

- 429 在 `inference.Service` 调用之前产生；当前 `requestID`/`attemptID` 由 `modules/inference/service.go:106-107,198-199` 生成，因此**429 不会写入 `request_logs` / `usage_events`，也不会触发 `Observer.RequestCompleted`**。建议保持该语义，避免用限流拒绝污染业务事实；若负责人要求审计 429，需另立契约与事实模型决策，不得顺带实现。
- 当前无平台 `request_id` 响应头（`docs/m1/api.md:12`）；建议 429 日志与响应通过同一个请求关联 ID 串联，是否新增 `X-Request-ID` 列为待确认问题 Q7。

### 6.3 指标（建议，沿用 `gateway_*` 命名）

| 指标 | 类型 | 建议标签 | 用途 |
|---|---|---|---|
| `gateway_rate_limit_checks_total` | Counter | `result`（`allowed` / `limited` / `error`） | 准入总量与故障放行/拒绝计数 |
| `gateway_rate_limit_rejections_total` | Counter | `dimension`（`rpm` / `concurrency`）、`scope_type`（`key` / `tenant`）、`fail_mode`（如适用） | 按维度与主体类型统计拒绝 |
| `gateway_rate_limit_check_duration_seconds` | Histogram | `backend`（`memory` / `redis`） | 观察限流检查延迟，尤其 Redis 超时放大 |
| `gateway_rate_limit_active_requests` | Gauge | 无高基数标签 | 仅启用并发维度时监控在途量 |

**标签基数约束**：禁止把 `APIKeyID`、`TenantID`、`UserID`、IP 或模型名用做 Prometheus 标签；主体细粒度排查走结构化日志。

### 6.4 结构化日志（建议，沿用 `observer.go` 的 key=value 风格）

- 拒绝时记录：`event=rate_limit_rejected`、`dimension`、`scope_type`、`subject_id`（不透明 ID）、`limit`、`retry_after_seconds`、`result=limited`、`request_id`（若已引入）。
- 后端异常时记录：`event=rate_limit_backend_error`、`backend`、`fail_mode`、`err`（不含凭据与请求体）。
- **禁止记录**：明文 API Key、Key 哈希、Authorization 头、请求体、Provider 密钥、租户敏感信息（`ENGINEERING_RULES.md` 第 10.6、15.3、17.8 节）。

---

## 7. 与 inference / Provider 调用顺序，以及流式并发释放位置

### 7.1 调用顺序（建议）

```text
HTTP 请求
  │
  ├─ 1. apiKeyAuthMiddleware           ── 鉴权失败 → 401（优先级最高）
  │     └─ 注入 KeyInfo{APIKeyID, TenantID, UserID}
  │
  ├─ 2. rateLimit Acquire              ── 超限 → 429 + Retry-After（不读请求体、不调用 inference）
  │     └─ 成功则 defer Release（覆盖后续所有退出路径）
  │
  ├─ 3. chatCompletions                ── io.ReadAll + JSON 解析（model/stream）→ 失败 400
  │
  ├─ 4. contractinference.Service.Complete / Stream
  │     ├─ routing.LookupAlias          ── 失败 404
  │     ├─ facts 检查 / resolveProvider ── 失败 502 / 500
  │     ├─ prov.ChatCompletions[Stream] ── 上游调用
  │     ├─ [流式] sink.Start()          ── 提交 200/SSE 头（不可逆）
  │     ├─ [流式] SSE 逐行转发循环
  │     └─ facts.Finalize* / Observer
  │
  └─ 5. defer Release（非流式返回后 / 流式连接结束后）
```

**关键约束：**

1. 限流中间件放在 `authMiddleware` 之后、`chatHandler` 之前（或在 `chat_handler.go` 中 `io.ReadAll` 之前调用 `Acquire`），不修改 `contractauth.Service` 契约。
2. 429 时既不调用 `contractinference.Service`，也不调用 Provider，不产生 `request_logs` / `usage_events`。
3. 若未来引入按 `model` 维度限流，则必须先解析请求体；此时需重新定义 400 与 429 的优先级，M1 不做此变更。
4. 200/SSE 头一旦由 `streamWriter.Start()` 提交（`gateway/internal/httpapi/stream_writer.go:24-31`、`modules/inference/service.go:256`），**不得再写 429 或任何 HTTP 错误状态**；因此限流只能作为首包前准入控制。流式中途超限（如未来 TPM）只能按流错误语义处理，不在 M1 范围。
5. 多实例 Redis 方案中，并发槽位释放必须使用 owner token 防误释放；单实例内存方案中由同一进程状态直接释放。

### 7.2 流式请求释放并发的位置（若启用并发维度）

- **推荐位置**：在 `chat_handler.go` 中 `Acquire` 成功后立即 `defer release()`，使 `svc.Stream(...)` 整个同步调用期间持有槽位。这样无论以下何种终态，都会释放：
  - 客户端在首包前取消（`CodeClientCancelled`，不写响应）；
  - 上游建连失败 / Provider 未配置（`finalizeStreamBeforeFirstChunk`）；
  - `sink.Start()` 已提交 200 后的上游断开、读失败、写失败、客户端取消（`classifyStreamResult` / `terminalStreamError`）；
  - 正常 EOF/`[DONE]` 与 `FinalizeStream` 完成；
  - HTTP handler panic（配合中间件 recover）。
- **不推荐放在 `sink.Start()` 之前提前释放**，否则长 SSE 流实际持续时间不受并发限制。
- **不推荐放进 `modules/inference` 内部而不在 HTTP 层兜底**：当前 `inference.Service` 是 HTTP 无关的，把并发限制放在 HTTP 适配层可避免修改 `contracts/inference` 公共契约；代价是仅覆盖 HTTP 入口（M1 唯一入口）。若负责人要求下沉到推理模块，则需契约窗口新增依赖并按 R2 重新评审释放路径。
- **释放必须是幂等且不影响响应**：`FinalizeStream` 已有“200 已发出，不改状态码、不重试、只通知 Observer”的先例（`modules/inference/service.go:298-301`）；并发槽位释放同理，释放失败只能记指标/日志，不得改写已提交的响应。
- **上下文注意**：释放操作（尤其 Redis 释放）不应使用已取消的 `r.Context()`，否则客户端取消时释放会失败导致槽位遗留到 TTL；建议使用短超时的独立上下文（参照 `facts.FinalizeStream` 使用脱离取消上下文的做法）。

---

## 8. 测试矩阵与分阶段实施建议

### 8.1 测试矩阵（全部为计划，本窗口未执行任何测试）

| 层次 | 场景 | 预期断言 | 适用阶段 |
|---|---|---|---|
| 单元测试 | 窗口边界、重置、突发上限、滑动窗口加权 | 阈值内全放行；超限拒绝；`Retry-After >= 1`；边界突发不超过算法声明上限 | P1 |
| 单元测试 | 限流键规范化与主体缺失 | 仅使用服务端 `KeyInfo`；无明文 Key/哈希；主体缺失不生成键 | P1 |
| 单元测试 | 算法/后端异常 | fail-open 或 fail-closed 行为符合负责人决策；错误分类与指标计数正确 | P1/P3 |
| HTTP 测试（`httptest`） | 401 vs 429 优先级 | 无/无效 Key → 401，不消耗限流额度 | P1 |
| HTTP 测试 | 429 响应契约 | 状态码 429；`Content-Type: application/json`；`{"error":{"message","type"}}`；`Retry-After` 头；可选 `X-RateLimit-*` | P1 |
| HTTP 测试 | 429 短路 | Mock `contractinference.Service` / `contractprovider.Provider` 零调用；不写 `request_logs`/`usage_events` | P1 |
| HTTP 测试 | 流式 429 与 200 边界 | 首包前超限返回 429 且无 `text/event-stream`；已 Start 后不可能出现 429 | P1 |
| 并发测试（`-race`） | 同键 N 并发请求，阈值 M | 恰好 M 个放行、N-M 个 429；计数与槽位无竞态；无 panic | P1/P2（R2） |
| 并发测试（`-race`） | 并发维度：获取与释放 | 流结束后槽位归零；客户端取消、上游断开、写失败、正常 EOF 四类终态均释放；同一槽位不重复释放 | P2（R2） |
| 故障注入 | 长流占用槽位 + 客户端取消 / handler panic | 槽位在有限时间内释放；后续请求不被永久阻塞 | P2（R2） |
| Redis 集成（仅 D-07 批准） | 真实 Redis 7 并发 Lua 准入 | 多 goroutine 并发下放行总数严格 <= 阈值；TTL 到期后计数清零；键命名与命名空间正确 | P3 |
| Redis 集成 | Redis 不可用 / 超时 / 重启 | 按 fail-open/closed 决策执行；检查耗时有上界；指标与日志反映异常；重启后计数可重建 | P3 |
| 多实例模拟（仅 Redis 方案） | 两个网关实例共享同一 Redis | 全局 RPM 不因实例数放大；并发槽位跨实例可见 | P3 |
| 性能基线 | 准入开销 | 记录单请求限流检查 p99 延迟增量与内存占用上限；作为运行验收证据，不在设计阶段宣称通过 | P1/P3 |

> 依据 `ENGINEERING_RULES.md` 第 14.7、18 章：涉及并发控制与多实例一致性的结论必须以并发测试、故障注入和真实后端验证为准，不得仅凭代码审查认定正确。本窗口未运行上述任何测试。

### 8.2 分阶段实施建议（D-07 确认前全部暂停）

| 阶段 | 前置门禁 | 内容 | 风险等级与审核 |
|---|---|---|---|
| **P0：决策冻结** | 负责人答复第 9 节问题，特别是 D-07 | 确认算法、键、维度、阈值、fail 模式、错误契约；如需扩展 `contracts/httpapi/error.go` 或新增 `contracts/ratelimit`，向契约窗口提交变更申请 | 决策/契约层 |
| **P1：单实例 RPM 最小闭环** | P0 完成；确认单实例部署（或直接选内存方案） | 内存滑动窗口计数（或经批准的固定窗口）、429 + `Retry-After`、指标/日志、HTTP 与并发单元测试；集成窗口完成装配 | 基础准入按 R1；**涉及并发控制时按 R2**（`docs/m1/decisions.md:63`），需独立交叉审核与并发测试 |
| **P2：并发维度（可选）** | P1 运行验证通过；负责人确认需要 | 在途槽位获取/幂等释放、独立上下文释放、长流与取消故障注入、Gauge 指标 | R2：并发测试、故障注入、独立审核 |
| **P3：Redis 多实例（可选）** | **D-07 明确选择“M1 用于基础限流”**；批准 Redis 客户端依赖、配置与装配 | Lua 原子脚本、Redis 超时与 fail 模式、健康检查联动、真实 Redis 与双实例并发测试 | R2：真实 Redis 并发与故障注入、独立审核、人工批准 |
| **P4：后续阶段（非 M1）** | M2/M3 阶段范围确认 | TPM、租户/Key/模型/Provider 多维、令牌桶、动态配额管理与审计 | 不在本设计授权内 |

**明确延后、不得顺带实施**：修改 `request_logs`/`usage_events` 事实模型或迁移、引入新基础设施（D-07 确认前）、替换鉴权契约（D-05/D-08）、请求体大小限制与超时、Provider 熔断与 Failover。

---

## 9. 待项目负责人确认的问题

| 编号 | 问题 | 可选方案 / 建议 | 影响 |
|---|---|---|---|
| **Q1a（门禁）** | **D-07 的 Redis 范围最终选择是什么？** | A. M1 接入 Redis；B. 暂时移除/不使用 Redis；C. 继续待确认 | 决定基础设施路径；**未确认前只能设计，不得实施任何方案** |
| Q1b（门禁） | **是否批准实施 M1 限流？** | A. 批准；B. 仅保留设计，暂不实施 | 独立于 Redis 范围；未批准前不得落地内存或 Redis 限流 |
| Q2 | M1 限流键以哪个维度为主？ | 建议 `APIKeyID`；可选 `TenantID`；或两者分层（需定义“与/或”语义） | 决定键格式、304/429 影响半径与后续配额模型 |
| Q3 | M1 启用哪些维度？ | 建议 RPM 必做 + 并发数可选第二阶段；TPM 明确延后；或仅 RPM | 并发维度使任务按 R2 审查，并需要释放路径与故障注入 |
| Q4 | 限流算法与突发容忍？ | 建议滑动窗口计数（两桶加权）；最低成本备选固定窗口（须接受边界 2× 突发）；令牌桶延后 | 决定 `Retry-After` 语义与实现复杂度 |
| Q5 | 阈值数值与配置来源？ | 建议静态环境变量（如每 Key 每分钟 N 次、并发槽位 M 个），给出开发与演示默认值；动态配额表延后 | `api_keys` 当前无配额列；涉及 `config.Config` 与 `.env.example` 调整（由集成窗口） |
| Q6 | Redis 不可用或超时时的策略与 HTTP 语义？ | fail-open 或 fail-closed；若 fail-closed，明确返回 429 还是 503、错误结构、是否带 `Retry-After`；同时确认超时阈值与 `/healthz` 是否检查 Redis | 区分“限流耗尽”和“限流后端故障”，决定可用性/资源保护取舍 |
| Q7 | 429 契约增量是否批准？ | 是否新增 `type="rate_limit_error"`、JSON `code` 字段、`X-RateLimit-*` 头、平台 `X-Request-ID` 头；是否复用现有 `contracthttp.ErrorResponse` 两层结构 | 涉及契约窗口的公共契约变更与 Mock/契约测试；不得由本窗口直接修改 |
| Q8 | 429 请求是否需要落审计/请求日志？ | 建议仅指标+结构化日志，不写 `request_logs`/`usage_events`；若需记录，须另定事实模型与字段语义 | 决定是否触碰 `facts` 契约与事实模型（R2） |
| Q9 | 模块归属与装配窗口？ | 限流实现放在 `modules/ratelimit` + `contracts/ratelimit`，还是仅作为 `httpapi` 中间件；契约/集成/配置变更由哪些窗口执行 | 遵循 `ENGINEERING_RULES.md` 第 21 章，避免越界写入 |
| Q10 | 并发槽位的 lease/TTL 策略？ | 启用并发前必须返回 owner token/lease；确认 TTL、最大流时长、释放幂等与误释放防护 | Redis TTL 可能提前释放长流槽位，属 R2 前置决策 |
| Q11 | `Retry-After` 公式与额度消耗口径？ | 冻结唯一计算公式、秒数取整和 `>=1` 规则；明确鉴权后 400/404/502 是否消耗 RPM，429 不消耗额度 | 决定客户端重试行为和测试断言 |

---

## 10. 本窗口执行与验证声明

- 本窗口仅新增本设计文档 `docs/engineering/ratelimit-design.md`，**未修改任何生产代码、公共契约、迁移、Compose 或配置**。
- 未执行编译、单元测试、契约测试、真实 PostgreSQL / Redis、并发或故障注入测试；**上述所有测试状态为“未执行”**，不得记为通过。
- 文中所有方案均为待确认建议；D-07 未确认前不得实施，尤其不得把 Redis 方案或滑动窗口算法表述为已实现、已批准或已验证。

## 11. 已确认实施决策（2026-12-23）

1. **D-07：** M1 接入 Redis，用于基础 RPM 限流。
2. **限流键：** `APIKeyID`，来自已鉴权 `KeyInfo`。
3. **维度：** M1 仅 RPM；TPM 与并发槽位延后。
4. **算法：** Redis Lua 原子滑动窗口计数（两桶加权）。
5. **故障策略：** Redis 不可用或超时时 fail-open，记录错误指标与结构化日志。
6. **默认阈值：** 每 API Key 60 RPM，可通过配置调整。
7. **拒绝语义：** 返回 429、`Retry-After`，不写 `request_logs` / `usage_events`。
8. **实施顺序：** 契约 → Redis Limiter → HTTP 中间件与指标 → 配置/装配 → 测试与审核。

本节取代前文关于 D-07 尚未确认的门禁措辞；其他扩展项仍按原待确认问题处理。
