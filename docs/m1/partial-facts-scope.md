# M1 第一阶段：非流式部分事实链路

**状态：** 代码已实现且真实 PostgreSQL 集成测试通过；生产迁移预检与演练未完成，暂不具备上线条件
**风险等级：** R2
**批准日期：** 2026-12-22
**批准范围：** 仅非流式 Chat Completions，沿用 `request_logs` / `usage_events`，请求结果与 Usage 同事务写入，新增 `(request_id, attempt_id, event_type)` 唯一约束；不修改历史数据，不改流式、路由、价格、Admin 契约或表结构。

## 1. 本阶段已实现

- 非流式请求结果与一条 `llm_call` Usage 在同一数据库事务中提交。
- 请求事实先于成功响应落库；持久化失败返回 500，不静默忽略。
- 上游失败记录 `status=error`，同时写入 `usage_source=unknown`，不伪造成功 Usage。
- 最终化使用脱离客户端取消的 10 秒有界上下文。
- 同一请求重复最终化时，完整比较请求结果与 Usage 事实；一致则幂等成功，不一致返回 `ErrFactConflict`。
- 数据库唯一索引防止同一 request/attempt/event_type 重复计量。
- Usage Token 只接受非负 `int64` 整数；缺失为 `unknown`，非法为 `invalid`，不补零。
- 非法 JSON 的原文保存在 `usage_details.raw_payload`；合法但 Token 非法的对象保留原始 JSON。
- Admin Overview 只聚合 `event_type='llm_call'` 且 `usage_source='actual'`；非法 Token 不参与合计；`total_tokens` 缺失时仅在输入/输出均已知后派生；总和超出 `int64` 时饱和到 `MaxInt64`，避免接口溢出。
- Admin Overview 不再忽略行扫描、模型计数和 Provider 计数查询错误。

## 2. 明确延后

| 能力 | 当前处理 |
|---|---|
| 流式请求事实、取消、上游断开、下游写失败分类 | 延后；现有流式路径仍可能把失败记录为成功 |
| 非流式客户端取消与下游写失败分类 | 延后；当前仍记录为上游错误或成功 |
| `requests` / `request_attempts` 分表和多 attempt | 延后；继续使用现有单表 |
| 历史数据 Backfill、Expand and Contract、旧表收缩 | 延后；不迁移、不删除、不伪造历史事实 |
| Provider/路由数据模型、两个上游的真实路由 | 延后；继续使用 `model_aliases` 和单 Provider |
| 价格版本关联、路由/价格快照、金额计算 | 延后 |
| 启动收敛、定期对账、迟到 Usage 纠正、人工修复工作流 | 延后 |
| 事务自动重试、提交结果不确定查询确认、进程 fail-stop | 延后；当前失败显式返回并记录日志；D-12 确认 M1 披露接受流式中途进程退出残余风险，不实施 fail-stop |
| 单实例 advisory lock、HA、fencing、Failover | 延后 |
| 客户端 Idempotency-Key 与响应重放 | 延后 |
| Usage 完整性状态、估算值和归一化 Token 列 | 延后；当前 `usage_source=actual` 可能表示完整或部分 Token |
| 完整 R2 事实模型与生产迁移执行 | 延后；D-05/D-08 凭据与会话门禁已按独立决策实施 |

完整简化 R2 设计仍为 `Blocked by Review v4`。本文件只授权上述部分事实链路，不代表完整设计已通过或 M1 已验收。

## 3. 事务与并发边界

1. 在事务中插入或复用 `request_logs`。
2. 锁定 request 行，比较 attempt、身份、模型、终态、HTTP 状态、延迟和错误码。
3. 插入或复用 Usage 行，再锁定并比较来源、原始明细和事件身份。
4. 提交事务；任何错误回滚本次写入。

锁顺序固定为 `request_logs → usage_events`。不自动重放上游，不重试提交结果不确定的事务。

## 4. 数据库迁移要求

- 新增 `migrations/004_usage_idempotency.sql`；`001`～`003` 不修改。
- 004 使用普通 `CREATE UNIQUE INDEX`，迁移执行器将其包在事务中，建索引期间会阻塞 `usage_events` 写入。
- 若历史数据存在重复 `(request_id, attempt_id, event_type)`，迁移必须失败；不得自动删除或合并历史行。
- 上线前必须备份、停止 Gateway 写入、执行重复键预检、确认索引列定义，并在维护窗口应用迁移。
- 新二进制必须在 004 成功应用后上线；回退旧二进制不需要回退 004。

## 5. 验证证据

已执行：

```sh
go -C gateway test -v ./internal/modules/facts
go -C gateway test ./...
go -C gateway vet ./...
```

- Go 单元测试、静态检查：退出码 0。
- Usage 归一化测试通过。
- 5 个 PostgreSQL 集成测试已在本地 PostgreSQL 实际执行并通过，覆盖事务回滚、并发幂等、唯一约束、事实写入和契约冲突识别。
- 模块已通过 `contracts/facts.Service` 集成到非流式 `httpapi`，旧 `store/facts.go`、`usage.go` 及旧测试已移除。
- 新增 `migrations/preflight/004_usage_idempotency_preflight.sql`，用于重复键与索引定义预检。
- 新增 `migrations/rehearse_004.sh` 与 `gateway/internal/store/migration_004_test.go`，在随机临时 schema 演练空库升级、重复执行和重复数据失败。
- 真实迁移执行器已在真实 PostgreSQL 的随机临时 schema 中演练（含失败回滚、校验和冲突与旧 Windows checksum 兼容），见 `docs/m1/test-plan.md` §30；生产迁移预检与维护窗口仍未执行。

待执行：

```sh
TEST_DATABASE_URL='postgres://user:password@host:5432/database?sslmode=disable' \
  go -C gateway test -v ./internal/store -run TestMigration004
```

测试会创建并删除随机命名的 `migration_004_test_*` 临时 schema，不使用现有业务 schema。必须在可丢弃测试库中执行，并确认账户具有创建 schema 和 `pgcrypto` 扩展的权限。

### 5.1 004 临时库演练结果（2026-12-23）

- 空库升级：001～003 → 迁移前预检 → 004 → 迁移后预检 → 重复执行 004，全部通过。
- 索引校验：唯一、有效、非部分索引，列顺序为 `request_id, attempt_id, event_type`。
- 重复数据：004 返回唯一索引创建失败，预检返回明确 `004 preflight failed`。
- 全量 Go 测试、vet、build：退出码 0。
- 生产数据库：未执行，仍须完成下方清单。

### 5.2 生产上线检查清单

1. 确认目标数据库与备份可恢复。
2. 停止 Gateway 写入，确认无活跃非流式最终化。
3. 在目标 schema 执行 `004_usage_idempotency_preflight.sql`。
4. 确认重复键数量为 0；若非 0，停止并按批准的数据修复流程处理。
5. 确认索引不存在，或已存在且列定义、唯一性、有效性和非部分属性符合预检。
6. 在维护窗口应用 004，记录迁移版本与校验和。
7. 再次执行预检，确认索引实际建立。
8. 部署新二进制并执行健康检查、非流式请求与 Admin 查询验收。
9. 若新二进制异常，可回退旧二进制；无需回退 004。

### 5.3 004 预检演练与维护窗口执行单（2026-12-24）

**本地真实 PostgreSQL 17 已验证（`TEST_DATABASE_URL` 门控，独立随机 schema，不触碰生产库）**

- `gateway/internal/store/migration_004_test.go` 共 5 个用例全部 PASS（`-count=3` 重复稳定）：
  - `TestMigration004RehearsalEmptyAndRepeat`：空库应用 004、重复执行、唯一索引定义有效。
  - `TestMigration004RehearsalDuplicateFails`：重复 `usage_events` 键使 004 与预检均失败。
  - `TestMigration004PreflightValidatesIndexDefinition`：非唯一、部分索引、列顺序错误三种非法索引定义均被 `004 preflight failed: unique index definition is invalid` 拒绝；索引不存在（迁移前）与恢复为合法定义后预检通过。
  - `TestMigration004PreflightReportsDuplicateGroups`：预检首条查询直接返回 `duplicate_groups`，`0` 通过、`1` 时明确抛错。
  - `TestMigration004CreateIndexBlocksOnActiveWrites`：轮询 `pg_stat_activity` 确认 004 的 `CREATE UNIQUE INDEX` 真正进入 `wait_event_type='Lock'` 后，才提交此前持有 `usage_events` 写锁的事务；重复 3 次观测到阻塞等待 `9.2ms～10.7ms`、提交后建索引耗时 `9.0ms～9.8ms`（10,000 行样本）。此结果从运行层面证明 §5.2 第 2 步「停止 Gateway 写入」为必要条件。
- 锁语义：004 使用普通 `CREATE UNIQUE INDEX`，需 `SHARE` 锁，与 `ROW EXCLUSIVE` 写锁冲突；停写期间读请求仍可继续，但写入会等待索引建完。窗口耗时应按生产 `usage_events` 实际行数放大并留足缓冲。

**目标库执行单（当前已填本地演练值；切回生产前须替换连接参数与凭据，勿写入真实凭据）**

```sh
# 统一连接参数：所有步骤共用同一角色、SSL 与单 schema 的 search_path，避免回退 public。
# 凭据通过 PGPASSFILE（chmod 600，格式 host:port:database:user:password）或 PGSERVICE 提供，
# 不在命令行或 shell 历史中出现密码。
export PGHOST=localhost PGPORT=5432 PGUSER=tokenx PGDATABASE=token_exchange PGSSLMODE=disable
export PGPASSFILE=~/.pgpass   # 本地 ~/.pgpass 需含 localhost:5432:token_exchange:tokenx:<本地密码>，chmod 600；勿写入本文件
export PGOPTIONS="-c search_path=public"

# 0) 备份确认：备份文件标识与恢复演练记录由 DBA 事前确认（本地环境无 pg_dump，未演练）
#    断言目标 schema、usage_events 表与 001～003 已应用前提，防止静默落到 public 或重放 001～003：
psql -X -v ON_ERROR_STOP=1 -c \
  "SELECT current_schema() AS target_schema, to_regclass('usage_events') AS usage_events, \
          (SELECT array_agg(version ORDER BY version) FROM schema_migrations) AS applied_versions;"
# 判据：target_schema = public、usage_events 非 NULL、
#       applied_versions 包含 001_init、002_api_keys、003_admin_indexes，否则立即中止。

# 1) 停止 Gateway 写入（停止新请求并等待在途最终化结束），确认无活跃写事务：
psql -X -v ON_ERROR_STOP=1 -c \
  "SELECT pid, backend_type, application_name, usename, state, wait_event_type, xact_start, query \
   FROM pg_stat_activity \
   WHERE datname = current_database() AND pid <> pg_backend_pid() \
     AND backend_type = 'client backend' \
     AND state IN ('active', 'idle in transaction', 'idle in transaction (aborted)');"
# 判据：无 Gateway 角色/application_name 的 active 或 idle in transaction 写事务。
# 注意：非超级用户查看他人会话时 query 可能显示 <insufficient privilege>，需由 DBA 复核。

# 2) 前置预检（PGOPTIONS 已固定目标 schema）：
psql -X -v ON_ERROR_STOP=1 -f migrations/preflight/004_usage_idempotency_preflight.sql
# 判据：duplicate_groups = 0；未出现 "004 preflight failed"；
#       索引不存在，或已存在且唯一/有效/非部分/列顺序为 (request_id, attempt_id, event_type)。

# 3) 应用 004（run.sh 会用 POSTGRES_USER/POSTGRES_DB 覆盖 PGUSER/PGDATABASE，
#    因此这里必须显式传与上方 PGUSER/PGDATABASE 相同的值；PGOPTIONS/PGHOST/PGPORT/PGSSLMODE/PGPASSFILE 由 psql 继承）：
POSTGRES_USER=tokenx POSTGRES_DB=token_exchange MIGRATIONS_DIR=migrations sh migrations/run.sh
# 判据：输出 "Apply 004_usage_idempotency"（本地已应用时为 "Skip 004_usage_idempotency (already applied)"）与
#       "Migrations completed"，无 "Migration checksum mismatch"；运行前后 current_schema() 均为 public。

# 4) 后置预检、索引实际存在断言与版本/校验和核验：
psql -X -v ON_ERROR_STOP=1 -f migrations/preflight/004_usage_idempotency_preflight.sql
psql -X -v ON_ERROR_STOP=1 -c \
  "SELECT i.indisunique AND i.indisvalid AND i.indpred IS NULL AS index_ok \
   FROM pg_index i WHERE i.indexrelid = to_regclass(quote_ident(current_schema()) || '.uq_usage_events_request_attempt_type');"
psql -X -v ON_ERROR_STOP=1 -c \
  "SELECT version, checksum, applied_at FROM schema_migrations WHERE version = '004_usage_idempotency';"
# 判据：duplicate_groups = 0；index_ok = t（非空单行，且前置预检输出包含该索引定义）；
#       schema_migrations 有且仅有一条 004 记录。

# 5) 部署新二进制并做健康检查、非流式请求与 Admin 查询验收（见 docs/m1/test-plan.md）。
```

**批准签字（窗口前由负责人/DBA 填写；只填标识与结论，勿写入真实凭据或连接串）**

| 项目 | 内容 | 签字 / 时间 |
|---|---|---|
| 批准窗口 | 2026-12-25 04:11 起（本地演练窗口），**预计停写 5～10 分钟、整窗 30 分钟**（本地 10,000 行样本建索引 `9.0ms～9.8ms`、写阻塞 `9.2ms～10.7ms`，含预检、健康检查与回退余量） | trueboy / 2026-12-25 04:11 |
| 目标库与 schema | 本地 PostgreSQL 17：`PGHOST=localhost`、`PGPORT=5432`、`PGUSER=tokenx`、`PGDATABASE=token_exchange`、`PGSSLMODE=disable`、`PGOPTIONS="-c search_path=public"`（以步骤 0 `current_schema()` 实测为准） | trueboy / 2026-12-25 04:11 |
| 备份标识与恢复演练 | 本地演练：未执行备份恢复演练（本机无 `pg_dump`/`psql`）；本地开发库只读预检 `schema=public`、`usage_events` 存在、`applied_versions={001_init,002_api_keys,003_admin_indexes,004_usage_idempotency}`、`duplicate_groups=0`、`uq_usage_events_request_attempt_type` 已存在；004 预检与锁影响已在独立随机 schema 演练通过（见本节前半段） | trueboy / 2026-12-25 04:11 |
| 执行人 / 复核人 | DBA：trueboy；复核：trueboy；批准：trueboy | trueboy / 2026-12-25 04:11 |
| 批准结论 | 批准本地演练（本地 004 已应用、预检通过；备份恢复演练未执行，**尚不满足生产上线条件**，生产窗口须另行完成备份恢复演练与真实批准） | trueboy / 2026-12-25 04:11 |

<!--
填写示例（仅示范格式与取值口径，所有 <...> 须替换为真实值；勿写入真实凭据）：
- 批准窗口：`2026-12-26 02:00–02:30（Asia/Shanghai），预计停写 5～10 分钟，整窗 30 分钟`；签字/时间：`<负责人姓名> / 2026-12-25 18:00`
- 目标库与 schema：`PGHOST=<prod-host>, PGPORT=5432, PGDATABASE=token_exchange, PGUSER=tokenx, PGSSLMODE=require, PGOPTIONS="-c search_path=public"`；签字/时间：`<DBA姓名> / <签字时间>`
- 备份标识与恢复演练：`备份ID=<backup-id>；恢复到<可丢弃实例>，恢复耗时 <N> min；usage_events 行数=<N> 与主库一致，schema_migrations={001_init,002_api_keys,003_admin_indexes}；恢复库预检 duplicate_groups=0，run.sh 输出 Apply 004_usage_idempotency / Migrations completed`；签字/时间：`<DBA姓名> / <演练完成时间>`
- 执行人 / 复核人：`DBA：<姓名>；复核：<后端负责人姓名>；批准：<项目负责人姓名>`
- 批准结论：`批准（备份可恢复、窗口与执行人已确认；步骤 0/1/2 判据将在窗口内复核）` 或 `拒绝/延期：<原因>`
-->

**执行回执（窗口内按步骤 0～5 逐项回填；只写判据结果与时间，不写凭据）**

| 步骤 | 判据 | 实测结果与时间 | 执行人 |
|---|---|---|---|
| 0 前提断言 | `target_schema` 匹配、`usage_events` 非 NULL、`applied_versions` 含 `001_init`/`002_api_keys`/`003_admin_indexes` | `target_schema=public, usage_events=usage_events, applied_versions={001_init,002_api_keys,003_admin_indexes,004_usage_idempotency}；2026-12-25 04:20` | trueboy |
| 1 停写 | 无 Gateway 角色的 `active`/`idle in transaction` 写事务（非超级用户看不到他人 query 时由 DBA 复核） | `活跃写事务=0（pg_stat_activity 查询 0 行）；2026-12-25 04:20` | trueboy |
| 2 前置预检 | `duplicate_groups = 0`；无 `004 preflight failed`；索引不存在或唯一/有效/非部分/列顺序正确 | `duplicate_groups=0；无 004 preflight failed；索引已存在且定义合法：CREATE UNIQUE INDEX uq_usage_events_request_attempt_type ON public.usage_events USING btree (request_id, attempt_id, event_type)；2026-12-25 04:20` | trueboy |
| 3 应用 004 | 输出 `Apply 004_usage_idempotency` 与 `Migrations completed`，无 checksum 冲突；前后 `current_schema()` 均为 public | `Skip 001_init/002_api_keys/003_admin_indexes/004_usage_idempotency (already applied)；Migrations completed；无 checksum mismatch；current_schema() 前后均为 public（本地 004 已于 2026-12-24 应用，故为 Skip 而非 Apply）；2026-12-25 04:20` | trueboy |
| 4 后置复检 | `duplicate_groups = 0`、`index_ok = t`、`schema_migrations` 有且仅有一条 004 记录与 checksum | `duplicate_groups=0；index_ok=t；uq_usage_events_request_attempt_type 定义合法；schema_migrations(004)=1 条，checksum=c5f21da72c90a15508dd165147f15a4a0e516ae40c46a1b7a921c6483e1fa9b1，applied_at=2026-12-24 05:30:34+08；2026-12-25 04:20` | trueboy |
| 5 新二进制验收 | `/healthz` 200、非流式请求成功、Admin 查询可用（见 `docs/m1/test-plan.md`） | `/healthz=200；非流式请求 HTTP 200（usage actual，total_tokens=23）；/admin/login=200 下发 tx_admin_session；/admin/overview=200（total_requests=42, success_requests=42）；2026-12-25 04:21` | trueboy |
| 中止 / 回滚 | 是否触发中止条件、是否回退旧二进制（异常回退旧二进制即可，无需回退 004） | `无（未触发中止条件、未回退二进制）；2026-12-25 04:21` | trueboy |

预填说明：判据列是预期结果，`<target_schema>` 预期为 `public`（以步骤 0 实测为准）；「实测结果与时间」「执行人」必须由执行人在窗口内按判据回填，不得预填「通过」。

<!--
回执填写示例（仅示范从执行单输出抄哪些值，非真实结果；触发中止条件则停止后续步骤，不得改写判据）：
- 0 前提断言：`target_schema=public, usage_events=usage_events, applied_versions={001_init,002_api_keys,003_admin_indexes}；02:02`
- 1 停写：`活跃写事务=0（Gateway 已停写，DBA 复核）；02:04`
- 2 前置预检：`duplicate_groups=0；无 004 preflight failed；索引不存在；02:05`
- 3 应用 004：`Skip 001/002/003；Apply 004_usage_idempotency；Migrations completed；无 checksum mismatch；current_schema() 前后均为 public；02:06`
- 4 后置复检：`duplicate_groups=0；index_ok=t；uq_usage_events_request_attempt_type 定义合法；schema_migrations(004)=1 条，checksum=<sha256>；02:07`
- 5 新二进制验收：`/healthz=200；非流式请求 HTTP 200；/admin/overview 返回 200；02:12`
- 中止 / 回滚：`无` 或 `触发 <中止条件>，004 单事务回滚，未删除历史行，重开窗口待数据修复`
-->

**中止与回滚条件**

| 项目 | 内容 |
|---|---|
| 中止条件 | 目标 schema/表断言失败、前置预检 `duplicate_groups > 0`、索引定义非法、存在未停止的写事务、checksum 冲突、迁移报错 |
| 中止后处理 | 004 在单事务内回滚，无 004 版本记录，不删除或合并历史行；按批准的数据修复流程处理重复键后重开窗口（`run.sh` 事务外创建的空 `schema_migrations` 表可保留） |
| 上线异常回滚 | 回退旧二进制即可，无需回退 004（索引对旧二进制兼容） |
| 尚未执行 | 本地演练已完成（见执行回执，2026-12-25 04:20～04:21）；生产备份恢复演练、生产 004 应用、新二进制生产上线与生产安全配置仍待购买服务器后执行 |

**生产安全配置确认（上线前勾选；只写验证方式与结论，不记录令牌值）**

| 项目 | 确认判据 | 验证方式 | 结果 / 确认人 |
|---|---|---|---|
| `APP_ENV=production` | 显式设置 `production`，启动门禁生效（`gateway/internal/config/config.go`） | 核对部署环境变量（仅键名与 `production` 值），启动日志不得含敏感输出 | 本地当前 `APP_ENV=development`（未显式设置，config.Load 默认 development）；购买服务器后改为 production / trueboy / 2026-12-25 04:21 |
| 强 `ADMIN_TOKEN` | 显式设置、≥16 字符、非弱默认值（`validateProductionAdminToken` 拒绝弱默认） | 启动成功即通过门禁；确认密钥管理中存在非默认强令牌，禁止写入文档或 Git | 本地开发使用 `.env` 中 ADMIN_TOKEN（未记录值）；生产启动门禁 ≥16 字符非弱默认待购机后启用 / trueboy / 2026-12-25 04:21 |
| 禁用演示种子 | `002_api_keys.sql` 的演示 Key 被 `config.DemoAPIKeyHash` 阻断 | 用演示 Key 做一次 `/v1/chat/completions` 探测，确认被 401 拒绝 | 本地开发按 D-05 允许演示种子（本次非流式探测 HTTP 200）；购机切 production 后由 DemoAPIKeyHash 阻断并要求探测 401 / trueboy / 2026-12-25 04:21 |
| 反代限制 `/metrics` | 仅允许内网/监控网段访问，外部不可达 | 复核反代来源策略，并从外部网络探测 `/metrics` 被拒绝；Compose 绑定 `127.0.0.1:18090` 不作为生产保障 | 本地网关仅绑定 `127.0.0.1:18091`（Compose 绑定 `127.0.0.1:18090`），无对外反代；购机后配置反代来源策略并做外网拒绝探测 / trueboy / 2026-12-25 04:21 |
| D-12 残余风险披露 | 上线说明持续披露「流式中途进程退出丢失未最终化事实」 | 复核上线说明/公告文本，不得据此宣称 M1 已验收通过 | 上线说明已含披露文本（`docs/m1/acceptance.md` §4、`docs/m1/decisions.md` D-12） / trueboy / 2026-12-25 04:21 |

结果栏期望写法：`APP_ENV=production`；强 `ADMIN_TOKEN` 写「已设置（≥16 字符、非弱默认，不记录值）」；禁用演示种子探测 `401`；`/metrics` 外网探测「拒绝」；D-12 披露「上线说明已含披露文本」。只有实际验证后才填结果与确认人。

<!--
结果栏填写示例（仅示范格式，须填入真实确认人与时间，不记录令牌值）：
- `APP_ENV=production（已核对部署配置） / <运维姓名> / <时间>`
- `已设置（≥16 字符、非弱默认，存于密钥管理系统，文档未记录） / <运维姓名> / <时间>`
- `演示 Key 探测 /v1/chat/completions → 401 / <运维姓名> / <时间>`
- `外网探测被拒（403/连接拒绝），反代来源策略已复核 / <运维姓名> / <时间>`
- `上线说明已含披露文本（<文档/公告位置>） / <负责人姓名> / <时间>`
-->

## 6. 独立审核与合并条件

- 第一轮独立审核发现 Admin 聚合溢出、数据库错误吞掉、冲突字段不完整，已修复。
- 第二轮独立审核发现并发测试断言错误及空上游模型边缘问题，已修复。
- 第三轮独立静态复核未发现新的代码层面阻塞项。
- 审核均为静态审查；真实 PostgreSQL 集成测试与迁移执行器演练已通过，但生产迁移证据仍缺失。
- 当前不满足生产上线条件。必须完成迁移预检/演练，并由独立审核复验后再决定是否上线。
