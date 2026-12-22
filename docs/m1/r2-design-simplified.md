# M1 R2 简化设计：单实例事实模型

**状态：** Blocked by Review v4
**日期：** 2026-12-22
**审核历史：** v1～v4 均驳回；剩余阻塞见 `r2-simplified-review.md`，当前不得进入实施
**风险等级：** R2
**依据：** ADR-0006、D-01～D-04、D-06、D-09
**实施状态：** 未修改业务代码、迁移或数据库

> 本设计替代 `r2-design.md`。M1 只支持单实例写入，不实现客户端幂等重放、HA fencing、自动 Failover、价格区间引擎或路由版本表。具体 DDL 和迁移批准前不得实施。

## 1. 目标

- 请求与尝试分表。
- 请求终态、尝试终态和当前 Usage 同库事务确认。
- 正确区分成功、失败、取消、进程中断和 Usage 未知。
- 保留已提交 Usage 观察，支持重启后的迟到确认。
- 保存 attempt 开始时的路由和价格快照。
- 支持至少两个 OpenAI 兼容 Provider 的基础路由。
- 通过 Expand and Contract 保留历史数据。

## 2. 明确不做

- 不支持同一 Gateway 多实例横向扩展。
- 不支持客户端 `Idempotency-Key` 或响应重放。
- 不实现自动重试、Failover、熔断。
- 不实现租约、心跳、fencing token。
- 不实现价格生效区间、自动选价历史或计价引擎。
- 不实现不可变路由版本表。
- 不实现复杂 observation 状态机和自动恢复工作流。

## 3. 运行约束

1. 同一数据库只允许一个 Gateway 写实例。
2. M1 依赖外部进程监管保证单实例：旧进程必须确认退出后，监管器才启动新进程。PostgreSQL session advisory lock 仅作额外防护，不替代进程监管，也不承诺网络分区下自动 fencing。
3. 进程启动时使用独立专用连接获取固定的 advisory lock；获取失败则拒绝启动。锁连接不进入普通连接池；连接丢失时本进程停止接收流量并 fail-stop，但监管器必须保证第二实例不能在旧进程仍可能写入时启动。
4. 新进程获取锁后先同步完成启动收敛，通过 readiness 后才监听 HTTP 流量。
4. Provider、路由和价格配置在 M1 中只在维护窗口变更，不在线并发修改。
5. 启动收敛和定期对账任务处理未完成请求、缺失 current 和已提交但未确认的 Usage 观察。
6. 客户端网络重试可能产生新 request_id；M1 只保证内部事实写入幂等。
7. 未来多实例能力必须作为独立阶段重新设计。

## 4. 数据分类

| 类型 | 表 | 原则 |
|---|---|---|
| 当前状态 | `requests`、`request_attempts` | 事务内条件更新，终态不可覆盖 |
| 当前投影 | `usage_current` | 指向不可变 Usage 链头 |
| 追加事实 | `request_events`、`usage_observations`、`usage_facts` | 只追加 |
| 可变配置 | `providers`、`models`、`provider_models`、`routing_configs`、`model_prices` | 维护窗口变更 |
| 审计 | `admin_audit` | 只追加 |
| 迁移控制 | `migration_source_map`、`migration_exceptions`、`migration_runs` | 可重复、可核对、可恢复 |
| 对账控制 | `reconciliation_runs`、`observation_processing` | run 只追加；processing 是受控当前处理状态 |
| 遗留兼容 | `request_logs`、`usage_events`、`model_aliases` | 迁移期只读 |

## 5. 逻辑数据模型

### 5.1 `requests`

- `request_id UUID PRIMARY KEY`
- `tenant_id TEXT NOT NULL`
- `user_id TEXT NOT NULL`
- `api_key_id TEXT NOT NULL`
- `requested_model TEXT NOT NULL`
- `final_attempt_id UUID NULL`
- `status TEXT NOT NULL CHECK (status IN ('accepted','running','succeeded','failed','cancelled','interrupted','legacy_uncertain'))`
- `stream BOOLEAN NULL`：legacy 未知时为 NULL，运行时必须非 NULL
- `http_status INTEGER NULL`
- `latency_ms INTEGER NULL`
- `first_token_latency_ms INTEGER NULL`
- `error_type TEXT NULL`
- `error_code TEXT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `started_at TIMESTAMPTZ NULL`
- `finished_at TIMESTAMPTZ NULL`

约束：

- `UNIQUE (request_id, tenant_id)`。
- `final_attempt_id` 通过复合外键 `(final_attempt_id, request_id)` 引用 `request_attempts(attempt_id, request_id)`，在两表创建后添加。
- `legacy_original_status TEXT NULL` 保存旧状态原文；`legacy_uncertain` 仅迁移角色可写，`finished_at` 可为空。
- runtime 请求 stream 必须非 NULL；通过角色权限或 CHECK 与 status 联合保证。
- Provider 和上游模型通过 `final_attempt_id` 派生。

### 5.2 `request_attempts`

- `attempt_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL`
- `tenant_id TEXT NOT NULL`
- `attempt_no INTEGER NOT NULL CHECK (attempt_no > 0)`
- `model_id TEXT NULL`
- `provider_id TEXT NULL`
- `provider_model_id UUID NULL`
- `provider_name TEXT NOT NULL`
- `model_alias TEXT NOT NULL`
- `upstream_model TEXT NOT NULL`
- `routing_snapshot JSONB NULL`
- `routing_snapshot_hash CHAR(64) NULL`
- `routing_snapshot_schema_version INTEGER NULL`
- `price_version_id BIGINT NULL REFERENCES model_prices(id)`
- `price_snapshot JSONB NULL`
- `price_snapshot_hash CHAR(64) NULL`
- `price_snapshot_schema_version INTEGER NULL`
- `pricing_status TEXT NOT NULL DEFAULT 'not_evaluated' CHECK (pricing_status IN ('complete','missing','incomplete','not_evaluated'))`
- `snapshot_confidence TEXT NOT NULL DEFAULT 'runtime' CHECK (snapshot_confidence IN ('runtime','legacy'))`
- `status TEXT NOT NULL CHECK (status IN ('started','succeeded','failed','cancelled','interrupted','legacy_uncertain'))`
- `output_started BOOLEAN NOT NULL DEFAULT FALSE`
- `http_status INTEGER NULL`
- `latency_ms INTEGER NULL`
- `first_token_latency_ms INTEGER NULL`
- `error_type TEXT NULL`
- `error_code TEXT NULL`
- `started_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `finished_at TIMESTAMPTZ NULL`

约束：

- `UNIQUE (request_id, attempt_no)`。
- `UNIQUE (request_id, attempt_id)`。
- `UNIQUE (attempt_id, request_id)`。
- `UNIQUE (attempt_id, tenant_id)`。
- 复合外键 `(request_id, tenant_id)` 引用 `requests(request_id, tenant_id)`。
- 复合外键 `(provider_model_id, provider_id)` 和 `(provider_model_id, model_id)` 引用 `provider_models`；legacy 三个身份列同时为空时外键跳过。
- runtime attempt 的 model_id/provider_id/provider_model_id 和 routing 快照三列必须全部非空；legacy attempt 必须全部为空，通过 snapshot_confidence CHECK 保证。
- `price_version_id` 与 `price_snapshot`、`price_snapshot_hash`、`price_snapshot_schema_version` 同时为空或同时非空。
- pricing_status=complete/incomplete 时价格快照必须存在；missing/not_evaluated 时价格字段全部为空。
- `routing_snapshot` 保存所选路由配置、模型、Provider、上游模型、优先级、默认标记和 routing_config_fingerprint；hash 使用固定 canonical JSON 算法。
- `price_snapshot` 保存 `model_prices.id`、四个价格字段、币种和 `effective_from`；字段可为 null，不推导 `effective_to`。
- 最新价格行不完整时 pricing_status=incomplete，不静默回退旧价格；无价格行为 missing。
- routing_snapshot、price_snapshot 和对应 hash 创建后不可更新，通过列权限或触发器保护。
- attempt 创建事务中设置 request.final_attempt_id；M1 不自动创建后续 attempt。
- attempt 终态不可覆盖。

### 5.3 `request_events`

- `event_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL REFERENCES requests(request_id)`
- `attempt_id UUID NULL`
- `event_type TEXT NOT NULL`
- `from_status TEXT NULL`
- `to_status TEXT NOT NULL`
- `error_type TEXT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- 复合外键 `(attempt_id, request_id)` 引用 `request_attempts(attempt_id, request_id)`；request 级事件 attempt_id 为 null。
- 只追加。
- 应用层状态机保证事件类型和前后状态合法。
- 不使用聚合版本或复杂事件触发器。

### 5.4 `usage_observations`

- `observation_id UUID PRIMARY KEY`
- `observation_seq BIGINT GENERATED ALWAYS AS IDENTITY`
- `request_id UUID NOT NULL`
- `attempt_id UUID NOT NULL`
- `raw_payload TEXT NOT NULL`
- `raw_usage JSONB NULL`
- `payload_hash CHAR(64) NOT NULL`
- `validation_status TEXT NOT NULL CHECK (validation_status IN ('valid','invalid','partial'))`
- `observed_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- `UNIQUE (observation_id, request_id, attempt_id)`。
- `UNIQUE (observation_id, observation_seq)`。
- 复合外键 `(request_id, attempt_id)` 引用 `request_attempts(request_id, attempt_id)`。
- `UNIQUE (attempt_id, payload_hash)`。
- 无效 JSON 保存 raw_payload，raw_usage=NULL。
- 只追加。

### 5.5 `usage_facts`

- `event_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL`
- `attempt_id UUID NOT NULL`
- `tenant_id TEXT NOT NULL`
- `event_type TEXT NOT NULL DEFAULT 'llm_call' CHECK (event_type = 'llm_call')`
- `revision INTEGER NOT NULL CHECK (revision > 0)`
- `supersedes_event_id UUID NULL`
- `source_observation_id UUID NULL`
- `source_observation_seq BIGINT NULL`
- `correction_reason TEXT NULL`
- `correction_actor TEXT NULL`
- `usage_status TEXT NOT NULL CHECK (usage_status IN ('actual','estimated','unknown','invalid'))`
- `usage_completeness TEXT NOT NULL CHECK (usage_completeness IN ('complete','partial','unknown'))`
- `usage_details JSONB NOT NULL`
- `input_tokens BIGINT NULL CHECK (input_tokens >= 0)`
- `output_tokens BIGINT NULL CHECK (output_tokens >= 0)`
- `cached_tokens BIGINT NULL CHECK (cached_tokens >= 0)`
- `reasoning_tokens BIGINT NULL CHECK (reasoning_tokens >= 0)`
- `observed_at TIMESTAMPTZ NULL`
- `confirmed_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `legacy_source_event_id UUID NULL`
- `legacy_uncertain BOOLEAN NOT NULL DEFAULT FALSE`

约束：

- `UNIQUE (request_id, attempt_id, event_type, revision)`。
- `UNIQUE (event_id, request_id, attempt_id, event_type)`。
- 部分唯一索引：`UNIQUE (request_id, attempt_id, event_type) WHERE supersedes_event_id IS NULL`。
- `UNIQUE (source_observation_id)`，其中非 null。
- `UNIQUE (supersedes_event_id)`，其中非 null。
- `CHECK (supersedes_event_id IS DISTINCT FROM event_id)`，禁止自环。
- `CHECK ((source_observation_id IS NULL) = (source_observation_seq IS NULL))`，来源观察 all-or-null。
- 复合外键 `(request_id, attempt_id)` 引用 `request_attempts(request_id, attempt_id)`。
- 复合外键 `(request_id, tenant_id)` 引用 `requests(request_id, tenant_id)`。
- 复合外键 `(supersedes_event_id, request_id, attempt_id, event_type)` 引用 `usage_facts(event_id, request_id, attempt_id, event_type)`。
- 复合外键 `(source_observation_id, request_id, attempt_id)` 引用 `usage_observations(observation_id, request_id, attempt_id)`。
- 复合外键 `(source_observation_id, source_observation_seq)` 引用 `usage_observations(observation_id, observation_seq)`。
- actual/estimated 仅允许 complete/partial；unknown/invalid 仅允许 unknown。
- actual/estimated+complete 要求 input_tokens、output_tokens 非 null；partial 至少一个 Token 非 null。
- unknown/invalid 的 Token 字段全部为 null。
- `supersedes_event_id IS NULL` 或 correction_reason、correction_actor 均非 null。
- 事实内容只追加。

价格事实通过 attempt 的 `price_version_id` 和 `price_snapshot` 还原，不在 Usage 行重复存储。

### 5.6 `usage_current`

- `request_id UUID NOT NULL`
- `attempt_id UUID NOT NULL`
- `event_type TEXT NOT NULL`
- `event_id UUID NOT NULL REFERENCES usage_facts(event_id)`
- `updated_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- `PRIMARY KEY (request_id, attempt_id, event_type)`。
- 复合外键 `(event_id, request_id, attempt_id, event_type)` 引用 usage_facts 唯一键。
- 应用层事务保证 current 指向链头；不使用复杂触发器。

### 5.7 Provider 与路由

#### `providers`

- `id TEXT PRIMARY KEY`
- `name TEXT NOT NULL UNIQUE`
- `base_url TEXT NOT NULL`
- `credential_ref TEXT NOT NULL`
- `enabled BOOLEAN NOT NULL`
- `created_at`、`updated_at`

#### `models`

- `id TEXT PRIMARY KEY`
- `alias TEXT NOT NULL UNIQUE`
- `enabled BOOLEAN NOT NULL`
- `created_at`、`updated_at`

#### `provider_models`

- `id UUID PRIMARY KEY`
- `provider_id TEXT NOT NULL REFERENCES providers(id)`
- `model_id TEXT NOT NULL REFERENCES models(id)`
- `upstream_model TEXT NOT NULL`
- `enabled BOOLEAN NOT NULL`
- `UNIQUE (provider_id, model_id, upstream_model)`
- `UNIQUE (id, model_id)`
- `UNIQUE (id, provider_id)`

#### `routing_configs`

- `id UUID PRIMARY KEY`
- `model_id TEXT NOT NULL`
- `provider_model_id UUID NOT NULL`
- `priority INTEGER NOT NULL`
- `is_default BOOLEAN NOT NULL DEFAULT FALSE`
- `enabled BOOLEAN NOT NULL`
- 复合外键 `(provider_model_id, model_id)` 引用 `provider_models(id, model_id)`
- `UNIQUE (model_id, provider_model_id)`
- 部分唯一索引：`UNIQUE (model_id) WHERE is_default`；默认渠道禁用时按 priority 回退

M1 路由规则：

1. 过滤禁用项。
2. 默认渠道优先。
3. 否则按 priority 升序，同优先级按 provider_model_id 升序。
4. 配置只在维护窗口变更，attempt 保存完整快照。

### 5.8 价格

继续使用现有 `model_prices`，不新增区间表。

- attempt 创建时读取当前 `model_alias` 价格中 `effective_from <= now()` 的最新一行，排序为 `effective_from DESC, id DESC`，保证确定性。
- 将 `id`、四个价格字段、币种和 `effective_from` 保存到 attempt 快照。
- 不推导 `effective_to`，不执行金额计算。
- 价格配置只在维护窗口变更；维护流程必须排空或终止在途 attempt 后再修改，避免在线选价竞态。
- 快照 JSON 必须符合固定 Schema：id 为整数，价格字段为 null 或不超过 6 位小数的非负数字字符串，币种为三位大写代码，effective_from 为 UTC 时间；写入时校验 hash。
- pricing_status：complete=四字段均非 null 且格式/精度/币种合法；incomplete=最新行存在但至少一字段缺失或非法；missing=无有效价格行；not_evaluated=legacy 或未评估。incomplete 不回退旧价格。
- 历史 attempt 无法回溯价格时 `price_version_id` 为空，表示 not_evaluated。

### 5.9 `admin_audit`

- `audit_id UUID PRIMARY KEY`
- `actor TEXT NOT NULL`
- `action TEXT NOT NULL`
- `target_type TEXT NOT NULL`
- `target_id TEXT NOT NULL`
- `reason TEXT NOT NULL`
- `before_value JSONB NULL`
- `after_value JSONB NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

人工修复和配置变更同事务写审计，表只追加。

### 5.10 迁移控制

- `migration_source_map(source_type, source_id, target_type, target_id, run_id)`，唯一键为 `(source_type, source_id, target_type)`。
- `migration_exceptions(exception_id, source_type, source_id, reason, raw_payload, status, resolved_by, resolution, run_id)`。
- `migration_runs(run_id, status, checkpoint, go_no_go, started_at, finished_at, error)`，status 为 planned/backfilling/validated/switched/aborted。

目标行与来源映射同事务写入，使用确定性 UUID 或唯一映射防止重复。

### 5.11 对账控制

- `reconciliation_runs(run_id, reconcile_window_start, reconcile_window_end, snapshot_time, watermark_type, watermark_value, execution_status, started_at, finished_at, scanned_count, confirmed_count, stale_count, failed_count, error)`。
- `observation_processing(observation_id PRIMARY KEY, last_run_id, result, reason, processed_at)`，result 为 confirmed/stale/ignored_invalid/retryable。

原始 observation 不修改；候选集为所有终态 attempt 中不存在 observation_processing 或 result=retryable 的观察，不使用 watermark 排除迟到数据。处理结果与 fact/current 在同一事务提交；stale/invalid 也写入处理账本，因此不会被永久重复扫描。reconciliation_runs 记录窗口、快照和水位，候选集规则以本段为准。

## 6. 状态机

### 6.1 请求

```text
accepted -> running -> succeeded
accepted -> running -> failed
accepted -> running -> cancelled
accepted -> failed
accepted -> cancelled
accepted -> interrupted
running -> failed
running -> cancelled
running -> interrupted
```

- `interrupted` 仅用于单实例重启收敛。
- `legacy_uncertain` 仅用于历史迁移。
- 终态不可迁移。

### 6.2 Attempt

```text
started -> succeeded
started -> failed
started -> cancelled
started -> interrupted
```

- M1 不实现 abandoned 和自动重试。
- `legacy_uncertain` 仅用于历史迁移。

### 6.3 联合结果矩阵

| 场景 | request 终态 | attempt 终态 | error_type | Usage |
|---|---|---|---|---|
| 正常完成 | succeeded | succeeded | NULL | actual / invalid / unknown |
| 上游 4xx/5xx | failed | failed | upstream_http_error | actual / invalid / unknown |
| 上游连接/读取错误 | failed | failed | upstream_transport_error | actual / invalid / unknown |
| 客户端取消 | cancelled | cancelled | client_cancelled | actual / invalid / unknown |
| 下游写失败 | failed | failed | downstream_write_error | actual / invalid / unknown |
| 进程中断 | interrupted | interrupted | process_interrupted | actual / invalid / unknown |
| 维护终止在途请求 | interrupted | interrupted | maintenance_interrupted | actual / invalid / unknown |
| 请求接受后、attempt 前失败 | failed | 无 attempt | request_setup_failed | 不适用 |
| 请求接受后、attempt 前取消 | cancelled | 无 attempt | client_cancelled | 不适用 |
| 请求接受后、attempt 前中断 | interrupted | 无 attempt | request_interrupted | 不适用 |

取消与上游失败竞争时，以最终事务锁定 request 后观察到的首个终态事件为准；一旦写入终态，后续事件只写诊断，不改变状态。

最终事务必须同时条件更新 request 和 attempt，并检查两者影响行数；禁止 request=succeeded/attempt=failed 等非法组合。

### 6.4 Usage

| 状态 | 含义 |
|---|---|
| `actual` | 上游可验证实际 Usage |
| `estimated` | 明确规则估算，保留来源 |
| `unknown` | 没有足够信息 |
| `invalid` | 收到但不能作为有效计量 |

完整性：

- complete：actual/estimated 且 input/output 均非 null。
- partial：至少一个已识别 Token 非 null。
- unknown：unknown/invalid 且 Token 全为 null。

取消请求时，请求为 cancelled；已提交有效观察保留为 actual，仅无效观察为 invalid，没有可用观察为 unknown。

## 7. Usage 确认规则

### 7.1 最终事务

`finalize_attempt_usage(request_id, attempt_id)`：

1. 锁定 request 和 attempt。
2. 若 current 已存在，复用。
3. observation 是累计快照，不是增量片段；同一 attempt 的 observation 写入必须锁定 request/attempt 后串行化。
4. 优先选择 complete 观察；多个 complete 时选择 observation_seq 最大者。只有不存在 complete 时才选择 observation_seq 最大的 partial 观察。
5. 只有不存在 valid/partial 时，才选择最新 invalid 观察。
6. 无观察创建 unknown root；仅 invalid 创建 invalid root；存在 valid/partial 创建 actual root。
7. 写 fact、current，提交。

### 7.2 启动/定期对账

只处理终态 attempt 的未确认观察：

- 无 current：按最终事务规则创建 root。
- current 为 unknown/invalid，出现 valid/partial：创建 revision+1，supersedes 当前头，不受较低 observation_seq 限制。
- current 为 actual partial，出现 complete 观察：创建 revision+1，不受 observation_seq 限制。
- current 为 actual complete，出现较新 complete/partial：仅较新且完整度不下降时创建 revision+1；较旧或较不完整观察写处理诊断。
- invalid 观察不覆盖 actual；更新 observation_processing(result=ignored_invalid) 并绑定 run_id，不生成新 current。
- 同完整度时，较新 observation_seq 的 valid 观察覆盖较旧 actual；较旧 valid 不覆盖较新同完整度 actual。complete 始终优先于 partial，不受序号影响。

自动迟到确认固定 `correction_reason='late_observation'`、`correction_actor='usage_reconciler'`。

## 8. 事务边界

### 8.1 非流式

1. 事务 A：创建 request(accepted) 和 request.accepted 事件。
2. 事务 B：创建 attempt(started)，request 更新为 running，写事件。
3. 事务外调用上游。
4. 收到 Usage 后，用脱离客户端取消的有界上下文写 observation。
5. 事务 C：锁定 request/attempt，更新终态，写事件，调用 finalize_attempt_usage，提交。

### 8.2 流式

1. 同非流式创建 request 和 attempt。
2. 首次写 HTTP/SSE 头前，设置 output_started=TRUE 并提交。
3. 逐块转发；客户端取消时取消上游。
4. 收到 Usage 后用有界后台上下文写 observation。
5. 区分正常 EOF、上游错误、客户端取消、下游写失败。
6. 最终事务更新终态并确认 Usage。

### 8.3 并发控制

- 请求最终化使用 `SELECT ... FOR UPDATE`。
- 每次最终化声明精确的 `(from_status,to_status)`，使用条件更新并检查影响行数；禁止 `accepted -> succeeded` 等未声明迁移。
- attempt 创建锁定 request 后显式校验 request 为 accepted 或 running，并以条件更新作为提交条件；终态请求不能插入 attempt。
- 内部幂等由主键、唯一约束和事务保证。
- 不使用租约或 fencing。
- 最终事务总尝试次数最多 3 次（含首次），统一 deadline 为 10 秒；每次尝试的锁超时、语句超时和退避均使用剩余预算，退避上限 100ms/500ms。只重试死锁、序列化失败和短暂连接错误。
- 提交结果不确定时先查询 request/attempt/current，不盲目重放上游。持续失败则记录指标并退出进程，由启动收敛关闭未完成请求。
- observation 写入失败使用相同预算重试，并增加“已收到但未持久化 Usage”指标；最终事务仍必须创建 unknown current。数据库持续不可用时无法立即提交，进程 fail-stop，恢复后由启动收敛补齐。

## 9. 进程重启收敛

单实例启动时：

1. 获取 single-writer advisory lock 后，确认旧进程已退出。
2. 对每个 accepted request 且无 attempt，在同一事务中将 request 更新为 interrupted 并写 request 事件。
3. 对每个 running request，在同一事务中锁定 request/attempt，将 request 更新为 interrupted、started attempt 更新为 interrupted，并写 request/attempt 事件。
4. 在同一事务中调用 finalize_attempt_usage，确保 interrupted 终态与 current 同时提交；后续扫描只处理迟到 observation，不替代首次 current。
5. 扫描所有终态 attempt 的未确认 observation，执行迟到确认。
6. 记录 reconciliation_runs、收敛数量、缺失 current 数量和失败数量。
7. 收敛成功并通过 readiness 后才监听 HTTP。

不自动重试上游，不推断中断前上游结果。

## 10. 请求级聚合

- 只聚合 event_type='llm_call' 的 current。
- Token 汇总所有 attempt，不仅 final_attempt。
- failed/cancelled/interrupted attempt 的实际消耗计入实际 Token。
- actual 与 estimated 分开展示，并在各自集合内独立进行空值传播。
- unknown/invalid 不贡献 Token 数值，但使请求级完整性为 unknown。
- 每个指标独立进行空值传播：任一试的字段未知，该字段请求级显示 NULL/unknown，不得 COALESCE 为 0；可额外显示已知下界。
- total_tokens 仅在 input_tokens 和 output_tokens 均已知时等于两者之和；cached_tokens、reasoning_tokens 单独展示，不重复加到 total。
- 缺失 current 的 attempt 使请求级完整性为 unknown，并进入对账差异。
- 请求级 actual completeness：无 actual 为 unknown；任一非 estimated attempt 的 current 为 unknown/invalid 或缺失为 unknown；其余 actual 全部 complete 才为 complete，否则 partial。
- Provider 展示使用 final_attempt_id。

## 11. 迁移策略

1. 停止 Gateway，备份数据库。
2. 撤销应用角色对旧表 DML，确认无写入连接和 prepared transaction。
3. 创建新表、约束、索引和权限。
4. 从 model_aliases 回填 models/provider_models/routing_configs；Provider 配置从显式环境映射补齐。
5. 从 request_logs 回填 requests 和单 attempt；stream 未知时写 NULL，身份列无法映射时写 NULL，snapshot_confidence=legacy，不伪造历史路由快照。
6. 历史 success、error 和未知状态一律保守回填为 request/attempt 的 legacy_uncertain，原始状态写入 legacy_original_status。
7. 旧 Usage 按下方字段映射表分类；每个导入 attempt 按第 7 节算法生成且仅生成一条 current，并写 legacy_source_event_id、legacy_uncertain=TRUE、原始 usage_details。
8. 同一 attempt 多条历史 Usage：优先 complete，其次按旧记录创建时间、event_id 确定顺序的 partial；冲突无法确定时进入 migration_exceptions，并生成 unknown current。
9. 重复、孤立、非法 Usage 进入 migration_exceptions，不删除原始行。
10. 历史价格不伪造快照，price_version_id 为空。
11. 每批校验来源映射、request/attempt 行数、current 数量、revision 连续性、孤立 exception 和状态分布。
12. 启用新版本写入，旧表只读。
13. Switch 后采用前向修复，不直接回退到看不到新事实的旧二进制。
14. 每个检查点写入 migration_runs 的 status/checkpoint/go_no_go；Switch 前中止时恢复旧应用 DML 权限和旧二进制，Backfill 新表保留，migration_runs.status=aborted。

历史 Usage 字段映射：

| 旧字段/情况 | 新字段 | 规则 |
|---|---|---|
| `prompt_tokens` | `input_tokens` | 非负整数且在 BIGINT 范围内才接受，否则 invalid |
| `completion_tokens` | `output_tokens` | 同上 |
| `completion_tokens_details.reasoning_tokens` | `reasoning_tokens` | 同上 |
| `prompt_tokens_details.cached_tokens` | `cached_tokens` | 同上；缺失为 null |
| `total_tokens` | 不直接存储 | 仅 input/output 均已知时派生 total=input+output |
| 只有 total_tokens | `usage_status` | partial，input/output 为 null，不伪造拆分 |
| 字段缺失/null | 对应 Token | null；不补零 |
| 浮点、布尔、字符串数字、负数、超出 BIGINT | `usage_status` | invalid，原始 JSON 保留 |
| 额外字段 | `usage_details` | 原样保留 |
| `usage_source='unknown'` 或空对象 | `usage_status` | unknown，即使载荷含 Token 也保留原文并记 exception |
| `usage_source='actual'` 且载荷合法 | `usage_status` | actual/partial |
| source 与载荷冲突 | `usage_status` | invalid 或 unknown，按 source=unknown→unknown，其余→invalid，并记 exception |
| 无法解析 JSON | `usage_status` | invalid，raw_payload 保留 |

迁移脚本版本化管理，已应用的 001～003 不得修改。

## 12. 测试计划

### 12.1 单元测试

- 请求和 attempt 状态机。
- Usage 归一化和完整性矩阵。
- valid/invalid/unknown 确认规则。
- 路由选择和快照生成。
- 价格快照生成。
- 取消和错误分类。

### 12.2 PostgreSQL 集成测试

- 主键、外键、唯一约束和 CHECK 实际建立。
- 请求、attempt、事件和 current 同事务提交。
- 事务回滚不留下半条事实。
- 重复最终化不产生重复 current。
- 终态请求不能创建新 attempt。
- 每个终态 attempt 恰有一条 current。
- 错租户、错 attempt、错价格引用被外键拒绝。
- 第二 root、重复 revision、多 successor、自环被拒绝。
- 两个默认渠道并发插入时第二个被部分唯一索引拒绝。
- 并发最终化、并发对账、observation 与最终化竞争只产生一个 current。
- 最终化与 attempt 创建竞争时，终态后创建失败。
- 正常进程监管下，旧进程退出后新进程才能获取 advisory lock 并收敛；不把网络分区 fencing 作为 M1 保证。
- 事实表、事件表、observation 和审计表只追加权限实际生效。
- request_events 错 attempt 归属被复合外键拒绝。
- request/attempt 非法联合终态组合被拒绝。
- 不完整最新价格记录 pricing_status=incomplete，且不回退旧价格。
- legacy attempt 身份和路由快照为 NULL，runtime attempt 非空。
- snapshot_schema_version 和 hash 可验证，快照不可更新。
- source_observation_id 与 source_observation_seq all-or-null 约束生效。
- stale/invalid 观察写入 observation_processing 后不再进入候选集。

### 12.3 取消与故障测试

- 客户端在 Usage 前、Usage 后取消。
- 上游中途断开。
- 下游写失败。
- observation 使用脱离客户端取消的上下文。
- 事务 A 提交后、事务 B 前崩溃，启动收敛将 accepted 请求置为 interrupted。
- attempt 创建后崩溃，启动收敛原子终止 request/attempt 并生成 current。
- advisory lock 连接丢失时本进程 fail-stop；外部监管器保证旧进程退出前不启动第二实例。
- observation 写库失败后最终事务生成 unknown。
- 进程在 observation 提交后崩溃，重启收敛恢复 Usage。
- 进程在 observation 提交前崩溃，记录窗口并标记 unknown。
- 无效观察不覆盖 actual。
- 较低序号 valid 观察可纠正 invalid root。
- 较新 partial 不覆盖较旧 complete。
- 对账崩溃、重跑、watermark 推进和窗口外迟到 observation 均正确处理。
- 最终事务失败、提交结果不确定、死锁和锁超时按有界重试和查询规则处理。
- 最终事务持续失败时进程退出，重启收敛不遗留 started attempt。

### 12.4 迁移测试

- 空库执行全部迁移。
- 含历史请求、重复/孤立/非法 Usage 的数据库执行 Backfill。
- 所有历史 attempt 均有且仅有一条 current。
- Backfill 中断重跑不重复。
- 迁移每个中断点的权限状态、go/no-go 和恢复步骤。
- Switch 失败时不丢失新事实，前向修复可执行。
- Switch 前中止时 migration_runs.status=aborted，旧应用权限和二进制可恢复。
- 旧 Admin 与新查询结果按 legacy/unknown/partial 口径对比，不要求错误状态分布一致。
- 价格快照与 model_prices 行内容一致，快照不可更新。

### 12.5 明确不测试的 HA 能力

- 多实例租约和 fencing。
- 自动 Failover。
- 客户端幂等重放。
- 价格区间并发。
- 路由版本并发。

这些能力不在 M1 范围内。

## 13. 维护窗口与可观测性

维护窗口流程：

1. 关闭 listener 或置维护门，readiness 失败，停止接收新请求。
2. 等待在途 attempt 排空；无法排空时按联合结果矩阵终止并完成最终事务。
3. 确认零个 accepted、零个 running、零个 started attempt 后，在配置事务中修改 Provider、路由或价格，并写 admin_audit；维护门同时阻止 accepted→running 迁移。
4. 校验配置和 current 完整性后恢复 readiness 和流量。

快照和 hash：

- 算法为 SHA-256；canonical JSON 对对象键排序、数组保序、保留明确 null，数字使用固定十进制表示。
- 快照 JSON 必须包含 canonical_schema_version；hash 输入为该版本下的规范 JSON 字节。算法升级新增版本并保留旧版本验证能力。
- routing_config_fingerprint 是对路由配置字段的 SHA-256，用于说明决策来源，不是 schema version。
- routing_snapshot 和 price_snapshot 写入后禁止更新。
- canonical 测试向量覆盖对象键顺序、Unicode、明确 null、数组保序、固定十进制数字和 schema version 升级。

索引与指标：

- `usage_observations(attempt_id, observation_seq)`。
- `request_attempts(request_id, status) WHERE status IN ('succeeded','failed','cancelled','interrupted','legacy_uncertain')`，用于 `NOT EXISTS usage_current` 对账查询。
- reconciliation_runs 状态和未处理 exception 索引。
- 指标记录收敛数量、未确认观察、已收到但未持久化 Usage 失败、current 缺口、对账失败和长期未处理异常。
- 对账频率：启动必跑，运行中周期上限 5 分钟；最老未处理观察超过 10 分钟或失败数非零时告警。

## 14. 待批准事项

1. 最终 DDL、约束、索引和权限。
2. 单实例部署约束和维护窗口流程。
3. 历史 Backfill、异常分类和 Switch 方案。
4. Usage 对账频率和人工修复边界。
5. Provider 凭据引用方式。
6. 后续 M2/M3 扩展客户端幂等、HA 和价格区间的时机。

## 15. 验收标准

- 独立复审通过。
- 人工批准 DDL 和迁移方案。
- 真实 PostgreSQL 集成、取消、故障和迁移测试通过。
- 单实例约束写入部署文档。
- 未实现能力不在简历或项目说明中描述为已完成。
