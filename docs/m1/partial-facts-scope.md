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
| 事务自动重试、提交结果不确定查询确认、进程 fail-stop | 延后；当前失败显式返回并记录日志 |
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

## 6. 独立审核与合并条件

- 第一轮独立审核发现 Admin 聚合溢出、数据库错误吞掉、冲突字段不完整，已修复。
- 第二轮独立审核发现并发测试断言错误及空上游模型边缘问题，已修复。
- 第三轮独立静态复核未发现新的代码层面阻塞项。
- 审核均为静态审查；真实 PostgreSQL 集成测试与迁移执行器演练已通过，但生产迁移证据仍缺失。
- 当前不满足生产上线条件。必须完成迁移预检/演练，并由独立审核复验后再决定是否上线。
