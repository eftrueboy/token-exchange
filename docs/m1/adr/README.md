# M1 架构决策记录（ADR）

本目录记录架构决策及其确认状态。**Accepted 表示方向已获负责人确认，不代表代码已经实现，也不替代具体 R2 设计、迁移和测试方案的审批。**

## 1. 状态定义

| 状态 | 含义 |
|---|---|
| Proposed | 已提出方案，等待确认 |
| Accepted | 负责人已确认方向，可进入实施设计；具体方案仍需相应审批 |
| Superseded | 被后续 ADR 替代 |
| Rejected | 已否决 |

## 2. 索引

| 编号 | 标题 | 状态 | 对应决策 |
|---|---|---|---|
| [0001](0001-request-attempt-model.md) | 请求与尝试分层 | Accepted | D-01 |
| [0002](0002-request-usage-consistency.md) | 请求与用量事实一致性 | Accepted | D-02 |
| [0003](0003-cost-sell-snapshot.md) | M1 成本售价版本与快照 | Accepted | D-03 |
| [0004](0004-provider-routing-model.md) | Provider 与路由最小数据模型 | Accepted | D-04 |
| [0005](0005-cancellation-usage-semantics.md) | 取消请求与 Usage 状态分离 | Accepted | D-06 |
| [0006](0006-simplified-m1-r2-scope.md) | M1 R2 简化范围与单实例约束 | Accepted | D-09 |
| [0007](0007-demo-credentials-policy.md) | 演示凭据环境与生产门禁 | Accepted | D-05 |
| [0008](0008-admin-session-cookie.md) | 管理端短期会话与 HttpOnly Cookie | Accepted | D-08 |

## 3. 尚未成稿的决策

以下议题已有建议，但证据和方案不足以形成正式 ADR：

- D-07：Redis 在 M1 的使用范围（已确认 M1 接入 Redis，ADR 待补）。

相关选项见 `../decisions.md`。负责人确认后，再补充对应 ADR，不得把建议直接写成 Accepted。

## 4. ADR 最低内容

每份 ADR 应包含：

- 背景和问题。
- 约束和业务不变量。
- 候选方案及取舍。
- 最终决定和状态。
- 对数据库、API、事件和测试的影响。
- 迁移、兼容性和恢复方案。
- 确认日期与确认人。
