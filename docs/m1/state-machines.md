# M1 状态机：现状与建议

**状态：** 当前实现已按 2026-12-24 代码事实更新；§5 为后续阶段的目标状态模型（D-01/D-06 方向已确认，M1 物理存储按 D-11 零迁移执行）
**运行验证：** 真实 PostgreSQL 17、HTTP 级流式事实回归与端到端浏览器验收已执行，见 `docs/m1/test-plan.md` §32、§35

## 1. 当前请求状态

`request_logs.status` 写入 `success` / `error` 两个值；细分类别由 `error_code` 承载（D-11）：

| `status` | `error_code` | 含义 |
|---|---|---|
| `success` | `''` | 非流式或流式正常完成 |
| `error` | `upstream_error` | 非流式上游失败 |
| `error` | `upstream_transport_error` | 流式首包前上游建连/传输失败 |
| `error` | `client_cancelled` | 首包前或首包后客户端取消（计入 `success_rate` 分母但不计成功） |
| `error` | `downstream_write_error` | 写客户端失败 |
| `error` | `upstream_disconnect` | 上游流中途非预期结束 |
| `error` | `upstream_timeout` / `upstream_read_error` | 流式读取超时或读取失败 |

数据库没有状态 CHECK，代码也没有统一状态迁移函数；终态由 `contractfacts.Service` 的 `FinalizeNonStream` / `FinalizeStream` 幂等落库，冲突返回 `ErrFactConflict`。鉴权、限流与模型别名校验失败不写请求日志。

## 2. 当前尝试模型

每次请求生成一个 `request_id` 和一个 `attempt_id`，但没有独立的 attempt 表或 attempt 状态。

当前无法表达：

- 同一请求的多个上游尝试。
- 每个 attempt 的 Provider、状态、错误和耗时。
- 重试或 Failover 前后关系。
- 哪个 attempt 输出了内容。

这与 M1 Scope 的 request/attempt 分层要求不一致，属于 D-01，延后到 M2/M3。

## 3. 当前流式路径

```text
接收请求
  -> 校验鉴权、JSON、模型别名
  -> 请求上游流（r.Context() 取消传播到上游）
  -> 首包前上游失败/取消：FinalizeStream 落 error + error_code + unknown，
     非取消返回 502（最终化失败返回 500），取消不写响应
  -> 发送 200 + SSE 头（此后不改状态码、不切 Provider、不伪造 [DONE]）
  -> 逐行转发并截获 Usage，保存 readErr / writeErr / ctxErr
  -> 单一入口按 ctx 取消 > 写失败 > 正常 EOF/[DONE] > 读错误 裁决
  -> 10s 脱离客户端取消的有界上下文内一次性 FinalizeStream：
     同事务写 request_logs 与一条 usage_events，固定锁顺序 request_logs -> usage_events
  -> 首包后最终化失败仅记录日志与指标，不重试、不 fail-stop（D-12）
```

已知残差：SSE 仍按单行 `data:` 解析（多行 `data:`、末尾无换行、非 JSON `data:` 边界未扩展）；流式中途进程退出丢未最终化事实由 D-12 决定 M1 披露接受。

## 4. 当前 Usage 状态

`usage_events` 实际使用：

| 字段 | 当前值 |
|---|---|
| `usage_source` | `actual` / `unknown` / `invalid`（`NormalizeUsage` 分类，Token 仅接受非负 `int64`，不补零） |
| `status` | 固定 `success`，仅表示事实行写入成功，不表示请求成功 |
| `usage_details` | 规范化 Usage JSON；非法 JSON 原文保存在 `raw_payload` |

`004_usage_idempotency.sql` 建立 `(request_id, attempt_id, event_type)` 唯一索引，保证每请求每 attempt 至多一条 `llm_call` 事实；取消但已确认的合法 Usage 仍保留 `actual`（D-06）。当前没有 `estimated` 状态，也没有标准化输入/输出/缓存/推理 Token 列。

## 5. 后续阶段目标状态模型

以下为设计建议，非 M1 物理存储；M1 按 D-11 采用零迁移方案 1 等价表达，独立 `cancelled` 终态与 `usage_status`/`ttft_ms` 列延后到 M2/M3。

### 5.1 请求状态

| 状态 | 含义 |
|---|---|
| `accepted` | 已通过基础校验，尚未确认最终结果 |
| `running` | 正在执行一个或多个 attempt |
| `succeeded` | 协议交互正常完成 |
| `failed` | 在上游或网关错误下终止 |
| `cancelled` | 客户端主动取消 |

建议合法迁移：

```text
accepted -> running -> succeeded
accepted -> running -> failed
accepted -> running -> cancelled
accepted -> failed
accepted -> cancelled
```

具体允许的直接迁移需结合鉴权失败是否落库、取消时点及计费语义确认。

### 5.2 Attempt 状态

| 状态 | 含义 |
|---|---|
| `started` | 已开始调用某个 Provider |
| `succeeded` | 本次上游调用正常完成 |
| `failed` | 本次上游调用失败 |
| `cancelled` | 本次调用被取消 |
| `abandoned` | 已切换 Provider，旧 attempt 不再继续 |

建议合法迁移：

```text
started -> succeeded
started -> failed
started -> cancelled
started -> abandoned
```

已经开始向客户端输出内容的 attempt 不得被不安全地替换或重试。

### 5.3 Usage 状态

| 状态 | 含义 |
|---|---|
| `actual` | 从上游获得可验证的实际 Usage |
| `estimated` | 通过明确规则估算，必须保留估算来源 |
| `unknown` | 未获得足够信息 |
| `invalid` | 上游值存在但不能作为有效计量事实使用 |

Usage 状态应独立于请求状态。例如请求成功但 Usage 未知，应记录为请求成功、Usage 未知，而不是强行二选一。

## 6. 状态机验证要求

- 非法迁移必须被拒绝。
- 终态不能被普通更新覆盖。
- 并发完成、取消和重试必须通过事务、条件更新或锁保证一致性。
- 状态变化必须保留时间、错误分类和关联 attempt。
- 必须区分正常 EOF、上游错误、客户端取消和下游写失败。
- 测试必须覆盖取消与成功竞争、重复完成、重试后终态和乱序事件。
