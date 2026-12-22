# auth 公共契约

**状态：** 已建立，待 auth 提供方与集成窗口采纳（行为保持抽取）。
**维护方：** 契约窗口唯一维护；其他窗口只读，变更需提交申请。
**位置：** `gateway/internal/contracts/auth/`。

## 1. 契约内容

| 文件 | 内容 |
|---|---|
| `types.go` | `KeyInfo` DTO、`Service.Authenticate(ctx, token string) (KeyInfo, error)`、`ErrInvalidCredentials` |
| `mock.go` | 标准 `MockService`，含 `AuthenticateFunc` |
| `contract_test.go` | 调用方经接口调用、原始 token 透传、Mock 错误行为、提供方错误转换、哨兵语义、DTO 形状 |

## 2. 兼容性

- `KeyInfo` 字段（`APIKeyID`、`TenantID`、`UserID`）与当前 `store.KeyInfo` 逐字一致，均为 `string`，不带 JSON tag。
- `Service.Authenticate` 接收**原始 token**，哈希由提供方完成；调用方不再依赖 `auth.HashKey` 或 `store.GetAPIKeyInfo`。
- 缺失或格式错误的 `Authorization` 头仍由 HTTP 中间件处理，不进入本契约；本契约只覆盖已提取出 Bearer token 之后的身份解析。
- Key 不存在、非 active 或数据库错误统一由提供方转换为 `ErrInvalidCredentials`，调用方据此维持当前 401（`"invalid API key"`）响应；本契约不改变 HTTP 错误 Schema。
- 不改变数据库结构、迁移或鉴权行为。

## 3. 影响模块

- `auth`（提供方，待抽取）：实现 `Service`，负责 SHA-256 哈希与 `api_keys` 查询及错误转换；契约窗口未修改模块。
- `httpapi`（调用方）：经注入的 `contractauth.Service` 获取 `KeyInfo`，`errors.Is(err, contractauth.ErrInvalidCredentials)` 时返回 401。
- 集成窗口：构造提供方并注入中间件，统一错误哨兵。

## 4. Mock 使用方式

```go
mock := &contractauth.MockService{
    AuthenticateFunc: func(ctx context.Context, token string) (contractauth.KeyInfo, error) {
        // 断言传入的是原始 token；返回身份或 contractauth.ErrInvalidCredentials
        return contractauth.KeyInfo{APIKeyID: "key-1", TenantID: "tenant-1", UserID: "user-1"}, nil
    },
}
svc := mock // 满足 contractauth.Service，可注入中间件/调用方
```

未配置 `AuthenticateFunc` 时返回 `Authenticate is not configured`，避免把未配置的 Mock 误判为鉴权成功。

## 5. 提供方实现要求

1. 对传入的原始 token 计算 SHA-256 并以十六进制编码（与当前 `auth.HashKey` 一致）。
2. 以该哈希查询 `api_keys` 中 `status = 'active'` 的记录，映射为 `KeyInfo`。
3. 任何查询失败（无行、非 active、数据库错误）都返回 `contractauth.ErrInvalidCredentials`，不向外暴露原始错误、token 或哈希。
4. 不在错误文本或日志中记录 token、哈希或完整凭据。
5. 实现后补跑提供方契约测试，确认经 `contractauth.Service` 接口调用与哨兵识别一致。
