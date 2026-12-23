# auth 模块（API Key 鉴权提供方）

**状态：** 已实现并集成；行为保持抽取，未修改公共契约、HTTP Schema、数据库结构或迁移。
**风险等级：** R2（鉴权）。仅搬迁既有鉴权语义并实现 `gateway/internal/contracts/auth.Service`。
**规范依据：** `AGENTS.md`、`docs/engineering/ENGINEERING_RULES.md` 第二十一章、`gateway/internal/contracts/auth/README.md`。
**代码位置：** `gateway/internal/modules/auth/`。

## 1. 职责

本模块是 API Key 身份解析的唯一提供方，负责：

- 对调用方传入的**原始 token** 计算 SHA-256 并以小写十六进制编码（与旧 `auth.HashKey` 逐字节一致）。
- 构造时接收可选的禁用哈希集合（如生产模式下主控注入 `config.DemoAPIKeyHash`）；在 `Authenticate` 中用 `crypto/subtle.ConstantTimeCompare` 与每个禁用哈希恒定时间比对，命中则**不查询 Repository**，直接返回 `contractauth.ErrInvalidCredentials`，不记录或返回任何凭据/哈希。
- 未命中禁用集合时，通过模块内只读 `Repository` 查询 `api_keys` 中 `key_hash = $1 AND status = 'active'` 的记录，映射为 `contractauth.KeyInfo`（`id → APIKeyID`、`tenant_id → TenantID`、`user_id → UserID`）。
- 将无行、非 active、任何数据库错误统一转换为 `contractauth.ErrInvalidCredentials`，且不泄露 token、哈希或底层错误。

不负责：

- `Authorization` 头的提取与格式校验（仍由 HTTP 中间件处理，缺失或格式错误返回 401 `"missing or invalid Authorization header"`）。
- HTTP 状态码、响应体与 Admin Token 鉴权；不引入日志、缓存、限流、Key 过期或轮换。
- 数据库迁移、表结构变更、写操作或其他模块拥有的表。

## 2. 依赖与公开 API

| 名称 | 说明 |
|---|---|
| `contractauth.Service` | 只读依赖的公共契约；本模块的 `*service` 与 `NewService` 返回值满足该契约 |
| `Repository` | 模块内只读端口：`GetAPIKeyInfo(ctx, keyHash) (contractauth.KeyInfo, error)` |
| `PostgresRepository` / `NewPostgresRepository(database.Querier) *PostgresRepository` | 基于共享只读接口 `infra/database.Querier` 的 `api_keys` 查询实现 |
| `NewService(Repository, ...string) contractauth.Service` | 模块构造器，可变参数兼容既有单参数调用；可选参数为 SHA-256 小写十六进制禁用哈希集合（构造时去空白并转小写，运行期只读）。生产装配为 `NewService(NewPostgresRepository(deps.Store.DB()))`，生产门禁时追加禁用哈希 |

依赖方向：`modules/auth → contracts/auth`、`modules/auth → infra/database`（均为只读依赖）。`database.Querier` 仅暴露 `Query` / `QueryRow`，从类型层面保证本模块无法写入。不依赖 `httpapi`、`store`、`internal/auth` 或其他业务模块；不新增任何第三方依赖、表或迁移。

## 3. 错误语义

| 场景 | Repository 返回 | `Service.Authenticate` 返回 |
|---|---|---|
| 哈希命中禁用集合 | 不调用 | `contractauth.ErrInvalidCredentials`（零值 `KeyInfo`） |
| 命中 `status='active'` 的 `key_hash` | 完整 `KeyInfo`, `nil` | 同一 `KeyInfo`, `nil` |
| Key 不存在（`pgx.ErrNoRows`） | 错误 | `contractauth.ErrInvalidCredentials` |
| 哈希匹配但 `status != 'active'` | `pgx.ErrNoRows` | `contractauth.ErrInvalidCredentials` |
| 数据库不可用、上下文取消、扫描失败等 | 原始数据库错误 | `contractauth.ErrInvalidCredentials` |

不变量：

- 失败时返回零值 `contractauth.KeyInfo` 与**精确的** `contractauth.ErrInvalidCredentials` 哨兵（调用方可用 `errors.Is` 或 `==` 识别）；禁用哈希阻断与无效 Key 对调用方等价，均维持 401 `"invalid API key"`。
- 禁用哈希比较采用 `crypto/subtle.ConstantTimeCompare`，遍历全集合不提前返回；禁用集合在构造后只读，可安全并发读取。
- 错误文本恒定，不包含原始 token、SHA-256 哈希、底层数据库错误或部分身份字段；模块不写日志，避免凭据泄露。
- 行为保持：与旧 `auth.Middleware` + `store.GetAPIKeyInfo` 一致，所有鉴权查询失败对调用方等价，调用方维持 401 `"invalid API key"`（`docs/m1/api.md` 错误表）。

## 4. 装配与旧代码移除状态

集成已完成：

1. `httpapi.Deps.AuthService` 使用 `contractauth.Service`，由 `main` 构造 `authmodule.NewService(authmodule.NewPostgresRepository(st.DB()))` 注入。
2. Bearer 中间件保留前缀校验与 401 文案，仅将原始 token 交给 `Authenticate`；失败统一返回 401 `"invalid API key"`。
3. 中间件写入 `contractauth.KeyInfo`，`chat.go` 使用同一契约类型。
4. 旧 `gateway/internal/auth/auth.go` 与 `store.KeyInfo`、`store.GetAPIKeyInfo` 已移除。
5. 集成测试使用 `contractauth.MockService` 覆盖缺失/错误 Header、哨兵/任意错误、成功上下文和完整装配链路。

## 5. 测试与验证

模块内测试文件：

- `service_test.go`（无数据库）：SHA-256 向量（含 `migrations/002_api_keys.sql` 的固定演示 Key 哈希）、原始 token 哈希化、上下文透传、身份字段映射、`pgx.ErrNoRows` / 非 active / 连接失败 / 扫描失败统一转换为哨兵且不泄露凭据，以及禁用哈希零 repo 查询阻断、正常 Key 放行、多禁用哈希（含大小写/空白归一化）与恒定时间比较路径边界用例。
- `contract_test.go`（真实提供方契约测试，无数据库为主）：编译期断言 `*service`、`NewService`、`PostgresRepository` 与 `contractauth.Service` / `Repository` 一致；经 `contractauth.Service` 接口调用验证原始 token 哈希、哨兵身份、包装后 `errors.Is` 与无泄露；含 1 个真实 PostgreSQL 契约测试（缺 `TEST_DATABASE_URL` 跳过）。
- `postgres_test.go`（真实 PostgreSQL）：临时 schema + 正式迁移 `001`～`004`，覆盖演示 Key、自定义 active Key、缺失/空/哈希当 token/禁用/吊销 Key、Repository 直接返回 `pgx.ErrNoRows`、取消上下文与关闭连接池导致的数据库错误转换。

本窗口执行结果（在 `.worktrees/auth` 下，退出码均为 0）：

- `go -C gateway test ./...`：全量通过；`modules/auth` 6 个无数据库测试通过、4 个 PostgreSQL 测试 SKIP（`TEST_DATABASE_URL` 未设置）。
- `go -C gateway vet ./...`：通过。
- `gofmt -l gateway/internal/modules/auth`：无输出。

主控已在本地 PostgreSQL 执行并通过 4 个数据库测试；独立审核未发现代码阻塞：

```sh
TEST_DATABASE_URL='postgres://user:password@host:5432/database?sslmode=disable' \
  go -C gateway test -v ./internal/modules/auth
```

测试会创建并删除随机命名的 `auth_test_*` 临时 schema，需具备建 schema 及 `pgcrypto` 权限，不接触业务 schema。

## 6. 已知限制与待确认事项

- 不区分数据库故障与无效 Key（均返回 `ErrInvalidCredentials` / 401 `"invalid API key"`），这是当前契约与 `docs/m1/api.md` 的行为保持要求。`docs/m1/test-plan.md` 第 4 节 P1 中“鉴权数据库故障与无效 Key 的响应不同”为后续目标，与当前已确认契约存在冲突，如需改变须经项目负责人批准并由契约窗口修订契约，本模块不得自行调整。
- 仅按 `status = 'active'` 过滤与启动期注入的禁用哈希集合阻断；无 Key 过期、配额、动态撤销列表、缓存或审计日志。禁用哈希由集成入口按环境装配，生产模式需由主控传入 `config.DemoAPIKeyHash`。
- 独立交叉审核、人工批准及真实 PostgreSQL 验收由主控窗口/审核方完成；本窗口未执行数据库迁移或部署操作。
