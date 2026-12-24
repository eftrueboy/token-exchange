# M1 测试计划与证据记录

**状态：** 计划与已执行证据记录
**本轮执行情况：** Go 单元/契约/HTTP、真实 PostgreSQL/Redis 集成、迁移执行器与 004 预检演练、竞态检测、真实上游故障演练、前端 lint/build、端到端浏览器验收与演示脚本/性能采样均已执行；生产库迁移与备份恢复演练仍未执行

## 1. 当前测试现状

- 已有 `gateway/internal/httpapi/`、`gateway/internal/modules/` 与 `gateway/internal/contracts/` 下的单元、契约和 HTTP 测试；auth/routing/facts/adminapi 已有真实 PostgreSQL 集成测试。
- GitHub Actions `.github/workflows/ci.yml` 包含 `backend`（`CGO_ENABLED=0`）与 `race`（`CGO_ENABLED=1`，`go test -race -count=1 ./...`）两个 job。
- Compose 已包含迁移服务、版本与校验和记录，并有真实迁移执行器的失败回滚/校验和冲突/004 预检演练。
- 前端无自动化单测；已有 Playwright 端到端浏览器回归（`web/e2e/console.spec.ts`，CI `e2e` job 自动执行），并通过 `npm run lint` / `npm run build`（§35、§37）。
- 生产数据库预检、备份恢复演练与维护窗口执行仍未执行（§34）。

当前关键业务路径已有较完整自动化与运行证据（端到端浏览器回归已纳入 CI `e2e` job），但生产迁移与正式性能基线仍未纳入 CI，且 D-12 已确认 M1 接受进程退出残余风险，不能据此把 M1 标记为已通过验收。

## 2. 测试分层

| 层级 | 目的 | 主要范围 |
|---|---|---|
| 单元测试 | 验证纯逻辑和边界 | JSON 改写、SSE 解析、Usage 提取、状态迁移、错误分类 |
| HTTP 测试 | 验证 Handler 和中间件 | 鉴权、参数、状态码、响应头、Admin 契约 |
| Provider 测试 | 验证上游交互 | 超时、429、5xx、连接中断、响应体限制 |
| PostgreSQL 集成测试 | 验证真实存储行为 | 迁移、约束、事务、幂等、并发完成 |
| 故障测试 | 验证异常路径 | 取消、断开、数据库故障、进程退出 |
| 前端测试 | 验证关键交互 | 登录、401、SSE 分块、中止、错误态、竞态 |
| 端到端测试 | 验证完整链路 | 登录、Playground、请求记录、Usage、Dashboard |
| 性能测试 | 获得可引用数据 | 并发、吞吐、延迟、内存、连接使用 |

## 3. P0 正确性测试

### 3.1 流式与取消

- 首个 SSE 数据块及时到达客户端。
- `[DONE]` 正确转发。
- 多行 `data:` 正确解析。
- 最后事件无末尾换行时不丢失。
- 首包前取消会关闭上游请求。
- 首包后取消不会被记录为成功。
- Usage 前取消与 Usage 后取消分别记录。
- 上游中途断开不会记录为成功。
- 写客户端失败不会记录为成功。

### 3.2 请求与用量事实

- 非流式成功产生一条请求记录和对应 Usage。
- 非流式失败产生失败记录，不产生虚假成功 Usage。
- 流式首包失败产生请求记录。
- 请求记录和 Usage 要么同时提交，要么按明确策略补偿。
- 重复执行不产生重复事件。
- 数据库写失败不会被静默忽略。
- 原始异常 Usage 不导致 Admin 聚合崩溃。

### 3.3 状态机

- 成功、失败、取消和 abandoned 可区分。
- 终态不被重复完成或迟到事件覆盖。
- 取消与成功竞争时结果符合确认后的状态机。
- 一个请求的多个 attempt 可分别查询。
- 请求状态与 Usage 状态互不混淆。

## 4. P1 功能测试

- 有效、无效、缺失和禁用 API Key。
- 鉴权数据库故障与无效 Key 的响应不同。
- 别名不存在与数据库故障的响应不同。
- 至少两个 Provider 可通过统一 API 访问。
- 别名实际选择正确 Provider。
- 默认渠道、禁用渠道和优先级符合确认后的规则。
- RPM 限流返回标准 429。
- 非流式总超时和流式空闲超时生效。
- 重试次数受限，流式输出后不切换 Provider。
- 健康检查反映真实依赖状态。
- 优雅退出停止接收新请求并等待或终止进行中的请求。

## 5. 数据库测试

必须使用真实 PostgreSQL 验证：

- `001`、`002`、`003` 在空数据库按顺序执行。
- 重复执行迁移的行为符合设计。
- 主键、唯一键、外键和 CHECK 实际建立。
- 重复事件写入被数据库拒绝或按设计去重。
- 事务回滚不留下半条请求或半条用量事实。
- 并发请求不会产生重复 attempt 或非法终态。
- 历史数据迁移前后完整性可核验。

不得只依赖代码或 Mock 证明数据库约束存在。

## 6. 前端测试

- 登录区分 401、5xx、网络错误和非 JSON 200。
- Token 失效后统一退出。
- 多标签登录状态行为符合设计。
- Playground 非流式成功、空响应和错误响应。
- SSE 分块、多行 data、末尾无换行和 Usage 块。
- 中止不会复用上一次流式内容。
- 失败轮次不会重复进入下一次上下文。
- Dashboard 首次失败不显示为真实零数据。
- 快速切换时间范围或 limit 时旧响应不覆盖新结果。
- 模型价格多版本具有唯一 key 和明确生效时间。

## 7. 端到端验收场景

1. 空数据库启动并完成迁移。
2. 使用有效 API Key 完成非流式调用。
3. 使用有效 API Key 完成流式调用。
4. 客户端取消流式调用。
5. 模拟上游超时、429、500 和断开。
6. 切换至少两个 Provider。
7. 触发 RPM 限流。
8. 在 Admin 后台核对请求、Usage、趋势和模型信息。
9. 重启服务并核验事实不丢失、不重复。
10. 按演示脚本从零执行完整流程。

## 8. 质量门禁

计划中的最低门禁：

- Go 编译和静态检查。
- 后端单元测试。
- PostgreSQL 集成测试。
- R2 相关并发和故障测试。
- 前端类型检查、lint 和构建。
- 前端关键交互测试。
- Git Diff 审查。
- R2 独立交叉审核。

具体 CI 命令需在测试体系建立后确认，当前不得虚构已存在的脚本。

## 9. 测试报告模板

每次测试报告必须包含：

```text
任务与风险等级：
提交与工作区状态：
测试环境与版本：
实际命令：
退出码：
通过用例：
失败用例：
跳过用例及原因：
未执行用例及原因：
数据库约束验证：
已知局限：
结论：
```

## 10. 本次证据记录

| 检查 | 结果 |
|---|---|
| 静态代码审查 | 已完成，见 `acceptance.md` |
| Go 基线单元测试 | `go -C gateway test ./...`，退出码 0；`httpapi` 和 `provider` 包通过，共 10 个测试 |
| Go 静态检查 | `go -C gateway vet ./...`，退出码 0 |
| Go 竞态测试 | 历史未执行：`CGO_ENABLED=0`，且环境无 gcc；已由 CI 独立 `race` job 补齐，见 §29 |
| 迁移脚本语法 | `sh -n migrations/run.sh`，退出码 0 |
| 迁移执行器模拟测试 | 最终通过：首次执行、重复执行、校验和不匹配、psql 失败传播；psql 为 Mock，不代表真实 SQL 验证 |
| 模拟测试过程 | 测试工具先后遇到 Windows Python 别名、Mock 校验和固定值、MSYS 路径转换问题；修正测试工具后通过。另修复了执行器未映射 `PGUSER`/`PGDATABASE` 的实际问题并复验 |
| Compose YAML 解析 | 未执行成功：环境无 PyYAML，且无 Docker，无法使用 `docker compose config` |
| Docker 镜像构建 | 用户 WSL 执行成功：Gateway 镜像构建完成，CA 证书步骤成功 |
| 首次 Compose 启动 | 用户 WSL 执行失败：迁移容器访问私有 Unix Socket，`exit 2`；Gateway 被正确阻止启动 |
| Socket 连接修复 | 用户 WSL 复验通过：TCP 迁移启动、重复执行跳过和 Gateway 健康检查均符合预期 |
| PostgreSQL 集成测试 | 基础迁移已有 WSL 人工证据；自动化集成、失败回滚和校验和冲突测试仍未执行 |
| 前端安装 | 未执行 |
| 前端构建 | 未执行 |
| 前端 lint | 未执行 |
| 浏览器端到端测试 | 未执行 |
| 性能测试 | 未执行 |

## 11. 第一阶段非流式事实链路证据（2026-12-22）

- `go -C gateway test -v ./internal/modules/facts`：退出码 0；Usage 归一化与 5 个 PostgreSQL 测试已在本地 PostgreSQL 执行通过。
- `go -C gateway test ./...`：退出码 0。
- `go -C gateway vet ./...`：退出码 0。
- 独立静态审核：三轮；前两轮阻塞已修复，第三轮未发现新的代码层面阻塞项。
- 真实 PostgreSQL 约束、事务回滚、并发和溢出测试：已在本地 PostgreSQL 执行通过；生产迁移执行器与维护窗口演练仍未执行。
- 故障注入：Usage 写入失败并验证回滚的数据库用例已执行通过；进程级故障注入未执行。
- 结论：代码、契约与集成已完成，真实 PostgreSQL 验证通过；生产迁移预检与演练仍未完成，暂不具备上线条件。详细范围见 `partial-facts-scope.md`。

## 12. Admin API 模块化试点证据（2026-12-22）

- `go -C gateway test -v ./internal/modules/adminapi ./internal/modules/facts`：退出码 0；Admin HTTP 契约测试、9 个 Admin PostgreSQL 测试和 5 个事实 PostgreSQL 测试均在本地 PostgreSQL 执行通过。
- `go -C gateway test ./...`：退出码 0。
- `go -C gateway vet ./...`：退出码 0。
- 独立静态审核：发现读模型边界、数据库测试缺口和跨模块测试依赖；读模型例外已获项目负责人批准并写入规范，Overview 测试已迁入 `adminapi`，六个查询均已补充 PostgreSQL 测试。
- 真实 PostgreSQL 查询验证：已在本地 PostgreSQL 执行通过，六个查询、空表、非法 Token 和聚合饱和均覆盖。
- 前端构建与浏览器测试：未执行；本轮未修改前端，且对外 API 契约保持不变。

## 13. facts 契约与模块集成证据（2026-12-22）

- `contracts/facts` 已建立 `Service`、DTO、`ErrFactConflict` 与 `MockService`，`NormalizeUsage` 纳入契约。
- `modules/facts` 已实现契约；`httpapi` 只依赖 `contractfacts.Service`，不导入模块实现。
- 旧 `store/facts.go`、`usage.go` 及旧测试已从主工作区移除。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- 真实 PostgreSQL：`modules/facts` 5 个测试、`modules/adminapi` 9 个测试通过。
- 独立集成审核：治理阻塞关闭，未发现代码层面阻塞。
- 生产迁移预检与维护窗口演练：未执行，仍为上线前置条件。

## 14. auth/routing 契约与集成证据（2026-12-22）

- `contracts/auth` 与 `contracts/routing` 已建立，模块提供方已采纳。
- `httpapi` 的 Bearer 中间件和别名查询已切换到契约服务；旧 `internal/auth`、Store 鉴权与别名查询已移除。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- 真实 PostgreSQL：`modules/auth` 4 个测试、`modules/routing` 2 个测试通过。
- 独立审核：模块与集成均未发现代码层面阻塞。
- 本批为行为保持集成，不改变 401、404、HTTP Schema 或数据库结构；生产迁移与部署未执行。

## 15. provider 与流式事实集成证据（2026-12-22）

- `contracts/provider` 与 `modules/provider` 已建立，TokenHub 行为保持迁入模块；旧 `internal/provider` 已移除。
- `contracts/facts.Service.FinalizeStream` 已实现；流式最终化复用事务、幂等、冲突和 10 秒脱离取消上下文。
- 流式取消/断开记录 `error + client_cancelled` 或对应错误码，并保留合法 `actual` Usage；非流式错误仍强制 `unknown`。
- Usage 多块按完整度优先；不伪造 `[DONE]`，不新增 SSE 错误事件，不在 200 后改状态码。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- 真实 PostgreSQL：`modules/facts` 7 个测试通过；其余模块数据库测试保持通过。
- 独立审核：首包前调用期间取消、写失败 Usage 保留、包装错误分类阻塞均已关闭。
- 未执行：真实上游 SSE、并发/故障注入、004 生产迁移预检与演练、生产部署。

## 17. inference 应用模块重构证据（2026-12-22）

- `contracts/inference` 已建立 `Service`、`StreamSink`、`ProviderResolver`、`Observer` 和 HTTP 无关错误码。
- `modules/inference` 已接管非流式/流式编排、Usage 选择、终态分类和 Facts 最终化；不依赖 `net/http`、Prometheus 或 Store。
- `transport/sse` 已独立实现原始行读取、Usage 提取和 `[DONE]` 识别。
- HTTP 层已薄化为 `chat_handler.go` 与 `stream_writer.go`，只做协议适配和错误码映射。
- `observability.Observer` 接管指标和结构化日志，持久化失败日志包含 `request_id`、`attempt_id`、`phase`。
- 旧 `httpapi/chat.go`、`store/queries.go`、`lifecycle.go` 已删除。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- 真实 PostgreSQL 全量回归通过。
- 独立审核：日志追踪字段恢复，未发现代码层面阻塞。

## 18. 静态多 Provider 证据（2026-12-23）

- `OpenAICompatible` 支持具名 HTTP/SSE Provider，TokenHub 保持兼容。
- `PROVIDERS_JSON` 支持多实例配置、严格校验和旧 `PROVIDER_A_*` 回退。
- Registry 多实例注册，未知名称不可解析，配置错误启动 fail-fast。
- 端到端测试验证 `alias-a`/`alias-b` 分别命中 `provider-a`/`provider-b`，事实记录对应 Provider。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- 真实 PostgreSQL 全量回归通过。
- 独立审核：无代码阻塞。
- 未实现自动 Failover、健康检查或权重策略；Admin 多 Provider 运行时展示已在第 19 节收口。

## 19. Admin 多 Provider 展示证据（2026-12-23）

- `adminapi.ProviderConfig` 支持具名 `ProviderRuntime` 映射，优先于旧 TokenHub 字段。
- `PROVIDERS_JSON` 模式不再回退旧 TokenHub 配置，避免展示未注册 Provider。
- `/admin/providers` 正确展示各 Provider 的 BaseURL 与 KeyConfigured，不返回 API Key。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- 真实 PostgreSQL 全量回归通过。
- 独立审核：回退范围阻塞已关闭，无代码阻塞。

## 20. 请求体限制与限流设计证据（2026-12-23）

- `MAX_REQUEST_BODY_BYTES` 默认 1 MiB，非法或非正值启动 fail-fast。
- Chat 请求体使用 `http.MaxBytesReader`，超限返回 413；边界大小、chunked、stream 和仅 Chat 生效均有测试。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- 真实 PostgreSQL 全量回归通过。
- `docs/engineering/ratelimit-design.md` 已纳入；D-07 与 M1 参数确认后，Redis 限流已在第 21 节完成实施与测试。

## 21. Redis RPM 限流证据（2026-12-23）

- D-07 已确认 M1 接入 Redis；APIKeyID、滑动窗口、fail-open、默认 60 RPM 已确认。
- `contracts/ratelimit` 与 `modules/ratelimit` 已实现，Lua 原子两桶加权计数。
- HTTP 鉴权后执行限流；429 返回 `Retry-After` 和 `rate_limit_error`，不进入 inference、不写事实。
- Redis 故障 fail-open，记录 `gateway_rate_limit_checks_total{result=allowed|limited|error}`。
- 主工作区 `go -C gateway test -count=1 ./...`、`go -C gateway vet ./...`、`go -C gateway build ./...`：退出码 0。
- miniredis 覆盖窗口、超限、衰减、并发原子性和后端错误；真实 Redis/多实例验收未执行。
- 独立审核：无代码阻塞。
- 真实 Redis：`TEST_REDIS_ADDR` 门控的窗口恢复、32 并发原子性与两实例共享限额用例已在本机 Redis 7 执行通过。

## 16. 流式事实加固测试矩阵（2026-12-23，测试窗口）

本窗口仅补充/加强测试与测试辅助代码，未修改生产实现、公共契约、迁移或 `migrations/`。设计依据为 `docs/m1/streaming-facts-design.md` 第 7/10 节。

### 16.1 `modules/facts` 真实 PostgreSQL（`gateway/internal/modules/facts/postgres_test.go`）

| 关键场景 | 测试函数 | 预期断言 | 本窗口执行状态 |
|---|---|---|---|
| `FinalizeStream` 相同事实并发幂等 | `TestFinalizeStreamConcurrentIdenticalPostgres` | 8 并发全部返回 nil；`request_logs=1`、`usage_events=1`；提交行与事实逐字段一致 | 2026-12-24 主控真实 PostgreSQL 17 已执行 PASS（见 §32） |
| `FinalizeStream` 不同事实并发冲突 | `TestFinalizeStreamConcurrentConflictingPostgres` | 8 并发仅 1 成功、其余 `ErrFactConflict`；`1/1` 行；提交的请求+Usage 组合必须等于某一候选事实，无混合态 | 2026-12-24 主控真实 PostgreSQL 17 已执行 PASS（见 §32） |
| `FinalizeStream` 事务回滚（注入 `usage_events` 触发器失败） | `TestFinalizeStreamRollbackPostgres` | 错误包装 `insert usage fact` + `injected usage failure`；回滚后 `request_logs=0`、`usage_events=0` | 2026-12-24 主控真实 PostgreSQL 17 已执行 PASS（见 §32） |
| 取消+actual 与 unknown 并发竞争 | `TestFinalizeStreamCancellationVsUnknownConcurrentPostgres` | 两种候选事实各 4 并发，共 8：胜出事实的 4 次相同最终化幂等成功（4 nil），落选事实的 4 次返回 `ErrFactConflict`；`1/1` 行；提交行必须完整匹配 `error/client_cancelled + actual` 或 `error/client_cancelled + unknown` 之一，无混合态 | 2026-12-24 主控真实 PostgreSQL 17 已执行 PASS（见 §32） |

### 16.2 `httpapi` 流式（`gateway/internal/httpapi/stream_test.go`）

| 关键场景 | 测试函数 | 预期断言 | 本窗口执行状态 |
|---|---|---|---|
| 最终化失败不重试且仅调用一次（首包前 500 / 首包后 200） | `TestStreamFactsFinalizationFailureNoRetry`（新增）、`TestStreamFactsPreFirstChunkFinalizationFailure`、`TestStreamFactsFinalizationFailureAfterHeaders`（加强） | `FinalizeStream=1`、`ChatCompletionsStream=1`；`gateway_fact_persistence_failures_total` 增量恰为 1 | 已执行，PASS |
| 首包前最终化失败返回 500 | `TestStreamFactsPreFirstChunkFinalizationFailure`、`TestStreamFactsFinalizationFailureNoRetry/pre-first-chunk_failure_returns_500` | 500 且不回显上游错误正文；事实调用一次；持久化失败指标 +1；`RequestsTotal{status=error}` +1、`RequestDuration` 样本 +1（事实未落库也计入请求指标） | 已执行，PASS |
| 首包后失败保持 200 且指标递增 | `TestStreamFactsFinalizationFailureAfterHeaders`、`TestStreamFactsFinalizationFailureNoRetry/after-headers_failure_keeps_200_and_does_not_fabricate_[DONE]` | 200 且 SSE 原样转发、不伪造 `[DONE]`；事实调用一次；持久化失败指标 +1；`RequestsTotal{status=error}` +1 | 已执行，PASS |
| 上游断开不伪造 `[DONE]` | `TestStreamFactsUpstreamDisconnect`（加强，含 `io.ErrUnexpectedEOF` 与连接重置） | 200；响应体逐字节等于上游已发内容、无 `[DONE]`；`error/upstream_disconnect` 或 `error/upstream_read_error`；保留合法 `actual` Usage；事实调用一次；错误请求指标 +1 | 已执行，PASS |
| 调用上游期间取消 | `TestStreamFactsCancellationDuringProviderCall`（加强，含包装取消与传输错误两类） | 上游 ctx 取消后调用一次；无响应体；`error/client_cancelled` + `unknown` + `http_status=0`；事实调用一次；持久化失败指标不变 | 已执行，PASS |
| Provider 忽略 ctx 仍返回流时取消 | `TestStreamFactsCancellationAfterProviderReturnsStream`（新增） | 不发送 200/SSE 头、无响应体；`error/client_cancelled` + `unknown` + `http_status=0`；上游调用一次、事实调用一次；流被关闭、无上游重试 | 已执行，PASS |
| 写失败保留 Usage | `TestStreamFactsWriteFailureRetainsUsage`（加强，含失败行/更早行上的 Usage） | 200 已发；`error/downstream_write_error`；`actual` Token 完整保留；事实调用一次；错误请求指标 +1 | 已执行，PASS |

### 16.3 本窗口执行证据与发现

- `go -C gateway test -count=1 ./...`：退出码 0，全部本地测试通过；`modules/facts` 中 11 个 `TEST_DATABASE_URL` 门控测试（含本窗口新增 4 个）按设计跳过。
- `go -C gateway vet ./...`：退出码 0。
- 本窗口当时 `TEST_DATABASE_URL` 未设置且无 `psql`，真实 PostgreSQL 用例未在本地执行；2026-12-24 主控已以真实 PostgreSQL 17 执行上述 4 个用例并全部通过，见 §32。
- 原观察项已由项目负责人批准并由集成窗口修复（生产代码与断言均已更新）：
  1. 首包前 `client_cancelled` 未发送响应，`request_logs.http_status` 由 502 改为 0；`TestStreamFactsPreFirstChunkCancellation`、`TestStreamFactsCancellationDuringProviderCall` 与 `TestStreamFactsCancellationAfterProviderReturnsStream` 均断言该字段。
  2. 首包前最终化失败也递增 `gateway_requests_total{status=error}` 与 `RequestDuration`，保持返回 500、不重试；`TestStreamFactsFinalizationFailureNoRetry` 断言错误请求与耗时样本各 +1。
  3. `ChatCompletionsStream` 返回后、发送 200/SSE 头前再次检查 `r.Context().Err()`；已取消则落 `error/client_cancelled/unknown`、不发送 200、不重试上游，`TestStreamFactsCancellationAfterProviderReturnsStream` 覆盖 Provider 忽略 ctx 仍返回流的场景。

## 22. GitHub Actions CI 证据（2026-12-23）

- 新增 `.github/workflows/ci.yml`：Go、PostgreSQL 17、Redis 7、前端 lint/build、迁移和差异门禁。
- 本地等价执行：Go 全量测试（含真实 PostgreSQL/Redis）、vet、build 均通过。
- 前端 `npm ci`、lint、build 通过；lint 有 5 个既有警告，build 有大包警告，无错误。
- `go mod tidy` 稳定，YAML lint 通过，独立审核无阻塞。
- GitHub Actions 首次运行已成功：`4c4577e`，Go/PostgreSQL/Redis/前端/差异门禁全部通过。

## 23. 真实上游 Provider Smoke Test（2026-12-23）

- 新增 `PROVIDER_REAL_UPSTREAM=1` 与 `PROVIDER_A_*` 双重门控，普通 CI 默认跳过。
- 真实 TokenHub 非流式：HTTP 200、JSON 可解析、`choices` 非空，执行通过。
- 真实 TokenHub 流式：SSE 包含 `data:` 与 `[DONE]`，执行通过。
- 请求使用最小 `max_tokens=1`，30 秒上下文超时，不输出 API Key。
- 独立审核：无代码阻塞。

## 24. 004 迁移预检与演练证据（2026-12-23）

- 新增 `migrations/preflight/004_usage_idempotency_preflight.sql`：重复键、索引唯一性、有效性、非部分属性和三列顺序校验。
- 新增 `migrations/rehearse_004.sh` 与 `gateway/internal/store/migration_004_test.go`。
- 真实 PostgreSQL 临时 schema 演练通过：迁移前预检、004 升级、后置预检、重复执行、重复数据失败。
- 主工作区全量测试、vet、build 通过；`sh -n` 通过。
- 独立审核：无代码阻塞。
- 生产数据库迁移未执行，上线前仍须按 `partial-facts-scope.md` 清单完成备份、停写、预检、维护窗口和验收。

## 25. Provider 错误分类与被动健康观测证据（2026-12-23）

- `contracts/provider` 新增结构化 `ErrorKind` 与 `Error`，保留 Cause 追溯。
- OpenAICompatible 对 HTTP 4xx/429/5xx、超时、连接失败和取消分类，脱敏上游正文与 URL。
- `contractinference.Observer` 新增 Provider 健康信号；inference 在非流式/流式终态上报。
- observability 维护被动健康状态：连续失败 0～2 healthy、3～4 degraded、≥5 unavailable；4xx/429 对健康中性，取消跳过。
- 新增 `gateway_provider_requests_total` 与 `gateway_provider_health_state` 指标。
- 未实现 Failover、熔断拒绝、主动探测或多 attempt 事实模型。
- 主工作区全量测试（含真实 PostgreSQL/Redis）、vet、build 通过。
- 独立审核：无代码阻塞。

## 26. D-05/D-08 生产凭据门禁与管理端会话证据（2026-12-24）

- `APP_ENV=production` 拒绝弱默认或短于 16 字符的 `ADMIN_TOKEN`，错误信息不回显令牌；禁用迁移 002 演示 Key 哈希。
- `ADMIN_SESSION_TTL` 默认 15m、上限 24h；`ADMIN_COOKIE_SECURE` 在生产默认 true。
- `/admin/login`、`/admin/logout`、`/admin/session` 使用短期会话与 HttpOnly Cookie；恒定时间口令比较、32 字节随机 ID、Origin 校验、注销立即撤销；彻底移除 `X-Admin-Token` 与 `localStorage` 令牌持久化。
- 前端移除硬编码演示 Key，改为 `credentials: 'include'` 会话探测。
- 真实 PostgreSQL 用例 `TestProductionBlocksSeededDemoKeyPostgres` 与全量测试（含真实 PostgreSQL/Redis）、vet、build、npm lint/build 通过。
- 独立 R2 审核：无阻塞；非阻塞收尾项已关闭。
- 生产环境部署验收与多实例共享会话设计仍未执行。

## 27. Provider 超时加固证据（2026-12-24）

- 非流式总超时默认 60s（`PROVIDER_NON_STREAM_TIMEOUT`，上限 30m），覆盖响应头与响应体读取；自有超时归 `KindTimeout`，客户端取消仍归 `KindCanceled`。
- 流式空闲超时默认 120s（`PROVIDER_STREAM_IDLE_TIMEOUT`，上限 30m），每次 Read 重置计时器；到期取消上游请求并将错误归一化为 `context.DeadlineExceeded`，经 inference 归为 `KindTimeout`。
- `NewOpenAICompatibleWithTimeouts` 保持既有构造签名不变；`main.newProviderRegistryWithTimeouts` 注入配置值。
- httptest 覆盖慢响应体、客户端取消、流式 chunk 空闲超时、字节流透传、默认回退与非法配置。
- 主工作区全量测试（含真实 PostgreSQL/Redis 与 `PROVIDER_REAL_UPSTREAM=1` 真实上游 Smoke Test）、vet、build 通过。
- 独立审核：无阻塞；低概率边界竞态（到期瞬间收到数据后继续读）已通过 ReadCloser 级 `timedOut` 标记修复。

## 28. Redis 故障注入与恢复证据（2026-12-24）

- 新增 `TEST_REDIS_ADDR` 门控用例 `TestRateLimitRealRedisFaultInjectionFailOpenAndRecovery`：通过仅监听 `127.0.0.1` 随机端口的 TCP 代理接入真实 Redis，验证限流后端不可用与恢复。
- 初始请求 200 并进入推理；第二次请求 429、`rate_limit_error`、正整数 `Retry-After` 且不进入推理。
- 停止代理后请求 200 且进入推理（fail-open），`Retry-After` 为空，`gateway_rate_limit_checks_total{result=error}` 立即 +1；日志记录 `event=rate_limit_backend_error backend=redis fail_mode=fail_open`。
- 同端口重启代理后，既有 Redis 客户端无需重启网关即沿用原计数返回 429 与正整数 `Retry-After`；`allowed` +1、`limited` +2、`error` +1。
- 本地 Redis 7 执行 `-count=5` 稳定通过；全量 `go test ./...`、`go vet ./...`、`go build ./...`、`git diff --check` 通过。
- 独立审核：无阻塞；已补齐 fail-open 无 `Retry-After`、恢复后正整数 `Retry-After` 断言，代理仅绑定 loopback，并消除 accept/conn 生命周期竞态与 copy goroutine 残留。
- 未执行 `-race`（环境缺少 gcc）；故障注入不覆盖 Redis 主备切换或集群哨兵场景。

## 29. CI Go 竞态检测证据（2026-12-24）

- `.github/workflows/ci.yml` 新增独立 `race` job：`runs-on: ubuntu-latest`（自带 gcc）、`CGO_ENABLED=1`，使用 PostgreSQL 17 与 Redis 7 Service 执行迁移后运行 `go test -race -count=1 ./...`。
- 原 `backend` job 保持 `CGO_ENABLED=0` 与静态构建，不受影响；生产 `gateway/Dockerfile` 仍为 `CGO_ENABLED=0`。
- GitHub Actions `51424124628`（提交 `47cb651`）：`backend` 与 `race` 两个 job 均 `completed/success`，`Go race tests` 步骤通过，覆盖真实 PostgreSQL/Redis 集成用例与 Redis 故障注入用例。
- 本地 Windows 环境仍缺少 gcc，未在本机执行 `-race`；竞态验证以 CI 证据为准。

## 30. 真实迁移执行器失败回滚与校验和冲突演练证据（2026-12-24）

- 新增 `gateway/internal/store/migration_runner_test.go`：`TEST_DATABASE_URL` 门控，每个用例独立随机 schema 并以 `DROP SCHEMA CASCADE`（5s 超时）清理，不改动仓库迁移文件，不污染 `public` schema。
- 本机无原生 `psql` 且 WSL 受安全策略限制，测试在临时目录编译基于 pgx 的 `psql` 命令适配层并注入 PATH，让**未修改的 `migrations/run.sh`** 直接对真实 PostgreSQL 执行；并静态断言 `run.sh` 保留 `ON_ERROR_STOP=1`、不出现 `ON_ERROR_STOP=0`，以闭合错误传播契约。
- 覆盖：001~004 全量应用与 SHA-256 校验和核对、重复执行跳过、迁移后预检、校验和冲突拒绝、重复 `usage_events` 导致 004 失败并整事务回滚（无 004 版本记录/无唯一索引/重复行未被删改）、多语句中途失败回滚（无前序表/无版本记录）、旧 Windows `\` 前缀 checksum 兼容与错误哈希仍拒绝。
- 演练发现并修复 `migrations/run.sh` 的 Windows/MSYS 缺陷：`sha256sum` 二进制模式输出的前导 `\` 曾被写入 `schema_migrations.checksum`，导致与 Linux CI/服务器不一致；现对计算值与历史记录对称剥离该前缀，旧记录仍只读兼容。
- 真实 PostgreSQL 执行 `-count=2` 重复演练、全量 `go test ./...`、`vet`、`build`、`sh -n migrations/run.sh`、`git diff --check` 均通过；独立交叉审核两轮无阻塞。
- GitHub Actions `51427799210`（提交 `c3ade9c`）：`backend` 与 `race` 均 `success`，在 Linux/原生 `psql`/public schema 已应用 004 的环境下验证了 schema 限定与脚本兼容性。
- 生产数据库迁移仍未执行，仍需按 `docs/m1/partial-facts-scope.md` §5.2 完成备份、停写与维护窗口批准。

## 31. 双 Provider 静态路由与运行验收证据（2026-12-24）

- 代码事实：`inference.resolveProvider` 在非流式与流式路径均按 `model_aliases.provider` 选择 `PROVIDERS_JSON` 注册的 Provider，并落 `request_logs.provider` 与 `gateway_requests_total` / `gateway_provider_requests_total`；此前「`alias.Provider` 未用于选择」的文档表述已更正。
- 新增 `gateway/cmd/gateway/multi_provider_runtime_test.go`：
  - `TestMultiProviderRuntimeRoutingAndFactsPostgres`（`TEST_DATABASE_URL` 门控）：两个独立 OpenAI 兼容端点经统一 `/v1/chat/completions` 的非流式与 SSE 请求，验证上游模型改写、Provider 凭据隔离、命中次数、`request_logs` 与 `usage_events` 双 Provider 分布、Prometheus 指标增量。
  - `TestMultiProviderRuntimeRealUpstream`（`PROVIDER_REAL_UPSTREAM=1` + `PROVIDER_A_*` 门控）：真实 TokenHub 与独立次级端点经统一 API 完成 `max_tokens=1` 请求并落库；若提供 `PROVIDER_B_BASE_URL`/`PROVIDER_B_API_KEY`（`PROVIDER_B_MODEL` 可选，默认 `hy4`），同一用例自动切换为两个真实商业上游；未设置时测试日志会显式说明次级端点为本地桩。
- 本地真实 PostgreSQL 17 执行两用例均通过；次级端点目前为本地桩，第二个商业上游凭据待负责人提供。
- GitHub Actions `51430014353`（提交 `8ccdfad`）：`backend` 与 `race` 均 `success`，Linux/原生 psql/真实 PostgreSQL 17 与 Redis 7 下双 Provider 静态路由用例通过。
- ADR-0004 方案 B 完整 Provider/模型/路由表模型与迁移仍待 R2 批准，本轮未执行任何生产事实模型变更。

## 32. 流式事实回归固定证据（P0 阶段，2026-12-24）

- 依据 `docs/m1/streaming-facts-design.md` §8.1 的 P0「回归固定（R1/R2 准备）」执行：不改生产代码、公共契约、事实模型或 Schema，仅补回归测试并同步过时文档。
- 真实 PostgreSQL 17 定向复验 `modules/facts/postgres_test.go` 的 4 个 `FinalizeStream` 用例（§16.1）全部 PASS：相同事实并发幂等、不同事实并发冲突、触发器注入回滚、取消与 unknown 并发竞争；`TestFinalizeStreamPostgres` 与 `TestProviderStreamContractPostgres` 亦 PASS。
- 新增 `gateway/cmd/gateway/streaming_facts_regression_test.go` 的 `TestStreamingFactsHTTPRegressionPostgres`（`TEST_DATABASE_URL` 门控），通过完整 HTTP 装配（httpapi + inference + facts + 真实 PostgreSQL + OpenAI 兼容桩）锁定当前 HTTP/SSE 与事实语义：
  - `sse_success`：200、SSE 逐字节透传、`success/200/''` + `actual` Usage，事实各 1 行。
  - `pre_first_chunk_upstream_error`：502、不回显上游错误正文、`error/502/upstream_transport_error` + `unknown`。
  - `upstream_disconnect_after_headers`：200、不伪造 `[DONE]`、`error/200/upstream_disconnect|upstream_read_error`、保留 `actual` Usage。
  - `client_cancel_before_first_chunk`：上游收到请求后取消，不写响应体、`error/0/client_cancelled` + `unknown`。
  - `client_cancel_after_usage`：首行写入后客户端断开、`error/200/client_cancelled`、保留 `actual` Usage、不伪造 `[DONE]`。
  - `finalization_failure_before_headers`：500、不重试、`gateway_fact_persistence_failures_total` +1、无落库事实。
  - `finalization_failure_after_headers`：200、SSE 原样转发、`gateway_fact_persistence_failures_total` +1、无落库事实、不重试。
- 本地 `-count=3` 重复运行、全量 `go test ./...`、`vet`、`build`、`git diff --check` 通过。
- 文档对齐：§16.2 与 `streaming-facts-design.md` §11.2 中的 `TestStreamFacts*` 名称为重构前历史命名，当前等价覆盖位于 `modules/inference/service_test.go`（`TestStream*`）、`httpapi/stream_test.go` 及本新增 HTTP 级回归用例。
- GitHub Actions `51432284611`（提交 `88c720b`）：`backend` 与 `race` 均 `success`，Linux/真实 PostgreSQL 17 下流式事实回归与 4 个 `FinalizeStream` 并发用例通过竞态检测。
- 残余风险已由 D-12 定案：流式中途进程退出丢未最终化事实由 M1 披露接受、不实施 fail-stop，完整启动收敛延后到 M2/M3；方案 1（零迁移）与取消口径已于 2026-12-24 经 D-11 复核确认，方案 2（迁移 005）与 `contracts/facts.Service` 进一步扩展延后到 M2/M3，本轮未实施。

## 33. 敏感信息整改与真实上游故障/取消传播演练证据（2026-12-24）

- 敏感信息整改（关闭 `docs/m1/acceptance.md` §4 的 P2「完整请求体写入日志」）：
  - `gateway/internal/modules/provider/tokenhub.go` 移除 `log.Printf("upstream url=%s body=%s", ...)`，改为低基数结构化事件 `event=provider_upstream_call`，仅包含 `provider`、`status`、`response_bytes`、`latency_ms`、`result`；错误路径不输出 URL、请求体、prompt、API Key 或上游响应正文。构造阶段 `url.Parse` 错误不再回显原始 URL（防止 URL 内嵌凭据经 `main` 启动日志外泄）。
  - `gateway/internal/httpapi/chat_handler.go` 的 `errorCause` 对 `*contractprovider.Error` 仅回显脱敏 `Cause`（如 `upstream error: upstream status 401`），`Cause == nil` 时回落 `upstream failure`，不把内部 Provider 名称与错误分类暴露给调用方。
  - `gateway/internal/modules/provider/tokenhub_test.go` 新增 `TestOpenAICompatibleNeverLogsSensitiveData` 与非法 URL 凭据不回显用例；`gateway/internal/httpapi/chat_test.go` 新增结构化 Provider 错误回显用例。
- 真实上游故障演练：`gateway/cmd/gateway/real_upstream_fault_integration_test.go` 新增 `TestRealUpstreamFaultAndCancellationIntegration`（`PROVIDER_REAL_UPSTREAM=1` + `PROVIDER_A_*` 门控，真实 PostgreSQL 事实落库），所有失败输出经 `redactRuntimeSecrets` 脱敏：
  - `client_cancel_propagates_to_upstream_request`：Provider 级取消覆盖首包前与 SSE 读取中两种落点，断言 `context.Canceled`/`KindCanceled` 且 5s 内返回；完整 HTTP 链断言 `error/200/client_cancelled`、`usage_source` 为 `actual|unknown`、健康中性（success/failure 指标增量均为 0），且响应不回显 prompt marker。
  - `non_stream_timeout_is_bounded_and_sanitized`：先用 1ms 总超时直接调用真实上游断言 `contractprovider.KindTimeout`，再走完整 HTTP 链断言 502、脱敏、`error/502/upstream_error` + `unknown` 与 `gateway_provider_requests_total{result=failure}` +1。
  - `upstream_4xx_is_sanitized_and_health_neutral`：连续 3 次非法凭据真实 401（超过连续 3 次降级的健康阈值），断言每次 502、`upstream error: upstream status 4xx`、不含内部 `provider error:` 前缀与凭据/prompt/URL、failure 指标 +3，且 `healthy=1`、`degraded=0`、`unavailable=0`。
- 本地真实 PostgreSQL 17 + 真实 TokenHub（模型 `hy4`）执行定向演练 3/3 PASS；全量 `go test -count=1 ./...`、`vet`、`build`、`gofmt -l`、`git diff --check` 均通过（退出码 0）。独立只读审核发现并闭环了失败输出凭据泄露、取消读取路径、超时分类证据与 4xx 健康阈值有效性 4 项问题。
- GitHub Actions `51435636211`（提交 `aa269f5`）：`backend` 与 `race` 均 `completed/success`，Linux/真实 PostgreSQL 17 与 Redis 7 下竞态检测通过，真实上游门控用例在 CI 中按预期跳过。
- 未执行：本机 `-race`（Windows 无 gcc，以 CI `race` job 为准）；真实上游流式中途断开传播（已由 §36 补齐）；第二个商业上游凭据 `PROVIDER_B_*`。

## 34. 004 生产迁移预检演练与维护窗口执行单（2026-12-24）

- `gateway/internal/store/migration_004_test.go` 在真实 PostgreSQL 17 的独立随机 schema 中新增 3 个用例并全部通过（`-count=3` 重复稳定）：
  - `TestMigration004PreflightValidatesIndexDefinition`：覆盖非唯一、部分索引、列顺序错误三种非法定义均被 `004 preflight failed: unique index definition is invalid` 拒绝；索引不存在与恢复合法定义后预检通过。
  - `TestMigration004PreflightReportsDuplicateGroups`：直接执行预检首条查询断言 `duplicate_groups` 为 `0`/`1`，重复键时预检显式抛错。
  - `TestMigration004CreateIndexBlocksOnActiveWrites`：轮询 `pg_stat_activity` 确认 `CREATE UNIQUE INDEX` 进入 `wait_event_type='Lock'`（消除固定 sleep 的假通过），随后提交持有 `usage_events` 写锁的事务；10,000 行样本提交后建索引耗时 `9.0ms～9.8ms`，观测到阻塞等待 `9.2ms～10.7ms`，运行层面证明 §5.2 停写步骤为必要条件。
- `docs/m1/partial-facts-scope.md` §5.3 补充目标库执行单：统一 `PG*` 与单 schema `PGOPTIONS`、目标 schema/001～003 已应用前提断言、活跃写事务检查、`run.sh` 显式 `POSTGRES_USER`/`POSTGRES_DB`（避免覆盖 `PGUSER`/`PGDATABASE`）、后置 `index_ok` 与 `schema_migrations` 核验、`PGPASSFILE`/`PGSERVICE` 凭据隔离、中止与回滚判据、审批签字栏。
- 定向 `-count=3`、全量 `go test -count=1 ./...`、`vet`、`build`、`gofmt -l`、`git diff --check` 全部通过（退出码 0）；独立只读审核两轮，闭环锁等待确定性、`run.sh` 连接参数覆盖、search_path 回退 public、索引缺失断言与耗时口径问题。
- GitHub Actions `51439414788`（提交 `3876197`）：`backend` 与 `race` 均 `completed/success`，Linux/原生 psql/真实 PostgreSQL 17 下 004 预检与锁等待用例通过竞态检测。
- 未执行：生产库预检、备份恢复演练、生产 004 应用与新二进制上线；本环境无生产库访问与维护窗口批准（本地亦无 `pg_dump`/`psql`）。

## 35. 端到端浏览器验收、演示脚本与性能采样（2026-12-24）

- 环境：本地网关 `127.0.0.1:18091`（`.env` 配置、本地 PostgreSQL 17 / Redis 7、真实 TokenHub `hy4`）、Vite dev `127.0.0.1:5173`、`agent-browser` Chrome 159；不干扰 WSL 环境中已占用 `18090` 的网关。
- **本地开发库 004 前置**：首次 Playground 请求出现 `fact persistence failed`，网关日志为 `insert usage fact: ERROR: there is no unique or exclusion constraint matching the ON CONFLICT specification (SQLSTATE 42P10)`，从运行层面再次证实 §5.2「先 004 后部署新二进制」的顺序约束。对本地开发库只读预检 `duplicate_groups=0`、无 004 索引/版本记录（7 行历史用量）后，使用**未修改的 `migrations/run.sh`** 应用 004（`Skip 001/002/003`、`Apply 004_usage_idempotency`、`Migrations completed`，退出码 0）；生产库未触碰。
- **真实缺陷发现与修复**：浏览器登录首次返回 `403 forbidden`。原因：Vite 开发代理 `changeOrigin: true` 把 `Host` 改写为网关地址，与浏览器 `Origin: http://127.0.0.1:5173` 不一致，被 `adminOriginAllowed`（`Origin.Host == r.Host`）拒绝。修复 `web/vite.config.ts` 全部代理项为 `changeOrigin: false`，并同步 `web/README.md`；复测代理登录返回 200 且下发 `tx_admin_session` Cookie。
- **端到端浏览器流程（agent-browser，全部通过）**：
  - 登录页输入 `ADMIN_TOKEN` → Cookie 会话建立 → Dashboard 总览显示真实 PostgreSQL 事实（总请求 8、成功率 100%、P95 9944 ms、模型 1 / Provider 1、Token 总计 287）。
  - Playground 非流式请求：`success`、`874 ms`、`usage: actual`、`prompt 28 / completion 1`、`reasoning 1`。
  - Playground SSE 请求：`success`、`2728 ms`、`usage: actual`、`prompt 31 / completion 1`、`reasoning 1`（`id: 4366292a`）。
  - Requests 页面可见本次两条 `success` 记录（2026/12/24 05:26:49、05:30:43）；Usage 页面可见对应 `actual` 用量事件；Models & Providers 页面可见 `chat-default → tokenhub / hy4`；Dashboard 截图目视检查无重叠或错位。
  - 点击「退出」后注销会话并返回登录页。
- **演示脚本与性能采样**：新增 `scripts/demo.sh`（`sh -n` 通过，退出码 0），顺序执行 `/healthz`、非流式、SSE、Admin 总览，可选 `RUN_PERF=1` 有界并发采样。本地真实 TokenHub 执行结果：非流式 HTTP 200；SSE HTTP 200、`data_chunks=5`、`done_marker=1`；Admin `/admin/overview` 返回 `total_requests=25, success_requests=25, success_rate=100, usage_source_dist={"actual":22,"unknown":3}`。性能采样 `PERF_REQUESTS=12 PERF_CONCURRENCY=4 MAX_TOKENS=1`：`12/12` 成功、`avg_ms=1335.8`、`p50_ms=961.0`、`p95_ms=2366.5`、`max_ms=2853.3`（单次本地采样，主要由真实上游网络延迟主导，非正式基准）。
- 前端检查：`npm --prefix web run lint`（0 errors / 5 既有 warnings）、`npm --prefix web run build`（退出码 0）。
- 文档基线刷新：`docs/m1/state-machines.md` §1-4 按当前代码实现更新（§5 标为后续阶段目标模型）、`docs/m1/acceptance.md` §1 基线快照、`docs/m1/test-plan.md` §1 测试现状、`web/README.md`。
- 未执行：前端自动化单测、生产环境端到端验收、生产库 004 预检与维护窗口（Playwright 回归已由 §37 补齐）。

## 36. 真实上游流式中途断开传播演练（2026-12-24）

- `gateway/cmd/gateway/real_upstream_fault_integration_test.go` 新增 `newRealUpstreamCutProxy` 与 `TestRealUpstreamMidStreamDisconnectIntegration`（`PROVIDER_REAL_UPSTREAM=1` + `PROVIDER_A_*` 门控，独立随机 schema、真实 PostgreSQL 事实落库，CI 未设置门控变量时自动跳过）：
  - 本地受控代理把真实 TokenHub（`hy4`）的 SSE 响应逐行转发给网关，收到首条非 `[DONE]` 的 `data:` 行后先递增 `cutCount` 再 Hijack 关闭连接，模拟真实上游流式中途 abruptly 断开；上游非 200 或建连失败会原样返回并使 `cutCount=0` 失败，防止假通过。
  - 断言：HTTP 200 + `text/event-stream` 已发出、客户端收到真实 `data:` 且无伪造 `data: [DONE]`、`request_logs` 为 `error/200/upstream_disconnect|upstream_read_error`、`usage_events` 有且仅有一条 `actual|unknown|invalid` 事实、`gateway_provider_requests_total{result=failure}` +1 且 `success` +0、单次中断低于降级阈值故 `healthy=1`/`degraded=0`/`unavailable=0`；输出经 `redactRuntimeSecrets` 脱敏。
- 本地真实 PostgreSQL 17 + 真实 TokenHub 定向 `-count=5` 全部 PASS，稳定观测 `cut_count=1 status=error http_status=200 error_code=upstream_disconnect usage_source=unknown usage_count=1`（0.76s～1.15s/次）。全量 `go test -count=1 ./...`、`vet`、`build`、`gofmt -l`、`git diff --check` 均通过（退出码 0）。
- 独立只读审核发现并闭环：`cutCount.Add(1)` 与 `conn.Close()` 的时序竞态、代理 client 超时大于测试预算与无界 `<-done`、`usage_source` 未覆盖 `invalid`、`Content-Type` 未断言。
- 未执行：本机 `-race`（Windows 无 gcc，以 CI `race` job 为准）；生产环境真实上游断连演练；第二个**独立商业**上游凭据 `PROVIDER_B_*`（2026-12-25 已用同一真实 TokenHub 作 `PROVIDER_B_*` 临时替身完成双 Provider 身份演练，见 §38）。

## 37. 端到端浏览器回归纳入 CI（2026-12-24）

- 新增 `@playwright/test` 开发依赖与 `npm --prefix web run test:e2e`，配置 `web/playwright.config.ts`；`.github/workflows/ci.yml` 新增 `e2e` job（PostgreSQL 17 + Redis 7 服务、001～004 迁移、Gateway 构建、Chromium 缓存与安装、单 worker 串行执行、失败时输出服务日志）。
- 确定性隔离：CI 用运行时生成的 `E2E_ADMIN_TOKEN`；`web/e2e/stub-provider.mjs` 在本地 `127.0.0.1:18099` 提供 OpenAI 兼容非流式/SSE 响应，`PROVIDERS_JSON` 将 `001_init.sql` 已种子化的 `chat-default → tokenhub/hy4` 指向该桩，不依赖真实上游凭据或外网。
- `web/e2e/console.spec.ts` 覆盖：Cookie 登录（含 Vite 代理 Origin 校验）→ Playground 非流式与 SSE 均返回 `usage: actual` → Requests/Usage/Models/Dashboard 事实视图与 `/admin/overview` 断言 → 注销回登录页；`web/.gitignore` 忽略 `test-results/` 与 `playwright-report/`。
- 本地同构环境（桩 Provider + 网关 `18091` + Vite `5173`）验证：`1 passed (3.3s)`；首轮暴露 Ant Design 隐藏测量行 `tr.ant-table-measure-row` 导致表格断言失败，已改为 `tr:not(.ant-table-measure-row)` 后通过。前端 `lint`（0 errors / 5 既有 warnings）与 `build` 通过。
- GitHub Actions `51601360110`（提交 `42090c9`）：`backend`、`race`、`e2e` 三 job 均 `completed/success`，Linux/真实 PostgreSQL 17 + Redis 7 下 Playwright Chromium 端到端回归通过。
- 未执行：前端组件级自动化单测、生产环境端到端回归。

## 38. 双 Provider 代码路径闭环（同一真实上游临时替身，2026-12-25）

- 代码与框架已就绪，无需新增生产代码：`PROVIDERS_JSON` 注册多个 OpenAI Compatible Provider，`model_aliases.provider` 静态选择，`request_logs.provider` 与 `gateway_provider_requests_total` 独立记录各 Provider 事实与指标。
- 由于第二个**独立商业**上游凭据尚未到位，按负责人决定临时将 `PROVIDER_B_BASE_URL`/`PROVIDER_B_API_KEY` 设为与 `PROVIDER_A_*` 相同的真实 TokenHub（`hy4`），以两个不同 Provider 身份 `tokenhub-real` 与 `secondary-real` 实跑 `TestMultiProviderRuntimeRealUpstream`（`PROVIDER_REAL_UPSTREAM=1`、真实 PostgreSQL 事实落库、响应脱敏断言）：
  - `tokenhub-real` 与 `secondary-real` 各完成一次真实上游调用（HTTP 200，2175ms / 898ms），各自 `request_logs` + `usage_events` 事实与 `gateway_provider_requests_total{result=success}` 均独立落库，响应未泄露凭据。
  - 定向用例 PASS（5.18s）；全量 `go test -count=1 ./...` 在同环境变量下通过（退出码 0）。
- **口径边界**：本轮验证的是「双 Provider 配置 + 静态路由 + 独立事实/指标」代码路径闭环，**不等同于两个独立商业上游的真实互通验收**；`docs/m1/acceptance.md` §2 第 1 项保持「部分实现」，后续取得第二个独立商业上游凭据后，只需替换 `PROVIDER_B_*` 并重跑同一用例即可闭合，无需改代码。

## 39. 真实 SSE 首块/[DONE] 与浏览器取消交互闭环（2026-12-25）

- `gateway/cmd/gateway/real_upstream_fault_integration_test.go` 新增 `TestRealUpstreamSSEFirstChunkAndDoneIntegration`（`PROVIDER_REAL_UPSTREAM=1` + `PROVIDER_A_*` 门控，CI 未设门控时跳过）：
  - Provider 级与完整 HTTP 链双层断言真实 TokenHub SSE：首条 `data:` 为合法 `chat.completion.chunk` JSON（真实上游首块为 `role: assistant` 初始化 chunk）、流内至少有一个 `content`/`reasoning_content` delta、`data: [DONE]` 出现且仅出现一次并位于末尾、响应脱敏；完整 HTTP 链另断言 `200` + `text/event-stream`、`request_logs=success/200/''`、唯一一条 `usage_events` 事实、`gateway_provider_requests_total{result=success}` +1。
  - 本地真实 PostgreSQL 17 + 真实 TokenHub 定向 `-count=3` 全部 PASS，稳定观测 `data_lines=8～9`、`status=success`、`usage_source=actual`；全量 `go test -count=1 ./...`、`vet`、`build`、`gofmt -l` 均通过（退出码 0）。
- `web/e2e/stub-provider.mjs` 支持 `SLOW_SSE` 延迟流模式（先发一个真实内容 chunk，随后以 keepalive 保持连接直至客户端取消）；`web/e2e/console.spec.ts` 新增第二条 Playwright 用例：Playground 首块到达后点击「停止」→ 页面显示 `aborted` 与「用户已取消请求」→ `/admin/requests` 核实 `error_code=client_cancelled`、`status=error`、`http_status=200`。
  - 本地同构环境 `2 passed (4.2s)`；首轮暴露 `getByText('aborted')` 严格模式同时命中说明文案，改为 `exact: true` 后通过。前端 `lint` / `build` 通过。
- 未执行：多尝试/Failover 场景下的取消传播（R2 延后）、生产环境端到端验收。
