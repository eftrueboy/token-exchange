# M1 状态机：现状与建议

**状态：** 当前实现已记录；建议状态尚未确认
**运行验证：** 未执行

## 1. 当前请求状态

`request_logs.status` 当前只有两个写入值：

| 状态 | 当前含义 | 问题 |
|---|---|---|
| `success` | 非流式上游调用成功，或流式读取循环退出 | 流式正常结束、上游断开、客户端取消和写客户端失败无法区分 |
| `error` | 非流式上游调用失败 | 流式首包失败不写日志；鉴权、别名和请求校验失败不写日志 |

数据库没有状态 CHECK，代码也没有统一状态迁移函数。

## 2. 当前尝试模型

每次请求生成一个 `request_id` 和一个 `attempt_id`，但没有独立的 attempt 表或 attempt 状态。

当前无法表达：

- 同一请求的多个上游尝试。
- 每个 attempt 的 Provider、状态、错误和耗时。
- 重试或 Failover 前后关系。
- 哪个 attempt 输出了内容。

这与 M1 Scope 的 request/attempt 分层要求不一致，属于 D-01。

## 3. 当前流式路径

```text
接收请求
  -> 校验鉴权、JSON、模型别名
  -> 请求上游流
  -> 上游首包失败：返回 502，仅更新指标，不写请求日志
  -> 上游首包成功：立即向客户端发送 200 和 SSE 头
  -> 逐行读取、转发、尝试截获 Usage
  -> 读取循环退出
  -> 固定写入 request_logs.status = success
  -> 写入 usage_events.status = success
```

循环退出没有区分：

- 正常 EOF。
- 上游连接中断。
- 客户端取消。
- 写客户端失败。
- SSE 读取错误。

## 4. 当前 Usage 状态

`usage_events` 实际使用：

| 字段 | 当前值 |
|---|---|
| `usage_source` | `actual` 或 `unknown` |
| `status` | 固定 `success` |
| `usage_details` | 原始 Usage JSON 或 `{}` |

问题：

- 请求取消后，已收到的 Usage 仍可能被保存，但请求被记为成功。
- `unknown` 只表示没有收到 Usage，不表示请求失败。
- 请求成功与用量确定被混在一个状态字段中。
- 没有 `estimated` 状态。
- 没有标准化输入、输出、缓存和推理 Token 字段。

## 5. 建议状态模型

以下为设计建议，须在 D-01、D-06 确认后实施。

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
