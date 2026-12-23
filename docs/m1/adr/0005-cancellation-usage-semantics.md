# ADR-0005：取消请求与 Usage 状态分离

**状态：** Accepted
**提出日期：** 2026-12-22
**确认日期：** 2026-12-22
**对应决策：** D-06
**实施状态：** 部分实施（D-11 确认 M1 采用零迁移方案 1，以 `request_logs.status='error' + error_code='client_cancelled'` 与 `usage_events.usage_source` 等价表达；独立 `cancelled` 终态与 `usage_status` 列延后到 M2/M3，见 `streaming-facts-design.md` §12）

## 1. 背景

当前流式循环不区分正常结束、上游断开、客户端取消和写客户端失败，退出后统一记录为 `success`。Usage 状态也固定为 `success`，无法表达“请求取消但已收到部分实际 Usage”的情况。

## 2. 约束

- 取消不等于成功，也不等于未知用量。
- 已收到的真实 Usage 不得因请求取消而丢弃。
- 未收到或无法确认的 Usage 必须显式标记。
- 请求状态与 Usage 状态必须独立。
- 状态变化必须可审计、可测试，不得覆盖已确认事实。

## 3. 候选方案

### 方案 A：取消统一记为 unknown

请求记录为 cancelled，但 Usage 统一记为 unknown。

缺点：丢失已经收到的实际计量事实。

### 方案 B：取消记为 failed

请求记录为 failed，已收到 Usage 仍可保留。

缺点：无法区分主动取消和真正失败。

### 方案 C：请求状态与 Usage 状态分离

请求记录为 cancelled；已收到的真实 Usage 保留为 actual，未确认部分标记 unknown。

优点：语义准确，保留事实，支持后续计量和对账。

## 4. 已接受决定

采用方案 C：

- 请求终态区分 `succeeded`、`failed`、`cancelled`。
- Usage 状态区分 `actual`、`estimated`、`unknown`、`invalid`。
- 取消请求保留已确认的实际 Usage。
- 没有足够信息时显式记录 `unknown`，不得伪造零值。
- 具体字段、状态迁移和持久化方式在 R2 设计中确定。

## 5. 影响

- 数据库：请求状态与 Usage 状态分离，Usage 增加明确状态字段。
- 流式处理：区分正常 EOF、上游错误、客户端取消和下游写失败。
- API：Admin 请求和用量详情需要展示两类状态。
- 指标：取消单独统计，不计入成功。
- 测试：Usage 前取消、Usage 后取消、取消与成功竞争、部分 Usage 和异常 Usage。

## 6. 实施前待细化问题

1. 部分 Usage 字段缺失时，整体状态如何表达？
2. 取消后最终事实写库失败如何告警和恢复？
3. 历史 `usage_events.status='success'` 如何映射？
4. Admin 成功率是否将 cancelled 排除在分母之外？

## 7. 确认记录

- 决定：采用方案 C，请求状态与 Usage 状态分离。
- 确认人：项目负责人。
- 确认日期：2026-12-22。
- 补充说明：通过交互式决策确认；尚未授权直接执行数据库迁移。

## 8. M1 实施对齐记录（2026-12-24，D-11）

本 ADR 的方案 C 方向不变；M1 物理存储按 `docs/m1/decisions.md` D-11 与 `docs/m1/streaming-facts-design.md` §10/§12 确认采用零迁移方案 1，不新增 `cancelled` 终态与 `usage_status` 列：

- 取消记录为 `request_logs.status='error'`、`error_code='client_cancelled'`，计入 `success_rate` 分母但不计成功；已确认合法 Usage 保留为 `usage_source='actual'`，未收到为 `unknown`，非法为 `invalid`。
- 独立 `cancelled` 终态、`usage_status` 列及 §6.4 的取消分母口径复核明确延后到 M2/M3；本对齐不视为 ADR-0005 完整实施完成。
