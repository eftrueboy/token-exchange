# M1 数据模型：现状、约束与缺口

**证据类型：** `migrations/*.sql` 与 `gateway/internal/modules/**` 数据访问代码静态审查
**运行验证：** 未连接数据库，未验证实际约束、索引或迁移结果

## 1. 当前表

### 1.1 `model_aliases`

用途：模型别名到 Provider 和上游模型的映射。

| 字段 | 类型/约束 |
|---|---|
| `alias` | `TEXT PRIMARY KEY` |
| `provider` | `TEXT NOT NULL` |
| `upstream_model` | `TEXT NOT NULL` |
| `priority` | `INT NOT NULL DEFAULT 1` |
| `enabled` | `BOLEAN NOT NULL DEFAULT TRUE` |
| `created_at` | `TIMESTAMPTZ NOT NULL DEFAULT now()` |

现状：一个别名只能映射一个 Provider；`priority` 没有被路由使用；没有外键或取值 CHECK。

### 1.2 `model_prices`

用途：预留模型价格配置。

| 字段 | 类型/约束 |
|---|---|
| `id` | `BIGSERIAL PRIMARY KEY` |
| `model_alias` | `TEXT NOT NULL` |
| `cost_input_per_1m` | `NUMERIC(18,6)` |
| `cost_output_per_1m` | `NUMERIC(18,6)` |
| `sell_input_per_1m` | `NUMERIC(18,6)` |
| `sell_output_per_1m` | `NUMERIC(18,6)` |
| `currency` | `TEXT NOT NULL DEFAULT 'CNY'` |
| `effective_from` | `TIMESTAMPTZ NOT NULL DEFAULT now()` |
| `created_at` | `TIMESTAMPTZ NOT NULL DEFAULT now()` |

现状：没有外键、非负约束、版本唯一约束或 `effective_to`；Admin 查询返回全部历史版本并转换为 `float64`。

### 1.3 `request_logs`

用途：请求级日志。

| 字段 | 类型/约束 |
|---|---|
| `request_id` | `UUID PRIMARY KEY` |
| `attempt_id` | `UUID NOT NULL` |
| `tenant_id` | `TEXT NOT NULL` |
| `user_id` | `TEXT NOT NULL` |
| `api_key_id` | `TEXT NOT NULL` |
| `model_alias` | `TEXT NOT NULL` |
| `provider` | `TEXT NOT NULL` |
| `upstream_model` | `TEXT NOT NULL` |
| `status` | `TEXT NOT NULL` |
| `http_status` | `INT` |
| `latency_ms` | `INT` |
| `error_code` | `TEXT` |
| `created_at` | `TIMESTAMPTZ NOT NULL DEFAULT now()` |

现状：`request_id` 主键意味着一个请求只能保留一条记录，不能表达多个 attempt；状态无 CHECK；缺少 stream、TTFT、error_type、usage_status 等字段。

### 1.4 `usage_events`

用途：初始用量事件。

| 字段 | 类型/约束 |
|---|---|
| `event_id` | `UUID PRIMARY KEY` |
| `event_type` | `TEXT NOT NULL` |
| `tenant_id` | `TEXT NOT NULL` |
| `user_id` | `TEXT NOT NULL` |
| `api_key_id` | `TEXT NOT NULL` |
| `request_id` | `UUID NOT NULL` |
| `attempt_id` | `UUID NOT NULL` |
| `resource_id` | `TEXT` |
| `usage_details` | `JSONB NOT NULL DEFAULT '{}'` |
| `usage_source` | `TEXT NOT NULL` |
| `status` | `TEXT NOT NULL` |
| `created_at` | `TIMESTAMPTZ NOT NULL DEFAULT now()` |

现状：`status` 固定写入 `success`；`resource_id` 实际写上游模型名；没有幂等唯一约束、外键、价格版本、币种、成本或售价快照；没有归一化 Token 列。

### 1.5 `api_keys`

| 字段 | 类型/约束 |
|---|---|
| `id` | `TEXT PRIMARY KEY` |
| `tenant_id` | `TEXT NOT NULL` |
| `user_id` | `TEXT NOT NULL` |
| `key_hash` | `TEXT NOT NULL UNIQUE` |
| `status` | `TEXT NOT NULL DEFAULT 'active'` |
| `created_at` | `TIMESTAMPTZ NOT NULL DEFAULT now()` |

现状：只保存 SHA-256 哈希；没有 `expires_at`、`revoked_at`、轮换来源或租户外键；迁移包含公开演示 Key。

### 1.6 `schema_migrations`

用途：由迁移执行器记录已应用的 SQL 版本和文件校验和。

| 字段 | 类型/约束 |
|---|---|
| `version` | `TEXT PRIMARY KEY` |
| `checksum` | `TEXT NOT NULL` |
| `applied_at` | `TIMESTAMPTZ NOT NULL DEFAULT now()` |

该表由 `migrations/run.sh` 创建，不属于编号 SQL 文件。执行器按文件名字母顺序运行迁移，每个迁移与版本记录在同一数据库事务中提交；已执行迁移校验和不一致时拒绝继续。Compose 迁移容器通过 TCP 连接 `postgres:5432`，不能使用 PostgreSQL 容器私有的 Unix Socket。实际数据库行为尚未完成运行验证。

## 2. 当前索引

- `usage_events(request_id)`
- `usage_events(tenant_id, created_at DESC)`
- `request_logs(created_at DESC)`
- `request_logs(status)`
- `usage_events(created_at DESC)`
- `usage_events(usage_source)`

索引是否已在目标数据库建立，尚未运行验证。

## 3. 路线图最小模型对照

路线图要求：`tenants`、`api_keys`、`providers`、`models`、`provider_models`、`request_logs`、`usage_events`、`routing_configs`。

当前仅有 `api_keys`、`request_logs`、`usage_events`，并以 `model_aliases`、`model_prices` 承担部分模型和价格职责。其余模型缺失，如何映射到现有表属于 D-04，待确认。

## 4. 关键不变量与现状差距

| 不变量 | 当前差距 |
|---|---|
| 一个请求可以对应多次尝试，但只有一个最终请求结果 | `request_id` 主键阻止保存多次尝试 |
| 同一请求、尝试、事件类型不得重复计量 | 没有唯一约束或冲突处理 |
| 请求事实与对应用量事实一致 | 两次独立写入，错误被忽略 |
| 失败、取消和成功必须可区分 | 流式失败和取消固定记录为成功 |
| 原始 Usage 必须保留且可安全聚合 | JSONB 保留，但聚合依赖直接文本转换 |
| 用量应绑定发生时的价格版本 | 当前无版本关联和金额快照 |
| 状态和标识符必须受约束 | 多个状态字段为无约束 TEXT |
| 历史事实不可被静默修改或删除 | 没有权限隔离或只追加保护 |

## 5. 目标设计原则

以下为设计约束，不是已确认表结构：

- 请求结果与 attempt 结果分离。
- 请求日志与用量事件在同一事务边界内确认，或采用明确的 Outbox/补偿方案。
- 幂等唯一键必须由数据库约束保证。
- 原始 Usage 与归一化 Token 并存；异常值不能破坏聚合。
- 价格版本在请求或用量事件中保留可追溯快照。
- 迁移必须版本化，并包含目的、顺序、兼容性、数据转换、恢复或前向修复说明。
- 破坏性迁移和已有历史数据转换必须人工批准、备份并演练。

具体选择见 `decisions.md` 和 `adr/README.md`。
