# ratelimit 公共契约

**状态：** 已建立，待 Redis 限流提供方与集成窗口采纳（D-07：M1 接入 Redis）。
**维护方：** 契约窗口唯一维护；其他窗口只读，变更需提交申请。
**位置：** `gateway/internal/contracts/ratelimit/`。

## 1. 契约内容

| 文件 | 内容 |
|---|---|
| `types.go` | `Decision{Allowed, RetryAfter}`、`RetryAfterSeconds()`、`Limiter` 接口 |
| `mock.go` | 标准 `MockLimiter`，含 `AllowFunc`，未配置显式报错 |
| `contract_test.go` | `RetryAfterSeconds` 边界、调用方经接口调用、subject 透传、429 不写事实、后端错误 fail-open、Mock 行为、提供方桩与契约形状 |

## 2. 兼容性

- 已确认参数：按服务端 `APIKeyID` 限流，滑动窗口 RPM，默认 60 RPM；`Allow(ctx, subject)` 的 `subject` 是服务端 APIKeyID，契约与实现均不接触明文 Key 或 Key 哈希。
- `Decision.RetryAfterSeconds()` 将 `RetryAfter` 向上取整到整秒且至少 1 秒（零值、负值或亚秒均为 1），供调用方生成 429 的 `Retry-After` 头。
- **Redis 后端错误由调用方按 fail-open 处理**：`Limiter.Allow` 返回 `error` 表示后端不可用或查询失败，不表示配额耗尽；调用方应放行请求并记录错误/指标，不得把后端错误转为 429。
- `Allowed=false` 且 `err=nil` 才是正常限流拒绝；调用方映射为 HTTP 429，**不写请求/Usage 事实**（不发 `FinalizeNonStream` / `FinalizeStream`）。
- 不改变 HTTP 请求/响应 Schema、数据库结构或迁移；契约本身不依赖 Redis 客户端或 `net/http`。

## 3. 影响模块

- `ratelimit`（提供方，Redis 实现）：实现 `Limiter`，按 APIKeyID 维护滑动窗口 RPM；契约窗口未修改模块。
- `httpapi` / 编排层：在鉴权后取得 APIKeyID 调用 `Allow`，按 fail-open 与 429 不写事实策略处理；测试使用 `MockLimiter`。
- 集成窗口：构造 Redis 提供方并注入调用方，配置默认 60 RPM。

## 4. Mock 使用方式

```go
mock := &contractratelimit.MockLimiter{
    AllowFunc: func(ctx context.Context, subject string) (contractratelimit.Decision, error) {
        // subject 为服务端 APIKeyID；返回拒绝决策或 Redis 后端错误
        return contractratelimit.Decision{Allowed: false, RetryAfter: 1500 * time.Millisecond}, nil
    },
}
limiter := mock // 满足 contractratelimit.Limiter
```

未配置 `AllowFunc` 时返回 `Allow is not configured`，避免把未配置的 Mock 误判为放行或拒绝。

## 5. 提供方实现要求

1. 以 `subject`（服务端 APIKeyID）为限流键实现滑动窗口 RPM，默认 60 RPM（可由配置覆盖）；不接收、不记录、不推导明文 Key 或 Key 哈希。
2. 使用带界上下文访问 Redis；成功配额内返回 `Decision{Allowed: true}`，被拒绝时返回 `Decision{Allowed: false, RetryAfter: <剩余窗口时间>}` 且 `err=nil`。
3. Redis 连接错误、超时、脚本执行失败等后端错误原样返回（可包装但保持可诊断），**不得**自行吞掉并放行或转换为拒绝；fail-open 策略由调用方统一执行。
4. 不写任何数据库事实行；429 与后端错误均不得伪造请求/Usage 事实。
5. 实现后补跑提供方契约测试与 Redis 集成测试（滑块窗口、默认 60 RPM、后端错误透传）。
