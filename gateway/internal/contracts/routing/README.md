# routing 公共契约

**状态：** 已建立，待 routing 提供方与集成窗口采纳（行为保持抽取）。
**维护方：** 契约窗口唯一维护；其他窗口只读，变更需提交申请。
**位置：** `gateway/internal/contracts/routing/`。

## 1. 契约内容

| 文件 | 内容 |
|---|---|
| `types.go` | `Alias` DTO（`Provider`、`UpstreamModel`）、`Service.LookupAlias(ctx, alias string) (Alias, error)` |
| `mock.go` | 标准 `MockService`，含 `LookupAliasFunc` |
| `contract_test.go` | 调用方经接口调用、Mock 参数与错误行为、提供方桩、404 映射、DTO 形状 |

## 2. 兼容性

- `Alias` 字段（`Provider`、`UpstreamModel`）与当前 `store.Alias` 逐字一致，均为 `string`，不带 JSON tag。
- 本契约不引入新的错误语义或哨兵；调用方保持现状：任何 `LookupAlias` 错误都映射为 404（`unknown model alias: <alias>`）。
- 不改变 HTTP 错误 Schema、数据库结构、迁移或路由行为。

## 3. 影响模块

- `routing`（提供方，待抽取）：实现 `Service`，沿用现有 `model_aliases` 查询；契约窗口未修改模块。
- `httpapi`（调用方）：把 `AliasLookup` / 默认 `Store` 的依赖替换为 `contractrouting.Service`，仍将错误映射为 404。
- 集成窗口：构造提供方并注入 `httpapi.Deps`。

## 4. Mock 使用方式

```go
mock := &contractrouting.MockService{
    LookupAliasFunc: func(ctx context.Context, alias string) (contractrouting.Alias, error) {
        // 断言 alias，返回路由结果或原始错误（调用方仍映射为 404）
        return contractrouting.Alias{Provider: "tokenhub", UpstreamModel: "upstream-model"}, nil
    },
}
svc := mock // 满足 contractrouting.Service，可注入 chat handler
```

未配置 `LookupAliasFunc` 时返回 `LookupAlias is not configured`，避免把未配置的 Mock 误判为成功解析。

## 5. 提供方实现要求

1. 按现有语义查询 `model_aliases`：`alias = $1 AND enabled = TRUE`，取出 `provider` 与 `upstream_model`。
2. 原样返回查询错误（如无行、数据库错误），不新增哨兵、不包装成新错误类型。
3. 不改变调用方的 404 映射，也不改变请求日志中的 Provider / UpstreamModel 取值。
4. 实现后补跑提供方契约测试，确认经 `contractrouting.Service` 接口调用行为一致。
