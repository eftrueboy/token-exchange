# M1 R2 设计：请求、尝试、Usage 与路由事实模型

**状态：** Superseded
**日期：** 2026-12-22
**风险等级：** R2
**实施状态：** 未实施
**替代设计：** `r2-design-simplified.md`
**审核历史：** v1～v8 均驳回；问题与修订见 `r2-review.md`。项目负责人已选择简化范围，本设计不再作为实施依据。

> 本文是实施设计草案，不是已执行方案。具体 DDL、迁移脚本、API 契约和故障策略必须经过人工批准、真实 PostgreSQL 测试和独立交叉审核后才能实施。

## 1. 目标与范围

### 1.1 目标

- 建立 request/attempt 分层。
- 保证请求结果、attempt 结果和当前 Usage 投影的一致性。
- 区分成功、失败、取消、上游断开、下游写失败和持久化失败。
- 持久化已成功提交的原始 Usage 观察，支持进程崩溃后的迟到确认。
- 保留原始 Usage、归一化 Token、价格版本和成本售价快照。
- 建立多 Provider 和基础路由的最小数据模型。
- 通过 Expand and Contract 保留历史数据兼容。

### 1.2 非目标

- 不实现 M3 计费扣款、账单、定价引擎或 M5 账务。
- 不实现复杂动态调度。
- 不引入 Outbox、消息队列或新的基础设施。
- 不改变 API Key 和管理员鉴权契约；D-05、D-08 仍待确认。
- 不在本设计阶段执行任何数据库迁移。

### 1.3 已确认决策

| 决策 | 决定 |
|---|---|
| D-01 | 请求表与尝试表分开 |
| D-02 | 同库事务 + 数据库幂等约束 |
| D-03 | 价格版本关联与成本售价快照预留 |
| D-04 | 路线图最小 Provider/路由模型或等价模型 |
| D-06 | 请求状态与 Usage 状态分离，取消保留已确认 Usage |

## 2. 业务不变量

1. 一个请求可以有多个 attempt，但只有一个最终请求状态和一个 `final_attempt_id`。
2. 每个 attempt 只属于一个请求，attempt 序号在请求内唯一。
3. 同一请求、同一 attempt、同一事件类型只有一条线性 Usage 链和一个当前头。
4. 请求结果、attempt 结果和首次当前 Usage 投影在同一最终事务中确认。
5. 请求仍为 accepted/running 时，独立扫描不得提交 Usage current；扫描只处理终态请求和 attempt。
6. 每个终态 attempt 恰好有一条 current Usage 链：无观察为 unknown，非法观察为 invalid，有效观察为 actual/estimated。
7. 已成功提交的观察在进程崩溃后可恢复；观察事务提交前的事实不保证不丢失，必须计量和告警。
8. 终态不能被迟到事件或重复完成覆盖。
9. 取消不等于成功；取消不等于 Usage 未知。
10. 已持久化实际观察在请求终态后仍可迟到确认为新 revision，不改变请求终态。
11. 缺失值不得静默写成零；零值必须是明确事实。
12. 价格版本和快照必须能够还原 attempt 发生时的价格事实。
13. 历史事实内容不得通过直接删除或覆盖进行纠正；当前投影可以受控更新。
14. 数据库写失败不得静默忽略。
15. 已经开始向客户端输出内容的流式 attempt 不得被不安全替换。
16. 恢复只能回收租约过期且 fencing token 匹配的请求，不得误杀活跃请求。
17. Usage 的租户和模型身份通过复合外键与请求、attempt 保持一致。
18. M1 只保存价格版本与快照，不执行成本售价计算或扣费。
19. 过期 owner 必须在本地 deadline 自行停止下游写入并取消上游，数据库 fencing 不能替代本地副作用 fencing。
20. 客户端幂等重试使用独立执行代际，不改变旧请求终态。

## 3. 数据分类

| 类型 | 表 | 管理原则 |
|---|---|---|
| 当前状态 | `requests`、`request_attempts` | 按状态机条件更新，终态不可覆盖 |
| 当前投影 | `usage_current` | 受控更新，指向不可变 Usage 链头 |
| 追加事实 | `request_events`、`attempt_events`、`usage_observations`、`usage_facts` | 只追加 |
| 观察处理状态 | `usage_observation_state` | 受控状态机，不修改原始观察 |
| 幂等控制 | `idempotency_records`、`idempotency_executions` | 独立代际和重试状态 |
| 诊断记录 | `request_diagnostics` | 记录迟到、冲突和重复事件 |
| 恢复审计 | `recovery_audit` | 只追加，记录人工恢复、TTL 终态化和事实纠正 |
| 可变配置 | `providers`、`models`、`provider_models`、`routing_configs` | 受约束更新，变更可审计 |
| 不可变版本 | `routing_versions`、`model_price_versions` | 只追加；价格仅 effective_to 可受控关闭 |
| 历史价格点事实 | `legacy_price_observations` | 只追加，不参与运行时选价 |
| 配置审计 | `config_change_audit` | 只追加 |
| 迁移控制 | `backfill_runs`、`migration_source_map`、`migration_exceptions` | 可重复执行、可核对、可恢复 |
| 遗留兼容 | `request_logs`、`usage_events`、`model_aliases`、`model_prices` | 迁移期只读，验证后收缩 |
| 派生读模型 | Admin 聚合、Dashboard | 可从事实表重建 |

## 4. 逻辑数据模型

以下是逻辑设计，最终物理表名和 DDL 需在迁移审查中确认。

### 4.1 `requests`

请求级当前状态。

建议字段：

- `request_id UUID PRIMARY KEY`
- `tenant_id TEXT NOT NULL`
- `user_id TEXT NOT NULL`
- `api_key_id TEXT NOT NULL`
- `request_fingerprint CHAR(64) NOT NULL`
- `requested_model TEXT NOT NULL`
- `final_attempt_id UUID NULL`
- `status TEXT NOT NULL`
- `stream BOOLEAN NOT NULL`
- `http_status INTEGER NULL`
- `latency_ms INTEGER NULL`
- `first_token_latency_ms INTEGER NULL`
- `delivery_status TEXT NOT NULL DEFAULT 'pending'`
- `error_type TEXT NULL`
- `error_code TEXT NULL`
- `owner_id TEXT NOT NULL`
- `lease_expires_at TIMESTAMPTZ NOT NULL`
- `fencing_token BIGINT NOT NULL DEFAULT 1`
- `aggregate_version BIGINT NOT NULL DEFAULT 0`
- `heartbeat_at TIMESTAMPTZ NOT NULL`
- `response_replay_status TEXT NULL`
- `response_snapshot JSONB NULL`
- `response_snapshot_expires_at TIMESTAMPTZ NULL`
- `legacy_status TEXT NULL`
- `outcome_confidence TEXT NOT NULL DEFAULT 'confirmed'`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `started_at TIMESTAMPTZ NULL`
- `finished_at TIMESTAMPTZ NULL`

请求状态：

- 运行时：`accepted`、`running`、`succeeded`、`failed`、`cancelled`。
- 仅历史迁移：`legacy_uncertain`。

建议约束：

- `UNIQUE (request_id, tenant_id)`。
- `final_attempt_id` 通过复合外键 `(final_attempt_id, request_id)` 引用 `request_attempts(attempt_id, request_id)`；该外键在两表创建后以 NOT VALID 添加并验证。
- `delivery_status`：`pending`、`delivered`、`failed`、`not_applicable`。
- 状态、HTTP 状态、延迟、幂等状态和置信度 CHECK。
- `finished_at` 与终态一致；legacy_uncertain 允许 finished_at=NULL。
- `outcome_confidence`：`confirmed`、`legacy_uncertain`、`outcome_unknown`。
- `response_replay_status`：`stored`、`not_stored`、`stream`、`too_large`、`expired`。
- `aggregate_version` 在锁定请求行后递增，作为 request_events 版本。
- Provider 和上游模型由 final_attempt_id 派生。

### 4.2 `request_attempts`

每次上游调用的当前状态。租约权威在请求表。

建议字段：

- `attempt_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL`
- `tenant_id TEXT NOT NULL`
- `attempt_no INTEGER NOT NULL CHECK (attempt_no > 0)`
- `model_id TEXT NOT NULL`
- `provider_id TEXT NOT NULL`
- `provider_model_id UUID NOT NULL`
- `provider_name TEXT NOT NULL`
- `model_alias TEXT NOT NULL`
- `upstream_model TEXT NOT NULL`
- `base_url_snapshot TEXT NOT NULL`
- `credential_ref_snapshot TEXT NOT NULL`
- `routing_version_id UUID NULL`
- `routing_config_id UUID NULL`
- `routing_version INTEGER NULL`
- `routing_decision JSONB NOT NULL`
- `routing_snapshot JSONB NULL`
- `routing_snapshot_hash CHAR(64) NULL`
- `price_version_id UUID NULL`
- `pricing_scope_key TEXT NULL`
- `price_snapshot JSONB NULL`
- `price_snapshot_hash CHAR(64) NULL`
- `snapshot_confidence TEXT NOT NULL DEFAULT 'confirmed'`
- `status TEXT NOT NULL`
- `http_status INTEGER NULL`
- `latency_ms INTEGER NULL`
- `first_token_latency_ms INTEGER NULL`
- `downstream_output_started_at TIMESTAMPTZ NULL`
- `output_may_have_started BOOLEAN NOT NULL DEFAULT FALSE`
- `error_type TEXT NULL`
- `error_code TEXT NULL`
- `fencing_token BIGINT NOT NULL`
- `aggregate_version BIGINT NOT NULL DEFAULT 0`
- `started_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `finished_at TIMESTAMPTZ NULL`

运行时 attempt 状态：`started`、`succeeded`、`failed`、`cancelled`、`abandoned`。仅迁移可写：`legacy_uncertain`。

建议约束：

- `UNIQUE (request_id, attempt_no)`。
- `UNIQUE (request_id, attempt_id)`。
- `UNIQUE (attempt_id, request_id)`。
- `UNIQUE (attempt_id, tenant_id)`。
- `UNIQUE (attempt_id, price_version_id, pricing_scope_key)`。
- 复合外键 `(request_id, tenant_id)` 引用 `requests(request_id, tenant_id)`。
- 复合外键 `(provider_model_id, provider_id)` 引用 `provider_models(id, provider_id)`。
- 复合外键 `(provider_model_id, model_id)` 引用 `provider_models(id, model_id)`。
- 复合外键 `(routing_version_id, routing_config_id, routing_version, model_id, provider_model_id, provider_id)` 引用 routing_versions 对应六列唯一键。
- 复合外键 `(price_version_id, pricing_scope_key)` 引用 model_price_versions(id, pricing_scope_key)。
- model_id、provider_model_id、provider_id 对 runtime 和 legacy 均非空；可空路由引用列 routing_version_id、routing_config_id、routing_version、routing_snapshot、routing_snapshot_hash 在 runtime 必须全部非空，在 legacy 必须全部为空。
- price_version_id 与 pricing_scope_key 必须同时为空或同时非空。
- routing_snapshot 必须与 routing_versions.snapshot 完全一致，routing_snapshot_hash 必须等于版本行哈希；price_snapshot 必须与价格版本 snapshot 完全一致，price_snapshot_hash 必须相等，通过触发器校验。
- attempt 终态不可覆盖。
- `output_may_have_started=TRUE` 时禁止进入 abandoned。
- `output_may_have_started` 与 downstream_output_started_at 必须同时为空或同时非空。
- started attempt 的 fencing token 必须等于请求当前 token；终态 attempt 保留终止时 token。通过 deferred constraint trigger 在提交时校验。
- `aggregate_version` 在锁定 attempt 行后递增，作为 attempt_events 版本。
- `snapshot_confidence`：`confirmed`、`legacy`。

### 4.3 `request_events`

- `event_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL REFERENCES requests(request_id)`
- `aggregate_version BIGINT NOT NULL`
- `event_type TEXT NOT NULL`
- `from_status TEXT NULL`
- `to_status TEXT NOT NULL`
- `error_type TEXT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- `UNIQUE (request_id, aggregate_version)`。
- 事件类型与前后状态匹配第 8 节矩阵。
- 触发器校验 aggregate_version 等于请求当前版本。
- 只追加，禁止更新和删除。

### 4.4 `attempt_events`

- `event_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL`
- `attempt_id UUID NOT NULL`
- `aggregate_version BIGINT NOT NULL`
- `event_type TEXT NOT NULL`
- `from_status TEXT NULL`
- `to_status TEXT NOT NULL`
- `error_type TEXT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- 复合外键 `(request_id, attempt_id)` 引用 `request_attempts(request_id, attempt_id)`。
- `UNIQUE (attempt_id, aggregate_version)`。
- 事件类型和前后状态匹配第 8 节矩阵。
- 触发器校验 aggregate_version 等于 attempt 当前版本。
- 只追加，禁止更新和删除。

### 4.5 `request_diagnostics`

- `diagnostic_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL`
- `attempt_id UUID NULL`
- `diagnostic_type TEXT NOT NULL`
- `owner_id TEXT NULL`
- `fencing_token BIGINT NULL`
- `detail JSONB NOT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

记录迟到、重复、stale observation 和 fencing 冲突，不改变状态。

### 4.6 `usage_observations`

原始 Usage 的持久化观察记录。

建议字段：

- `observation_id UUID PRIMARY KEY`
- `observation_seq BIGINT GENERATED ALWAYS AS IDENTITY`
- `request_id UUID NOT NULL`
- `attempt_id UUID NOT NULL`
- `raw_payload TEXT NOT NULL`
- `raw_usage JSONB NULL`
- `payload_hash CHAR(64) NOT NULL`
- `validation_status TEXT NOT NULL CHECK (validation_status IN ('valid','invalid','partial'))`
- `observed_at TIMESTAMPTZ NOT NULL DEFAULT now()`

建议约束：

- `observation_id` 在写库前生成；提交结果不确定时用同一 ID 查询或重试。
- `UNIQUE (observation_id, request_id, attempt_id)`。
- `UNIQUE (observation_id, observation_seq)`。
- 复合外键 `(request_id, attempt_id)` 引用 `request_attempts(request_id, attempt_id)`。
- `UNIQUE (attempt_id, payload_hash)`。
- 无效 JSON 保存 raw_payload，raw_usage=NULL，validation_status=invalid。
- 只追加，不更新或删除。
- observation_seq 是分配顺序，不是提交顺序；低序号晚提交按 stale 处理。

### 4.7 `usage_observation_state`

- `observation_id UUID PRIMARY KEY REFERENCES usage_observations(observation_id)`
- `status TEXT NOT NULL CHECK (status IN ('pending','confirmed','stale','failed_retryable','exhausted','manual_review'))`
- `fact_event_id UUID NULL`
- `retry_count INTEGER NOT NULL DEFAULT 0`
- `next_retry_at TIMESTAMPTZ NULL`
- `processed_at TIMESTAMPTZ NULL`
- `last_error TEXT NULL`

约束：

- 初始 pending 与观察同一事务写入。
- `UNIQUE (fact_event_id, observation_id)`，其中 fact_event_id 非 null。
- 复合外键 `(fact_event_id, observation_id)` 引用 usage_facts(event_id, source_observation_id)。
- confirmed 必须指向对应 fact；stale 为终态。
- failed_retryable 按有限策略重试；超过阈值转 exhausted/manual_review。

### 4.8 `usage_facts`

不可变 Usage 事实内容。

建议字段：

- `event_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL`
- `attempt_id UUID NOT NULL`
- `tenant_id TEXT NOT NULL`
- `event_type TEXT NOT NULL DEFAULT 'llm_call'`
- `revision INTEGER NOT NULL CHECK (revision > 0)`
- `supersedes_event_id UUID NULL`
- `source_observation_id UUID NULL`
- `source_observation_seq BIGINT NULL`
- `correction_reason TEXT NULL`
- `correction_actor TEXT NULL`
- `usage_status TEXT NOT NULL CHECK (usage_status IN ('actual','estimated','unknown','invalid'))`
- `usage_completeness TEXT NOT NULL CHECK (usage_completeness IN ('complete','partial','unknown'))`
- `usage_details JSONB NOT NULL`
- `usage_origin TEXT NULL`
- `input_tokens BIGINT NULL CHECK (input_tokens >= 0)`
- `output_tokens BIGINT NULL CHECK (output_tokens >= 0)`
- `cached_tokens BIGINT NULL CHECK (cached_tokens >= 0)`
- `reasoning_tokens BIGINT NULL CHECK (reasoning_tokens >= 0)`
- `price_version_id UUID NULL`
- `pricing_scope_key TEXT NULL`
- `price_snapshot JSONB NULL`
- `price_snapshot_hash CHAR(64) NULL`
- `currency TEXT NULL`
- `cost_amount NUMERIC(28,12) NULL`
- `sell_amount NUMERIC(28,12) NULL`
- `pricing_status TEXT NOT NULL CHECK (pricing_status IN ('snapshot_present','missing','not_evaluated'))`
- `observed_at TIMESTAMPTZ NULL`
- `confirmed_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `schema_version INTEGER NOT NULL`
- `legacy_source_event_id UUID NULL`
- `legacy_uncertain BOOLEAN NOT NULL DEFAULT FALSE`

建议约束：

- `UNIQUE (request_id, attempt_id, event_type, revision)`。
- `UNIQUE (event_id, request_id, attempt_id, event_type)`。
- `UNIQUE (event_id, source_observation_id)`。
- 部分唯一索引：`UNIQUE (request_id, attempt_id, event_type) WHERE supersedes_event_id IS NULL`。
- `UNIQUE (source_observation_id)`，其中非 null。
- `UNIQUE (supersedes_event_id)`，其中非 null。
- 复合外键 `(request_id, attempt_id)` 引用 `request_attempts(request_id, attempt_id)`。
- 复合外键 `(request_id, tenant_id)` 引用 `requests(request_id, tenant_id)`。
- 复合外键 `(supersedes_event_id, request_id, attempt_id, event_type)` 引用 `usage_facts(event_id, request_id, attempt_id, event_type)`。
- 复合外键 `(source_observation_id, request_id, attempt_id)` 引用 `usage_observations(observation_id, request_id, attempt_id)`。
- 复合外键 `(source_observation_id, source_observation_seq)` 引用 `usage_observations(observation_id, observation_seq)`。
- 复合外键 `(attempt_id, price_version_id, pricing_scope_key)` 引用 `request_attempts(attempt_id, price_version_id, pricing_scope_key)`。
- `usage_details` 必须是 JSON object。
- Token 字段为 null 或非负整数。
- actual/estimated 仅允许 complete/partial；unknown/invalid 仅允许 unknown。
- actual/estimated+complete 要求 input_tokens、output_tokens 非 null；partial 至少一个已识别 Token 非 null。
- unknown/invalid 的所有 Token 字段必须为 null。
- estimated 必须提供 usage_origin；actual 的 usage_origin 可为 upstream 或 null。
- `supersedes_event_id IS NULL` 或 correction_reason、correction_actor 均非 null。
- `pricing_status='snapshot_present'` 时必须有价格版本、scope、快照和哈希；`missing/not_evaluated` 时价格版本、scope、快照、哈希和币种必须全部为空。
- price_snapshot 必须与对应 attempt 的 price_snapshot 完全一致，price_snapshot_hash 必须相等，通过触发器校验。
- M1 的 cost_amount、sell_amount 必须为 NULL。
- 事实内容只追加，不更新或删除。

### 4.9 `usage_current`

受控的当前 Usage 链头投影。

- `request_id UUID NOT NULL`
- `attempt_id UUID NOT NULL`
- `event_type TEXT NOT NULL`
- `event_id UUID NOT NULL REFERENCES usage_facts(event_id)`
- `updated_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- `PRIMARY KEY (request_id, attempt_id, event_type)`。
- 复合外键 `(event_id, request_id, attempt_id, event_type)` 引用 usage_facts 唯一键。
- 触发器验证 event_id 是链头。
- 投影更新与 fact 插入在同一事务中完成。

### 4.10 幂等记录与执行代际

#### `idempotency_records`

- `idempotency_record_id UUID PRIMARY KEY`
- `tenant_id TEXT NOT NULL`
- `api_key_id TEXT NOT NULL`
- `idempotency_key TEXT NOT NULL`
- `request_fingerprint CHAR(64) NOT NULL`
- `fingerprint_version INTEGER NOT NULL`
- `state TEXT NOT NULL CHECK (state IN ('processing','succeeded','failed','cancelled','retryable','recovery_pending'))`
- `upstream_outcome TEXT NOT NULL DEFAULT 'unknown' CHECK (upstream_outcome IN ('unknown','succeeded','failed','cancelled'))`
- `platform_outcome TEXT NOT NULL DEFAULT 'unknown' CHECK (platform_outcome IN ('unknown','succeeded','failed','cancelled'))`
- `replay_status TEXT NOT NULL DEFAULT 'not_replayable' CHECK (replay_status IN ('not_replayable','stored','stream','expired'))`
- `current_execution_id UUID NULL`
- `retry_count INTEGER NOT NULL DEFAULT 0`
- `next_retry_at TIMESTAMPTZ NULL`
- `expires_at TIMESTAMPTZ NOT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `updated_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- `UNIQUE (tenant_id, api_key_id, idempotency_key)`。
- `current_execution_id` 通过延迟外键引用 idempotency_executions(execution_id)。
- `retry_count >= 0`，`next_retry_at` 与 `expires_at` 必须符合状态约束。
- 过期记录不复用：返回 `409 idempotency_expired`，调用方必须使用新键。
- 独立幂等 TTL 扫描锁定 record/execution，将 recovery_pending 转为 failed/recovery_expired，并将 upstream_outcome、platform_outcome、replay_status 保留为独立事实；不得把 request 从 failed 改为 succeeded。
- processing 过期先进入 recovery_pending，再由同一扫描按 TTL 终态化；不得自动新建。
- 相同键不同摘要返回 conflict。

#### `idempotency_executions`

- `execution_id UUID PRIMARY KEY`
- `idempotency_record_id UUID NOT NULL REFERENCES idempotency_records(idempotency_record_id)`
- `request_id UUID NOT NULL REFERENCES requests(request_id)`
- `execution_no INTEGER NOT NULL`
- `state TEXT NOT NULL CHECK (state IN ('processing','succeeded','failed','cancelled','recovery_pending'))`
- `started_at TIMESTAMPTZ NOT NULL DEFAULT now()`
- `finished_at TIMESTAMPTZ NULL`

约束：

- `UNIQUE (idempotency_record_id, execution_no)`。
- `UNIQUE (request_id)`。
- requests 增加 `UNIQUE (request_id, tenant_id, api_key_id)`；execution 保存 tenant_id/api_key_id，并以 `(request_id, tenant_id, api_key_id)` 复合外键引用 requests。
- 部分唯一索引：同一 idempotency_record_id 最多一个 processing/recovery_pending execution。
- 每次 retryable 重试创建新 request_id 和新 execution，旧请求保持终态。
- execution、request、accepted 事件、record 的 current_execution_id/state 在同一事务中创建。

### 4.11 Provider 与路由

#### `providers`

- `id TEXT PRIMARY KEY`
- `name TEXT NOT NULL UNIQUE`
- `base_url TEXT NULL`
- `credential_ref TEXT NULL`
- `enabled BOOLEAN NOT NULL`
- `health_status TEXT NOT NULL`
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
- `version INTEGER NOT NULL DEFAULT 1`
- 复合外键 `(provider_model_id, model_id)` 引用 `provider_models(id, model_id)`
- `UNIQUE (model_id, provider_model_id)`
- `UNIQUE (id, model_id, provider_model_id)`
- 每个 model 最多一个默认渠道

#### `routing_versions`

不可变路由版本快照。

- `id UUID PRIMARY KEY`
- `routing_config_id UUID NOT NULL`
- `model_id TEXT NOT NULL`
- `provider_model_id UUID NOT NULL`
- `provider_id TEXT NOT NULL`
- `upstream_model TEXT NOT NULL`
- `base_url TEXT NOT NULL`
- `credential_ref TEXT NOT NULL`
- `priority INTEGER NOT NULL`
- `is_default BOOLEAN NOT NULL`
- `version INTEGER NOT NULL`
- `snapshot JSONB NOT NULL`
- `snapshot_hash CHAR(64) NOT NULL`
- `canonical_schema_version INTEGER NOT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- `UNIQUE (routing_config_id, version)`。
- `UNIQUE (id, routing_config_id, version, model_id, provider_model_id, provider_id)`。
- snapshot 必须包含 routing_config_id、version、model_id、provider_model_id、provider_id、upstream_model、base_url、credential_ref、priority、is_default。
- 插入/更新触发器由权威列重建 snapshot，逐字段校验 JSON 与列一致，并由数据库重算 snapshot_hash；canonical_schema_version 固定算法版本。
- snapshot_hash 由固定版本 canonical_jsonb_sha256(snapshot) 生成，canonical_jsonb 对对象键排序、保留明确 null、数组保序。
- 复合外键 `(routing_config_id, model_id, provider_model_id)` 引用 routing_configs 唯一键。
- 复合外键 `(provider_model_id, model_id)` 和 `(provider_model_id, provider_id)` 引用 provider_models。
- 只追加，配置变更同事务写新版本和审计。

路由算法：

1. 从不可变 routing_versions 读取候选，并结合当前启用/健康状态过滤。
2. 若存在默认渠道，优先选择默认渠道。
3. 否则按 priority 升序，同优先级按 provider_model_id 升序。
4. create_attempt 在同一事务绑定选中的 routing_version 行，routing_decision 必须由该版本快照生成，不重新读取不同代际。
5. Failover 仅在 output_may_have_started=FALSE 且尝试次数未超过上限时发生。

### 4.12 `model_price_versions`

不可变费率内容；仅 effective_to 可受控关闭。

建议字段：

- `id UUID PRIMARY KEY`
- `model_id TEXT NOT NULL REFERENCES models(id)`
- `provider_model_id UUID NULL`
- `pricing_scope_key TEXT GENERATED ALWAYS AS (immutable_scope_function(model_id, provider_model_id)) STORED`
- `version INTEGER NOT NULL`
- `cost_input_price NUMERIC(28,12) NULL CHECK (cost_input_price >= 0)`
- `cost_output_price NUMERIC(28,12) NULL CHECK (cost_output_price >= 0)`
- `cost_cached_input_price NUMERIC(28,12) NULL CHECK (cost_cached_input_price >= 0)`
- `cost_reasoning_output_price NUMERIC(28,12) NULL CHECK (cost_reasoning_output_price >= 0)`
- `sell_input_price NUMERIC(28,12) NULL CHECK (sell_input_price >= 0)`
- `sell_output_price NUMERIC(28,12) NULL CHECK (sell_output_price >= 0)`
- `sell_cached_input_price NUMERIC(28,12) NULL CHECK (sell_cached_input_price >= 0)`
- `sell_reasoning_output_price NUMERIC(28,12) NULL CHECK (sell_reasoning_output_price >= 0)`
- `unit TEXT NOT NULL`
- `currency TEXT NOT NULL`
- `precision_scale INTEGER NULL CHECK (precision_scale BETWEEN 0 AND 12)`
- `rounding_mode TEXT NULL`
- `rate_metadata_status TEXT NOT NULL CHECK (rate_metadata_status IN ('specified','unspecified'))`
- `snapshot JSONB NOT NULL`
- `snapshot_hash CHAR(64) NOT NULL`
- `effective_from TIMESTAMPTZ NOT NULL`
- `effective_to TIMESTAMPTZ NULL`
- `created_by TEXT NOT NULL`
- `change_reason TEXT NOT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

约束：

- `UNIQUE (id, pricing_scope_key)`。
- snapshot 必须包含全部费率、unit、currency、precision_scale、rounding_mode、rate_metadata_status、model_id、provider_model_id、pricing_scope_key、version、effective_from/to。
- 插入/更新触发器由权威列重建 snapshot，逐字段校验 JSON 与列一致，并由数据库重算 snapshot_hash；canonical_schema_version 固定算法版本。
- snapshot_hash 由固定版本 canonical_jsonb_sha256(snapshot) 生成；canonical_jsonb 对对象键排序、保留明确 null、数组保序。
- 复合外键 `(provider_model_id, model_id)` 引用 `provider_models(id, model_id)`；model_id 同时保留直接外键。
- 两个部分唯一索引分别约束 provider_model_id 为 null 和非 null 的 `(pricing_scope_key, version)`。
- `effective_to IS NULL OR effective_to > effective_from`。
- 半开区间 `[effective_from, effective_to)`。
- 使用 btree_gist 排除约束禁止同 scope 区间重叠。
- 费率字段和 snapshot 创建后不可更新；关闭旧版本只允许更新 effective_to，必须与审计同事务。snapshot 表示绑定时的不可变价格事实，不随关闭更新。
- create_attempt 绑定价格和价格关闭必须获取同一 pricing_scope_key 事务级 advisory lock；关闭触发器在锁内重查 attempt。
- effective_to 必须大于该 scope 所有已绑定 attempt 的最大 started_at，通过触发器校验。
- 至少一个成本费率或销售费率非 null。
- rate_metadata_status=unspecified 时 precision_scale、rounding_mode 必须为 null；specified 时二者非 null。
- 价格选择 precedence：优先选择 attempt 开始时间有效的精确 provider_model 价格；若不存在有效精确价格，则选择同时间有效的模型级默认价格；两者都没有则 missing。
- 价格按 attempt 在路由确定后、上游调用前绑定，并保存快照。
- create_attempt 存储过程先获取 pricing_scope_key advisory lock，再验证 started_at 位于绑定价格区间内；started_at 创建后不可更新。
- 长请求保留绑定版本；最终确认复用 create_attempt 已验证的绑定，不要求旧版本仍为当前有效版本。

### 4.13 `legacy_price_observations`

- `observation_id UUID PRIMARY KEY`
- `legacy_price_id BIGINT NOT NULL`
- `model_alias TEXT NOT NULL`
- `raw_prices JSONB NOT NULL`
- `currency TEXT NOT NULL`
- `effective_from TIMESTAMPTZ NOT NULL`
- `rate_metadata_status TEXT NOT NULL`
- `migration_run_id UUID NOT NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

该表只保存历史点事实，不包含 effective_to，不参与运行时价格选择。

### 4.14 `config_change_audit`

- `audit_id UUID PRIMARY KEY`
- `config_type TEXT NOT NULL`
- `config_id TEXT NOT NULL`
- `action TEXT NOT NULL`
- `actor TEXT NOT NULL`
- `reason TEXT NOT NULL`
- `before_value JSONB NULL`
- `after_value JSONB NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

Provider、路由和价格变更同事务写审计。审计表只追加，通过权限或触发器禁止更新和删除。routing_configs、provider_models、models、providers 的身份列不可更新；变更创建新 ID/新版本，删除采用停用或限制，不得级联改写历史版本。

### 4.15 `recovery_audit`

- `audit_id UUID PRIMARY KEY`
- `request_id UUID NOT NULL`
- `idempotency_record_id UUID NULL`
- `action TEXT NOT NULL`
- `actor TEXT NOT NULL`
- `reason TEXT NOT NULL`
- `before_state JSONB NOT NULL`
- `after_state JSONB NOT NULL`
- `evidence JSONB NULL`
- `created_at TIMESTAMPTZ NOT NULL DEFAULT now()`

人工恢复、TTL 终态转换和事实纠正必须在同一事务写审计；表只追加，通过权限或触发器禁止更新和删除。

### 4.16 迁移控制表

- `backfill_runs`：run_id、watermark、开始/结束时间、状态、统计。
- `migration_source_map`：source_type、source_id、target_type、target_id、run_id，唯一键为 `(source_type, source_id, target_type)`。
- `migration_exceptions`：exception_id、source_type、source_id、reason、raw_payload、status、resolved_by、resolution、run_id。

异常状态：`open`、`resolved`、`accepted`。Switch 前不得存在未处理的 blocking exception。

## 5. 幂等设计

### 5.1 内部幂等

- 当前 Usage 投影主键：`(request_id, attempt_id, event_type)`。
- Usage revision：`UNIQUE (request_id, attempt_id, event_type, revision)`。
- 观察记录：`UNIQUE (attempt_id, payload_hash)`。
- 观察确认：`UNIQUE (source_observation_id)`。
- attempt：`UNIQUE (request_id, attempt_no)`。
- 最终事务使用请求行锁、fencing token、租约检查和精确终态条件更新。

### 5.2 统一 Usage 终态化操作

所有终态路径调用 `finalize_attempt_usage(request_id, attempt_id)`：

1. 锁定 request 和 attempt，校验二者已终态或将在同一事务进入终态。
2. 若 usage_current 已存在，直接复用。
3. 读取该 attempt 全部观察，优先选择 observation_seq 最高的 valid/partial 观察；只有不存在 valid/partial 时才选择最新 invalid 观察。
4. 无任何观察：创建 unknown root，source_observation_id/seq 为 null。
5. 仅有 invalid 观察：创建 invalid root，关联最高序号 invalid 观察；较低序号 valid 观察不存在时才适用。
6. 存在 valid/partial 观察：调用 confirm_usage_observation 创建 actual root；较新 invalid 观察随后标记 stale。
7. 提交 fact、current 和 observation_state。

### 5.3 统一观察确认操作

`confirm_usage_observation(observation_id)` 只允许终态 request/attempt：

1. 锁定 request，再锁定 attempt。
2. 校验 request.status 和 attempt.status 均为终态。
3. 锁定 usage_observation_state。
4. 若 confirmed，返回已有 fact；若 stale，直接返回。
5. 校验观察归属和序号。
6. 读取 usage_current 链头。
7. 无链头：创建 revision 1 root；invalid 观察创建 invalid root，valid/partial 观察创建 actual root。
8. 有链头且观察为 invalid：标记 stale，不覆盖 current。
9. 有链头且观察为 valid/partial：令 head_seq=COALESCE(current.source_observation_seq, 0)；观察序号大于 head_seq 时创建 revision+1，supersedes 当前头，更新 current；否则标记 stale。
10. 提交 fact、current 和 observation_state。

最终事务和独立扫描调用同一操作。扫描只选择终态 request/attempt 的 pending 观察；非终态观察等待最终化或租约恢复。

### 5.4 客户端幂等（待批准）

- 作用域：`tenant_id + api_key_id + idempotency_key`。
- 建议参数：键最长 128 字符，记录 TTL 24 小时，retryable 最多 3 次，退避 1/5/30 秒；均需 API 批准。
- 摘要算法固定版本并存储 fingerprint_version。
- 幂等检查早于别名和路由查询。
- 相同键、相同摘要：
  - processing 且租约有效：`409 request_in_progress`。
  - processing 且租约过期：`409 request_recovery_pending`。
  - succeeded 且非流式快照可用：返回快照，标记 Idempotent-Replay: true。
  - succeeded 但流式或快照不可用：`409 idempotency_result_not_replayable`。
  - failed/cancelled：返回存储错误元数据，不重新调用上游。
  - retryable：在预算内创建新 execution 和新 request_id，旧请求保持终态。
  - recovery_pending：不重新执行，等待恢复或人工处理。
  - expired：返回 `409 idempotency_expired`，不重新执行。
- 相同键、不同摘要：`409 idempotency_conflict`。
- 并发相同键插入只捕获指定唯一约束冲突，读取现有记录并比较摘要。
- retryable claim 事务：锁定 idempotency record，校验 state=retryable、retry_count<上限、now>=next_retry_at、未过期；原子递增 retry_count 和 execution_no；同事务创建 request、execution 和 accepted 事件；更新 current_execution_id 和 state=processing。并发 claim 只有一个成功。
- 未提供键：生成新 request_id，内部事实写入仍幂等。
- 响应快照仅用于非流式，有大小和保留期限限制；response_snapshot_expires_at 与快照同事务写入，过期后 response_replay_status=expired。

### 5.5 统一幂等终态化

所有 request 终态事务调用 `finalize_idempotency(request_id)`：

- 平台请求 succeeded：execution/record=succeeded；流式 replay_status=stream，非流式成功快照 replay_status=stored。
- 平台请求 cancelled：execution/record=cancelled。
- 平台请求 failed：上游调用前失败且预算内→record=retryable；否则 execution/record=failed。
- 上游已调用或结果不确定：execution/record=recovery_pending，等待恢复或人工处理。
- upstream_outcome、platform_outcome、replay_status 分别记录，不得用 record=succeeded 代替 request 终态或上游结果。
- 非流式成功快照、request 终态、Usage 和幂等终态同事务提交。
- 没有幂等记录的请求不创建记录。
- 恢复扫描调用同一操作，确保流式、失败和崩溃路径不会遗留 processing。

## 6. 租约、fencing 与恢复

### 6.1 租约权威与本地 fencing

- 请求表是租约和 fencing token 的唯一权威。
- attempt 只复制请求 fencing token。
- owner 发起的请求/attempt 生命周期写必须同时校验 fencing token 和 `lease_expires_at > now()`。
- 受限恢复过程是例外：锁定请求后验证旧 token 匹配且旧租约已过期，递增 token，再以恢复权限终止请求和 attempt；它不要求新租约有效，但必须证明旧租约确实过期。
- 已终态 request/attempt 的 Usage 确认写只校验终态、观察归属、链头和序号，由受限存储过程执行，不要求原 owner 租约仍有效。
- owner 成功获得或续租后维护本地单调时钟 deadline，取数据库租约到期时间减去安全余量。
- 下游写入与 watchdog 共用原子 fencing gate；watchdog 到期后关闭 gate、取消上游 context，并强制关闭下游连接。
- 下游连接设置写 deadline，最大在途写时间不得超过安全余量；watchdog 到期后已在途的 Write 通过连接关闭终止，不承诺撤回已写入字节。
- 每次写入前检查 gate 和 deadline；gate 只防止新写开始，连接关闭和写 deadline 处理在途 I/O。
- 写 HTTP/SSE 状态头之前持久化 output_may_have_started。
- 数据库 fencing 保护状态更新，本地 fencing 保护上下游副作用，两者不可互相替代。

### 6.2 恢复扫描

- 扫描 accepted 和 running 请求。
- 只回收 `lease_expires_at < now()` 的请求。
- 恢复事务锁定请求，递增请求 fencing token，并同步递增所有 started attempt 的 fencing token；终态 attempt 保留终止时 token。旧 owner 后续操作全部拒绝。
- accepted 未创建 attempt：请求 failed，error_type=`request_interrupted`。
- running：在同一事务内将该请求所有 started attempt 按合法规则终止，再终止请求。
- attempt 未开始输出：可标记 abandoned。
- output_may_have_started=TRUE：不得 abandoned，请求 failed，error_type=`outcome_unknown_after_crash`。
- 请求和 attempt 进入终态后，调用 finalize_attempt_usage。
- 同一恢复事务调用 finalize_idempotency：succeeded→succeeded，cancelled→cancelled，上游调用前失败→retryable（预算内）或 failed，上游已调用或结果不确定→recovery_pending。
- recovery_pending 的人工恢复只更新幂等控制和审计，不把已终态 request 从 failed 改为 succeeded；平台结果保持原终态，上游结果单独记录。
- 独立幂等 TTL 扫描将 recovery_pending 转为 failed/recovery_expired，不自动重放，并同事务写 recovery_audit；人工恢复同样写审计。
- 历史迁移的 legacy_uncertain attempt 视为已终态，不创建幂等记录。

### 6.3 未确认观察扫描

- 只扫描终态 request/attempt 的 pending 或 failed_retryable 观察。
- 调用 confirm_usage_observation。
- 无效观察仅在无 current 时生成 invalid root；已有 current 后到达的无效观察标记 stale，不覆盖 current。
- stale 为终态；failed_retryable 超过阈值转 exhausted/manual_review。
- 独立对账扫描查找“终态 attempt 无 usage_current”的缺口，调用 finalize_attempt_usage 修复；不得静默忽略。
- 观察写入失败、未确认积压、current 缺口和迟到确认失败必须有指标和告警。

### 6.4 锁顺序

1. 锁定 request 行。
2. 按 attempt_no 升序锁定相关 attempt 行。
3. 锁定 usage_observation_state。
4. 按稳定 ID 锁定 Usage 链和 current。
5. 按稳定 ID 锁定价格版本行（只读快照已存在时不重复锁定）。
6. 更新状态、写事件、确认 Usage、更新 current。
7. 提交。

心跳、输出标记、attempt 创建、恢复和观察确认遵循同一顺序。外键键共享锁纳入死锁分析。死锁、锁超时和序列化失败整事务重试。

## 7. 事务边界

### 7.1 attempt 创建

统一事务 `create_attempt`：

1. 锁定 request。
2. 校验 fencing token 和租约未过期。
3. 若 request 为 accepted 且无 attempt：创建第一个 started attempt，同事务将 request 改为 running，递增请求版本，写 request.running 事件。
4. 若 request 为 running：要求无 started attempt、前一 attempt 已终态且属于可 failover 错误、所有 attempt 的 output_may_have_started=FALSE、attempt_no=max+1 且未超过上限。
5. 若 request 已终态：拒绝并写 diagnostic。
6. 绑定路由版本和价格快照，写 attempt.started 事件。
7. 更新 final_attempt_id 为最新 attempt。
8. 提交。

### 7.2 非流式

1. 事务 A：幂等检查、创建 requests(accepted)、写请求事件。
2. 事务 B：调用 create_attempt。
3. 事务外调用上游。
4. 收到 Usage 后，使用脱离客户端取消的有界上下文执行事务 C：写 observation 和 pending state；提交结果不确定时用同一 observation_id 查询或重试。
5. 事务 D：锁定请求和 attempt，校验 fencing 和租约，更新终态，写事件，调用 finalize_attempt_usage；非流式成功时同事务写入 response_snapshot、delivery_status=pending、idempotency_execution 终态和 idempotency_record=succeeded，提交。
6. 响应写入成功后通过终态专用受限过程更新 delivery_status=delivered；写失败更新 failed 并写 diagnostic。该过程校验 fencing token，允许 pending→delivered/failed 单向迁移，不要求活跃租约，不改变已确认上游结果。

### 7.3 流式

1. 同非流式创建请求和 attempt。
2. 首次下游写头前，锁定请求并校验 fencing/租约，设置 output_may_have_started=TRUE 和 downstream_output_started_at，提交后写头。
3. 事务外建立上游流并逐块转发；每次写入前检查 fencing gate。
4. 收到 Usage 后，使用脱离客户端取消的有界上下文立即写 observation 和 pending state。
5. 区分正常 EOF、上游错误、客户端取消、下游写失败。
6. 使用有界后台上下文执行最终事务。
7. 最终事务锁定请求和 attempt，校验 fencing/租约，调用 finalize_attempt_usage，重复完成不得覆盖终态。

### 7.4 并发控制

- 请求最终化使用 SELECT ... FOR UPDATE。
- attempt 创建必须锁定请求，防止终态后出现新 attempt。
- 状态更新匹配第 8 节精确迁移。
- 0 行条件更新写 request_diagnostics，不写合法状态事件。
- 请求终态前，同一事务检查所有 attempt 已终态。
- 隔离级别建议 READ COMMITTED，通过行锁、唯一约束和条件更新保证正确性。
- 事务超时、锁等待超时和有限重试在实现设计中明确。

## 8. 状态机

### 8.1 请求合法迁移

| 当前状态 | 允许目标 | 条件 |
|---|---|---|
| `accepted` | `running` | 首个 attempt 在同一事务创建 |
| `accepted` | `failed` | 上游调用前失败或恢复中断 |
| `accepted` | `cancelled` | 上游调用前取消 |
| `running` | `succeeded` | final attempt 成功，所有 attempt 已终态 |
| `running` | `failed` | 上游、网关或持久化失败 |
| `running` | `cancelled` | 客户端取消 |
| 终态 | 无 | 禁止迁移 |

`legacy_uncertain` 仅由迁移写入。迟到 Usage 确认不改变请求状态。

### 8.2 Attempt 合法迁移

| 当前状态 | 允许目标 | 条件 |
|---|---|---|
| `started` | `succeeded` | 本次上游调用正常完成 |
| `started` | `failed` | 本次调用失败 |
| `started` | `cancelled` | 本次调用被取消 |
| `started` | `abandoned` | output_may_have_started=FALSE 且租约已回收 |
| 终态 | 无 | 禁止迁移 |

`legacy_uncertain` 仅由迁移写入，并视为终态。

事件类型矩阵：

| event_type | from_status | to_status |
|---|---|---|
| `request.accepted` | NULL | `accepted` |
| `request.running` | `accepted` | `running` |
| `request.succeeded` | `running` | `succeeded` |
| `request.failed` | `accepted` 或 `running` | `failed` |
| `request.cancelled` | `accepted` 或 `running` | `cancelled` |
| `attempt.started` | NULL | `started` |
| `attempt.succeeded` | `started` | `succeeded` |
| `attempt.failed` | `started` | `failed` |
| `attempt.cancelled` | `started` | `cancelled` |
| `attempt.abandoned` | `started` | `abandoned` |

迁移导入不写运行时 request_events/attempt_events；由 backfill_runs、migration_source_map 和 migration_exceptions 提供迁移审计，不伪造运行时迁移。

### 8.3 Usage 状态与完整性

| 状态 | 含义 |
|---|---|
| `actual` | 从上游获得可验证的实际 Usage |
| `estimated` | 按明确规则估算，保留估算来源 |
| `unknown` | 没有足够信息 |
| `invalid` | 收到数据但不能作为有效计量事实 |

完整性：

- complete：actual/estimated 且 input_tokens、output_tokens 均非 null。
- partial：actual/estimated，至少一个已识别 Token 非 null，但不满足 complete。
- unknown：unknown/invalid 时必须为 unknown，且 Token 字段全为 null。

Usage 归一化规则：

- 只接受 JSON object；数组、标量和无法解析内容为 invalid。
- Token 字段必须是非负整数；字符串数字、小数、负数和布尔值不自动转换，标记 invalid。
- prompt_tokens→input_tokens，completion_tokens→output_tokens，completion_tokens_details.reasoning_tokens→reasoning_tokens；缓存字段按上游明确语义映射。
- 缺失字段保留 null，不补零；额外字段保留在 usage_details。
- 至少一个已识别 Token 非 null 为 partial；input/output 均非 null 为 complete。
- estimated 必须记录 usage_origin 和估算规则版本。

每个终态 attempt 都必须有 current 链。迟到实际观察可以 supersede unknown/invalid root。

### 8.4 Usage 线性链

- 每条 `(request_id, attempt_id, event_type)` 链只有一个 root。
- revision 从 1 连续递增。
- 每次纠正必须 supersedes 当前链头。
- 一个事实最多一个 successor。
- usage_current 必须指向链头。
- 纠正必须提供 reason 和 actor。
- 通过受限存储过程、deferred constraint trigger、行锁和权限保证 fact/current 同事务一致。
- 重建算法：从唯一 root 沿 supersedes 遍历到无后继节点，该节点即 current。

### 8.5 数据库保障

- 精确迁移矩阵通过 Store 条件更新和触发器保证。
- request_events 与 attempt_events 的类型、前后状态、聚合版本和外键受约束。
- 被拒绝的迟到事件写 request_diagnostics。
- usage_facts、observations、events、audit 只追加；usage_current 和 observation_state 是受控投影/状态。
- 请求终态与所有 attempt 终态的一致性在最终事务中检查。
- deferred constraint trigger 在提交时断言每个终态 attempt 恰有一条 usage_current；修复扫描只能通过统一存储过程补齐。

## 9. 故障与恢复策略

| 故障时点 | 建议行为 |
|---|---|
| 接受请求前数据库不可用 | 返回 503，不调用上游 |
| attempt 记录后数据库不可用 | 上游可能已消耗；最终化失败，记录指标和告警 |
| 收到 Usage 后观察事务未提交 | 不保证事实可恢复；增加观察写入失败指标和告警 |
| 观察已提交、最终事务前崩溃 | 恢复先终止过期请求，再确认观察 |
| 扫描在请求非终态时发现观察 | 跳过，不提交 current |
| 扫描与最终化并发 | 行锁内重查 source_observation_id，已确认则复用 |
| 旧观察迟到 | 标记 stale，不覆盖较新的 current |
| 请求已终态 unknown 后迟到观察 | 追加新 revision，更新 current，不改变请求终态 |
| 非流式最终化失败且尚未响应 | 返回 503；按是否已调用上游映射 retryable/recovery_pending |
| 非流式响应写失败 | 上游结果保持不变，delivery_status=failed，写 diagnostic |
| 流式最终化失败且已开始响应 | 不修改 HTTP 状态；记录错误、告警，保留观察和未完成请求 |
| 客户端取消 | 取消上游，后台有界上下文持久化 cancelled 和 Usage |
| 上游断开 | 请求 failed，error_type 分类，不记录成功 |
| 下游写失败 | 按分类记录 failed 或 cancelled，不记录成功 |
| 本地租约到期 | fencing gate 立即停止下游写入并取消上游 |
| 进程崩溃 | 只回收租约过期请求；fencing 拒绝旧 owner 迟到最终化 |
| 重复完成 | 行锁 + fencing + 租约检查 + 唯一约束，不产生副作用 |
| 提交结果不确定 | 查询 request、attempt、observation 和幂等记录确认，不盲目重放上游 |

## 10. 价格快照与阶段边界

- 费率内容不可变；effective_to 仅受控关闭并审计。
- 价格按 attempt 在路由确定后、上游调用前绑定。
- 精确 provider_model 价格优先，否则模型级默认价格。
- 长请求保留绑定版本；最终确认验证该版本曾在 attempt 开始时间有效。
- 区间不重叠由 btree_gist 排除约束保证。
- pricing_scope_key 由不可变生成函数从 model_id/provider_model_id 产生，禁止手工维护。
- price_snapshot 必须包含 model_id、provider_model_id、version、成本费率、销售费率、单位、币种、精度、舍入规则和生效区间。
- not_evaluated 用于历史数据或尚未接入价格的请求；missing 用于应有价格但未配置的请求。
- M1 只保存版本和快照，不计算 cost_amount/sell_amount，不执行扣费。
- 历史 model_prices 只作为点事实复制到 `legacy_price_observations`，保留 effective_from 和原始字段，不推导 effective_to，不进入运行时 model_price_versions。
- 历史记录的单位按原语义每百万 Token，币种按原记录；precision_scale/rounding_mode 无可靠来源时为 null，rate_metadata_status=unspecified。
- 只有负责人确认区间和元数据后，才创建运行时价格版本；无法确认的记录进入 migration_exceptions，不得用于自动选价。

## 11. 迁移与兼容策略

采用 Expand and Contract。M1 为单实例开发部署，使用维护窗口，不实现滚动双写。

### 阶段 0：准备与强制停写

- 备份数据库。
- 停止旧 Gateway。
- 撤销应用角色对旧表的 DML 权限，旧表只读。
- 检查 pg_stat_activity、pg_prepared_xacts 和连接池，确认无应用写入。
- 执行写入探针，确认旧表写入被数据库拒绝。
- 记录 backfill run 和 watermark。

### 阶段 1：Expand

- 创建所有新表、扩展、函数和权限；涉及终态 attempt current 一致性的触发器在 Backfill 完成后启用，或按每个 legacy attempt 与 current 原子导入的顺序执行。
- 新表字段先允许迁移暂存值，不直接在旧 usage_events 上加唯一约束或复合外键。
- 旧表 request_logs、usage_events、model_aliases、model_prices 保持不变。

### 阶段 2：Backfill

- 从 model_aliases 生成模型和路由；Provider Base URL 与凭据引用从显式环境映射补齐，缺失时阻止 Switch。
- 从 model_prices 生成 legacy_price_observations 点事实；不生成运行时区间版本，无法映射的进入异常表。
- 从 request_logs 生成 requests 和单 attempt。
- 历史状态映射：success、error、未知 status 一律保守映射为 request/attempt 的 legacy_uncertain，保留 legacy_status，不推断真实结果。
- 迁移合成字段：owner_id='migration'，lease_expires_at=heartbeat_at=created_at，routing_decision 保存 source='legacy' 和原始字段，snapshot_confidence='legacy'，base_url/credential_ref 使用空占位并标记 legacy。
- legacy attempt 的 finished_at=NULL，final_attempt_id 指向导入 attempt，idempotency_state 不适用（不创建幂等记录）。
- 旧 Usage 全部保留在 usage_events；可确认、无冲突且能归属 attempt 的记录进入 usage_facts。
- 每个导入的 legacy_uncertain attempt 必须生成且仅生成一条 current：无可用 Usage 为 unknown root，可定位非法 Usage 为 invalid root，可确认 Usage 为 actual root。
- 重复、孤立、非法 Usage 进入 migration_exceptions，不删除原始行；孤立 Usage 不阻止对应 attempt 生成 unknown current，但是否阻断 Switch 由异常等级决定。
- 历史价格快照不伪造，标记 not_evaluated。
- migration_source_map 使用 target_type 支持一对多映射；每个来源对象的目标行与 source_map 在同一事务写入，目标 ID 使用确定性 UUID 或唯一来源映射，中断重跑不得重复。

### 阶段 3：Validate

- 校验行数、外键关联、重复数据、孤立数据和状态分布。
- 对可空暂存字段回填后再 SET NOT NULL。
- 外键和 CHECK 可先 NOT VALID 再 VALIDATE。
- 唯一索引在历史重复数据分类完成后创建。
- blocking exception 必须 resolved 或经人工 accepted 后才能 Switch。
- 输出迁移报告和异常清单。

### 阶段 4：Dual Read

- 旧 Admin API 继续读旧表。
- 新查询读新表。
- 比较请求数、Usage 数、状态分布和关键字段。
- 不并行双写。
- 旧 Gateway 保持停止，Dual Read 通过只读工具或临时只读实例完成。

### 阶段 5：Switch

- 再次确认旧表无写入且应用角色无 DML 权限。
- 启用新版本写入。
- 旧表停止写入并保留只读。
- Switch 前保留备份；Switch 后不回退到看不到新事实的旧二进制，采用前向修复。
- 灾难恢复前先导出并保留 Switch 后新事实；直接恢复旧备份会丢失备份后数据，必须人工确认。

### 阶段 6：Contract

- 新结构稳定、历史数据核对通过、旧版本服务退出后。
- 删除旧兼容字段或表必须单独迁移、备份、审批和演练。
- 本设计阶段不执行 Contract。

迁移脚本必须版本化，并通过现有校验和机制管理。已应用的 001～003 不得修改。

## 12. 请求级 Usage 聚合口径

- M1 限制 event_type='llm_call'；usage_current 的“每个终态 attempt 恰一条”约束不扩展到其他事件类型。
- 请求 Token 总量汇总所有 attempt，不仅 final_attempt_id。
- failed、cancelled、abandoned attempt 的实际消耗仍计入实际 Token 总量。
- actual complete/partial 按已确认字段求和，缺失字段不补零。
- estimated 单独展示，不与 actual 混合；estimated-only 请求的 actual completeness 为 unknown。
- unknown/invalid 只计状态数量，不贡献 Token 数值。
- 无 attempt 的请求不生成数值聚合，只记录请求状态和 no_attempt 标记。
- mixed actual/estimated 请求分别展示两组数值，不合并为 actual completeness。
- 纠正后通过 usage_current 指向新链头自动替换旧值。
- Provider 和模型展示使用 final_attempt_id；final_attempt_id 是最后创建的 attempt，不一定是成功 attempt。
- 请求级 actual completeness：estimated 单独统计；无 actual 为 unknown；任一非 estimated attempt 的 current 为 unknown/invalid 时为 unknown；其余 actual 全部 complete 才为 complete，否则 partial。
- legacy_uncertain 历史数据不参与数值聚合，单独统计。
- Admin 必须提供 attempt 明细，避免请求汇总掩盖多次上游消耗。

## 13. 可观测性

- 日志和响应关联 request_id、attempt_id、observation_id、event_id、execution_id。
- 指标增加 stream、error_type、usage_status、usage_completeness、pricing_status、outcome_confidence 维度。
- 取消单独统计，不计入成功。
- 增加观察写入失败、未确认积压、stale 观察、迟到确认、事实持久化失败、租约回收、fencing 冲突、事务重试指标。
- 日志不记录完整 API Key、管理员 Token、供应商密钥或敏感请求体。
- `/healthz` 与 readiness 的依赖检查语义另行设计。

## 14. 测试设计

### 14.1 单元测试

- 精确状态迁移矩阵和非法迁移拒绝。
- 首个与后续 attempt 创建协议。
- 幂等摘要规范化和执行代际。
- Usage 状态与完整性交叉矩阵。
- 统一观察确认的幂等和乱序逻辑。
- 价格快照契约和缺失价格矩阵。
- 路由算法、默认渠道和 tie-break。
- fencing token、租约和本地 deadline 判断。

### 14.2 真实 PostgreSQL 集成测试

| 前置条件 | 操作 | 预期断言 |
|---|---|---|
| 空库 | 执行全部迁移 | 所有表、约束、扩展、函数和权限存在 |
| 请求 running | 独立扫描观察 | 不生成 usage_current |
| 请求终态无观察 | finalize_attempt_usage | 生成唯一 unknown root 和 current |
| 请求终态有非法观察 | finalize_attempt_usage | 生成 invalid root，observation confirmed |
| 扫描与最终化并发 | 同时确认同一观察 | 只有一个 fact，current 指向它，最终化成功 |
| 当前链头序号 10 | 确认序号 9 的观察 | 标记 stale，current 不变 |
| current 为 unknown 且 source_observation_seq=NULL | 确认实际观察 | head_seq 按 0 比较，revision 2 supersedes unknown，请求终态不变 |
| current 已存在 | 确认迟到 invalid 观察 | 标记 stale，current 不变 |
| 请求终态且租约已过期 | 扫描 pending 观察 | 受限确认成功，不要求 owner 租约 |
| 恢复递增 token | 终止 started attempt | attempt token 同步递增，deferred 约束通过 |
| retryable 记录 | 两个并发 claim | 只生成一个 active execution，retry_count 只加一次 |
| 运行时 attempt | routing 部分列或 price scope 部分为 NULL | all-or-null CHECK 拒绝 |
| attempt 引用版本 A | 保存不同快照哈希或不同快照内容 | 触发器拒绝 |
| 版本行权威列与 snapshot JSON 不一致 | 插入版本 | 触发器拒绝并重算 hash |
| 价格关闭与 attempt 绑定并发 | 两个事务 | advisory lock 串行化，关闭不早于最大 bound started_at |
| 在途下游 Write 阻塞 | 租约到期 | 写 deadline/关闭连接终止，不产生后续新写 |
| recovery_pending 到期 | TTL 扫描 | record/execution 转 failed，request 终态不变，写 recovery_audit |
| actual complete + unknown attempt | 请求聚合 | actual completeness=unknown |
| 同序号 valid 与较新 invalid 并存 | 首次终态化 | 选择 valid，invalid 标记 stale |
| 流式请求终态 | finalize_idempotency | execution/record 同事务进入 succeeded/cancelled/failed |
| 崩溃恢复 | finalize_idempotency | 不遗留 processing，按结果进入 succeeded/retryable/recovery_pending |
| legacy attempt | 检查路由可空列 | 版本引用列为空，model/provider 身份非空 |
| runtime attempt | routing_version 写错 | 六列复合外键拒绝 |
| 历史价格点事实 | 运行时选价 | 不读取 legacy_price_observations |
| 历史 attempt 无/重复/孤立 Usage | Backfill | 每个 attempt 恰有一条 unknown/invalid/actual current |
| 终态请求 | 并发创建两个 attempt | 两个均失败，attempt 数量不变，写 diagnostic |
| running 有 started attempt | 创建后续 attempt | 拒绝 |
| output_may_have_started=TRUE | 创建后续 attempt | 拒绝 |
| 租约过期但未恢复 | 旧 owner 更新 | 因 fencing/租约检查失败 |
| 错租户/attempt/价格 scope | 插入 Usage | 复合外键拒绝 |
| 第二 root/跳号/纠正非 head/缺 reason | 插入 fact | 唯一约束、触发器或存储过程拒绝 |
| current 指向非链头 | 更新 current | 触发器拒绝 |
| 并发价格插入/关闭重叠区间 | 两个事务 | 排除约束只允许一个成功 |
| effective_to 等于 bound attempt 开始时间 | 关闭价格 | 触发器拒绝 |
| 应用角色 | UPDATE/DELETE 事实表和审计表 | 权限拒绝 |
| 迁移中断 | 重跑 Backfill | 来源映射不重复，目标行不增加 |
| 旧表只读 | 应用角色写入探针 | 权限拒绝 |

其他集成测试：

- 请求、attempt、事件和 current Usage 同事务提交。
- 扫描领取使用 `(status, next_retry_at, observation_id)` 索引和有界 SKIP LOCKED 策略，避免多实例重复扫描。
- 事务回滚不留下半条事实。
- 重复最终化不产生重复 current Usage。
- 请求终态时所有 attempt 必须终态。
- 事件类型、前后状态、聚合版本和外键实际生效。
- 非流式响应快照、请求终态、Usage 和幂等 succeeded 同事务提交。
- canonical_jsonb_sha256 固定测试向量覆盖 null、数字标度、Unicode、数组顺序和对象键顺序。
- 迁移重复执行跳过，校验和冲突失败。

### 14.3 故障注入

- 接受请求前数据库断开。
- 上游调用后数据库断开。
- 收到 Usage 后、观察提交前崩溃。
- 观察提交后、最终事务前崩溃。
- 扫描与最终化并发。
- 请求已终态 unknown 后迟到观察确认。
- 最终事务提交前后进程崩溃。
- 客户端在 Usage 前、Usage 后和最终事务前取消。
- 上游中途断开和下游写失败。
- 数据库死锁、锁超时和提交结果不确定。
- 租约过期恢复与迟到完成竞争。

### 14.4 并发测试

- 相同幂等键并发请求和唯一冲突处理。
- retryable 同键重试与旧请求终态竞争。
- 同一请求重复完成。
- 终态请求与并发 attempt 创建竞争。
- 多 attempt 序号分配。
- 多实例同时最终化。
- 心跳暂停超过租约，断言到期后无新下游写入、上游被取消、旧 owner 最终化被拒绝。
- fencing 变化后旧 owner 提交被拒绝。
- output_may_have_started=TRUE 时禁止 abandoned 和 Failover。
- 并发纠正只有当前链头可被取代。

### 14.5 迁移测试

- 空库执行 001～003 后再执行新迁移。
- 含历史请求、重复 Usage、孤立 Usage 和非法 JSON 的数据库执行 Backfill。
- 所有历史状态保守回填为 legacy_uncertain。
- Backfill 水位、强制停写、写入探针、中断恢复和稳定来源映射。
- 旧 Admin 与新查询结果对比。
- Switch 后新事实保留和前向修复演练。
- Contract 前备份和恢复演练。

### 14.6 聚合与性能测试

- 多 attempt 实际 Token 汇总包含 failed/cancelled attempt。
- estimated、unknown、invalid 分别展示。
- 纠正后请求聚合自动替换旧值。
- 两个 partial attempt 不冒充请求级 complete。
- 心跳写放大和连接池等待。
- Usage 观察短事务对吞吐和尾延迟的影响。
- 未确认观察扫描开销。

## 15. 实施顺序

1. 完成 DDL、API、租约、价格和故障策略审查，获得人工批准。
2. 编写迁移和真实 PostgreSQL 测试，先验证约束、历史数据和 Backfill。
3. 实现 Store 事务方法、租约和状态机，不接 HTTP。
4. 实现 Usage 观察、统一终态化/确认、未确认扫描和迟到确认。
5. 实现请求/attempt/Usage 最终化，补并发和故障测试。
6. 在维护窗口切换非流式写入，验证 Admin 聚合。
7. 切换流式写入，验证取消、断开、部分 Usage 和输出标记。
8. 实现 Provider/路由初始数据迁移和双 Provider 路由。
9. 核对、监控、前向修复演练，最后才考虑 Contract。

## 16. 待人工批准事项

1. 最终 DDL、约束、触发器、存储过程、权限和索引。
2. btree_gist 扩展、价格区间、unspecified 元数据和 effective_to 关闭规则。
3. 历史数据 Backfill、异常分类、强制停写、维护窗口和 Switch/恢复方案。
4. 可选 Idempotency-Key、执行代际、409 行为、retryable/recovery_pending 和响应快照。
5. 数据库故障时非流式和流式的具体响应策略。
6. 租约时长、安全余量、心跳间隔、本地 fencing gate、恢复扫描频率和人工恢复流程。
7. Provider 凭据引用、秘密存储和轮换方案。
8. 旧表 Contract 的时机和条件。

## 17. 独立审核

v1～v8 审核结论均为驳回，问题与修订见 `r2-review.md`。当前状态为 `Blocked by Review v8`，不再自动生成 v9；需项目负责人选择继续修订、简化范围或暂停。

- 扫描只处理终态 attempt，首次 Usage 与请求终态原子提交。
- unknown/invalid 必有生成路径，迟到实际观察可纠正。
- 幂等重试执行代际不改变旧请求终态。
- 后续 attempt 并发、租约数据库检查和本地 fencing gate。
- 路由/价格版本身份复合外键。
- 价格区间、历史 unspecified 和来源映射。
- 聚合口径、事件版本和测试断言矩阵。

未完成复审和人工批准前，本设计不得进入实施。
