# M1 简化 R2 设计审核记录

**日期：** 2026-12-22
**审核对象：** `r2-design-simplified.md`
**审核方式：** 独立只读审查
**当前结论：** Blocked by Review v4

## 1. 审核历程

| 版本 | 结论 | 主要问题 |
|---|---|---|
| v1 | 驳回 | 单实例互斥、启动收敛、观察语义、迁移和聚合缺口 |
| v2 | 驳回 | accepted 崩溃窗口、联合状态、legacy 映射、对账窗口、价格完整性 |
| v3 | 驳回 | 同事务收敛、联合矩阵、价格 Schema、维护竞态、单实例锁边界、对账账本、历史 Usage 映射 |
| v4 | 驳回 | 最终事务取消上下文、维护 accepted 竞态、价格 Schema、total-only、观察优先级、缺失 current 对账 |

## 2. v4 剩余阻塞

1. **最终事务取消上下文**：最终事务必须使用脱离客户端取消的有界上下文，取消原因在进入数据库前固化。
2. **维护流程 accepted 竞态**：维护门必须覆盖 request admission 和 accepted→running；已 accepted 无 attempt 的请求必须先终态化。
3. **价格 Schema 状态空间**：非法价格值无法在固定 Schema 中表达；需选择配置端拒绝或保存原始非法值与 validation_errors。
4. **legacy total-only Usage**：只有 total_tokens 的历史记录无法满足当前 partial 约束；需增加 total 字段或映射为 unknown/invalid + exception。
5. **observation 优先级**：需定义与到达顺序无关的完整优先级，并关闭 unknown/invalid 的迟到分支。
6. **缺失 current 对账**：候选集必须包含“终态 attempt 且无 current”，即使没有任何 observation。

## 3. 重要问题

- 重试 SQLSTATE 白名单、锁超时和总 deadline 需精确。
- 快照列版本必须等于 JSON 版本，快照 id 必须等于外键版本 id，时间格式需固定。
- reconciliation_runs 是受控可变行，不是只追加；processing 需要外键和锁顺序。
- 无 attempt 请求的 Usage 聚合应区分 not_applicable 与 unknown。
- Admin API 需迁移到新投影，价格使用十进制字符串和 null，不得 COALESCE 为 0。
- 测试需改为“前置条件—操作—预期行状态/revision/processing/诊断”矩阵，并区分单元、HTTP、PostgreSQL、进程和迁移层。
- correction 元数据需明确 root all-or-null。
- 运行时 Usage 归一化需覆盖 BIGINT 溢出和非法类型。

## 4. 已关闭的主要问题

- request/attempt 分表方向。
- 同库事务和内部唯一约束。
- 请求状态与 Usage 状态分离。
- 单实例外部进程监管边界。
- 默认渠道部分唯一索引。
- 请求级空值传播和 total 计算规则。
- accepted 无 attempt 的启动收敛路径。
- 历史 legacy_uncertain 和原始状态保留方向。
- 观察处理账本方向。

## 5. 当前决定

项目负责人已选择进一步缩小范围：先实现非流式部分事实链路，完整简化 R2 设计继续保持 `Blocked by Review v4`，不得按该设计直接进入完整 DDL、迁移或业务代码实施。已批准的第一阶段边界、实现与延后清单见 `partial-facts-scope.md`。

第一阶段代码已实现，但真实 PostgreSQL 测试未执行，暂不具备合并条件。继续完整 R2 前仍需关闭本文阻塞项并重新审核。
