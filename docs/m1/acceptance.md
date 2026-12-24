# M1 验收基线与差距清单

**记录日期：** 2026-12-21
**对应阶段：** M1 LLM Gateway
**证据类型：** 仓库静态审查、Go 单元测试、用户 WSL 运行反馈
**本环境运行验证：** 已执行 Go 全量测试、静态检查、构建、真实 PostgreSQL/Redis 集成测试与 opt-in 真实上游 Smoke/故障演练；未执行本机 Docker 命令或生产部署
**外部运行验证：** 用户已在 WSL 确认镜像构建、迁移启动、迁移重复执行和 Gateway 健康检查符合预期

> 本文记录代码现状，不替代运行验收。只有自动化测试和人工验证均有证据后，才能将项目标记为“已通过”。

## 1. 基线快照

| 项目 | 当前值 |
|---|---|
| Git 分支 | `main` |
| 最近提交 | 以 `git log -1` 为准（D-01～D-12 业务决策均已确认，见 `docs/m1/decisions.md`） |
| 工作区 | 按每次任务独立检查 `git status --porcelain=v1`；不覆盖用户未提交改动 |
| 后端 | Go 1.27、PostgreSQL 17、Redis 7、Prometheus |
| 前端 | React、TypeScript、Vite、Ant Design、ECharts |
| 自动化测试 | Go 单元/契约/HTTP、真实 PostgreSQL/Redis 集成、迁移执行器失败回滚与校验和冲突、流式事实 HTTP 回归、Redis 故障注入、真实上游故障演练、CI `backend` + `race` + `e2e` 三 job、前端 lint/build、Playwright 端到端浏览器回归（见 `docs/m1/test-plan.md`） |
| 演示与性能 | `scripts/demo.sh`（非流式 + SSE + Admin 总览 + 可选有界性能采样），见 `docs/m1/test-plan.md` §35 |
| 根目录入口 | `README.md`、`AGENTS.md` |

## 2. 路线图九项验收矩阵

验收要求来源：`docs/roadmap/PROJECT_ROADMAP.md` 的 M1 验收标准。

| # | 验收项 | 状态 | 代码证据 | 缺口与通过条件 |
|---|---|---|---|---|
| 1 | 统一 API 访问至少两个 Provider | 部分实现 | `PROVIDERS_JSON` 注册多个 OpenAI Compatible Provider；`inference.resolveProvider` 按 `model_aliases.provider` 静态选择；`TestMultiProviderRuntimeRoutingAndFactsPostgres` 与 `TestMultiProviderRuntimeRealUpstream` 已通过双 Provider 运行验收（含真实 TokenHub + 独立次级端点；2026-12-25 另以同一真实 TokenHub 作 `PROVIDER_B_*` 临时替身完成双 Provider 身份与独立事实/指标全链路演练，见 `docs/m1/test-plan.md` §38） | 配置第二个**独立商业**上游凭据做真实双上游验收（当前 `PROVIDER_B_*` 为同一真实 TokenHub 替身或本地桩，替换后同一用例即可覆盖）；自动 Failover 延后 |
| 2 | 非流式和 SSE 均能工作 | 部分实现 | `gateway/internal/httpapi/chat_handler.go`；`gateway/internal/modules/provider/tokenhub.go`；真实 TokenHub SSE 首块 JSON chunk、`[DONE]` 唯一末尾标记、异常响应（4xx/超时/中途断连）与事实落库均已演练（见 `docs/m1/test-plan.md` §33、§36、§39） | 生产环境端到端验收未执行；Playground SSE 多行 `data:` 边界仍为 P2 残差 |
| 3 | 客户端取消时上游正确取消 | 部分实现 | 请求使用 `r.Context()`；流式取消已落 `error + client_cancelled` 并保留合法 Usage；`TestRealUpstreamFaultAndCancellationIntegration` 与 CI Playwright「停止」按钮用例（含 `/admin/requests` 事实断言，见 `docs/m1/test-plan.md` §39）已验证取消传播与健康中性 | 多尝试/Failover 场景下的取消传播（自动 Failover 延后 R2） |
| 4 | 处理上游超时、错误和断开 | 部分实现 | 响应头 30s、非流式总超时默认 60s、流式空闲超时默认 120s（可配置）；结构化 Provider 错误分类与脱敏；流式已分类取消、断开和读写失败；真实上游 `KindTimeout`、`4xx` 脱敏、被动健康中性及流式中途断开传播（真实 TokenHub SSE 首包后受控掐断，见 `docs/m1/test-plan.md` §36）均已演练 | 明确重试边界与 Failover |
| 5 | 完成基础模型路由 | 部分实现 | `model_aliases` 单行映射到 `provider` 与 `upstream_model`；`alias.Provider` 在非流式与流式路径均用于选择 Provider；`request_logs.provider`、`gateway_requests_total`、`gateway_provider_requests_total` 记录实际命中渠道 | ADR-0004 方案 B 完整 Provider/模型/路由表模型与默认渠道、优先级语义仍待 R2 批准 |
| 6 | API Key 鉴权和基础限流 | 部分实现 | `gateway/internal/modules/auth/`、`gateway/internal/modules/ratelimit/`、`gateway/internal/httpapi/server.go`；Redis RPM 已实现，真实 Redis、多实例共享与故障注入/fail-open 恢复已验收 | 保留鉴权；补充 Key 生命周期及租户状态策略 |
| 7 | 记录请求日志和初步用量 | 部分实现 | `request_logs`、`usage_events`、Admin 查询 | 日志与用量事务边界、幂等、失败路径、取消路径、TTFT、error_type、usage_status |
| 8 | 单元测试、集成测试、Docker Compose | 部分实现 | Compose 迁移和健康检查已在 WSL 验证；真实 PostgreSQL/Redis 集成测试、迁移执行器失败回滚与校验和冲突演练、GitHub Actions CI（含独立 `race` 与 `e2e` job）、真实上游 Smoke Test 与端到端浏览器验收（登录 Cookie、Playground 非流式/SSE、Requests/Usage/Models/Dashboard、注销，见 `docs/m1/test-plan.md` §35、§37）已通过 | 生产环境端到端验收未执行；前端仍无组件级自动化单测 |
| 9 | 演示脚本和架构说明 | 部分实现 | `docs/architecture.md` 已记录模块结构与集成状态；`scripts/demo.sh` 提供可重复的非流式 + SSE + Admin 总览演示与可选有界性能采样，已在真实 TokenHub 执行通过（见 `docs/m1/test-plan.md` §35） | 持续补充正式性能基准与生产运行验收证据 |

**结论：** M1 尚不能标记为完成。当前最接近可用原型，但真实上游、多 Provider 运行验收、故障处理和测试证据仍不满足验收。

## 3. 已具备的能力清单

- API Key 的 SHA-256 存储与 Bearer 鉴权。
- 租户、用户、Key ID 注入请求上下文。
- 模型别名查询和上游模型名改写。
- 非流式响应转发。
- 基础 SSE 逐行透传。
- 原始 Usage JSONB 留存。
- 请求、延迟、Token 的 Prometheus 指标。
- 请求、用量、趋势、模型、Provider 的只读 Admin API。
- React 管理后台及真实接口对接。
- 非流式和基础流式 Playground。
- Compose 迁移服务、迁移版本与校验和记录、Gateway 容器健康检查。

以上均为代码能力，不代表已经通过运行验收。

## 4. 关键缺口与风险

| 优先级 | 问题 | 证据 | 主要影响 |
|---|---|---|---|
| P0（已披露接受） | 流式中途进程退出仍可能丢失未最终化事实 | `gateway/internal/modules/inference/service.go` 在流结束后一次性最终化；D-11 确认方案 1 零迁移，D-12 确认 M1 披露接受该风险、不实施 fail-stop | 上线说明必须持续披露；完整启动收敛/fail-stop 延后到 M2/M3，不得据此标记 M1 已通过验收 |
| P1 | 流式请求缺少完整 attempt 分层 | `request_logs.request_id` 为主键；每次请求只生成一次 attempt | 无法记录多尝试和 Failover |
| P0 | 生产环境凭据配置与 `/metrics` 未鉴权 | `gateway/internal/config/config.go`、`gateway/internal/httpapi/server.go`、`compose.yaml` | Compose 已绑定 `127.0.0.1:18090` 限制 `/metrics` 仅本机可达；生产仍须显式设置强 `ADMIN_TOKEN`、禁用演示种子，并在反向代理层限制 `/metrics` 暴露来源 |
| P1 | 双 Provider 静态路由已运行验收（含同一真实上游双身份替身演练）；ADR-0004 方案 B 完整数据模型与第二个**独立商业**上游凭据仍缺 | `gateway/cmd/gateway/main.go`、`gateway/internal/modules/inference/service.go`、`gateway/cmd/gateway/multi_provider_runtime_test.go`、`docs/m1/test-plan.md` §38 | 不满足方案 B 完整模型；默认示例仍仅配置 TokenHub 商业凭据；替换 `PROVIDER_B_*` 即可闭合真实双上游验收，无需改代码 |
| P1 | 限流已完成真实 Redis、多实例共享与故障注入/fail-open 恢复验收；仍缺 Redis 主备切换或集群故障演练 | `gateway/internal/modules/ratelimit/`、`gateway/internal/httpapi/ratelimit_fault_injection_test.go` | 单机 Redis 故障恢复语义已验证；高可用切换场景仍需运行验证 |
| P1 | 超时预算为可配置运行默认而非产品定案 | `gateway/internal/config/config.go`、`gateway/internal/modules/provider/tokenhub.go` | 生产需结合上游 SLA 复核；与未来 Failover 总预算不变量对齐 |
| P1 | request/attempt 分层不成立 | `request_logs.request_id` 为主键；attempt 每次请求只生成一次 | 无法记录多尝试和 Failover |
| P1 | 迁移执行器已在真实 PostgreSQL 演练失败回滚与校验和冲突；生产库维护窗口与原生 psql 客户端兼容性仍缺证据 | `migrations/run.sh`、`gateway/internal/store/migration_runner_test.go`、`compose.yaml` | 生产库备份、停写、预检、应用与复检仍须按批准窗口执行 |
| P1 | 测试覆盖不足 | 已有模块、契约、HTTP、真实 PostgreSQL/Redis、前端 lint/build、CI 三 job、真实上游 Smoke Test 与 Playwright 端到端浏览器回归（见 §35、§37）；前端组件级单测与生产环境端到端验收未执行 | 关键路径仍缺少生产运行保障与组件级单测 |
| P2 | Admin 聚合直接转换原始 Usage JSON | `gateway/internal/modules/adminapi/postgres.go` | 异常 Usage 可能导致接口 500 |
| P2 | Playground SSE 边界、失败上下文、价格 rowKey 问题 | `web/src/pages/PlaygroundPage.tsx`、`web/src/pages/ModelsPage.tsx` | 交互和展示错误 |
| P2 | 流式分析字段未落库（无 `stream`/`ttft_ms`/`error_type`/`usage_status` 列） | `docs/m1/decisions.md` D-11、`docs/m1/streaming-facts-design.md` §12 | M1 仅以 `error_code` 与 `usage_source` 等价表达；Admin 不直接展示取消率与 TTFT，方案 2 延后到 M2/M3 |

## 5. 设计冲突与待确认决策

以下事项尚未定案，不得由 AI 单方面修改既有事实模型：

| 编号 | 议题 | 冲突或现状 | 建议 | 状态 |
|---|---|---|---|---|
| D-01 | request/attempt 模型 | 规范要求 attempt 分层；当前 request_id 为主键 | 请求与尝试分表，保留请求级汇总 | 已确认，2026-12-22 |
| D-02 | 日志与用量一致性 | 当前无事务、无幂等 | 同一数据库事务写入请求与用量；增加唯一约束和明确失败策略 | 已确认，2026-12-22 |
| D-03 | 成本售价分离 | M1 Scope 要求承载；Usage Event 无价格版本和金额字段 | M1 保留价格版本关联及原始成本/售价快照能力，不在 M1 执行扣费 | 已确认，2026-12-22 |
| D-04 | Provider 与路由模型 | 路线图要求多 Provider；当前别名表只能绑定一个 Provider | 明确 M1 最小 providers、provider_models、routing_configs 等价模型 | 已确认，2026-12-22 |
| D-05 | Demo Key 与默认管理员口令 | 当前存在公开演示凭据和弱默认值 | 仅限可丢弃开发环境；生产启动拒绝弱默认值 | 已确认，2026-12-24：生产拒绝弱默认口令并禁用演示 Key |
| D-06 | 流式取消的计量语义 | 取消后仍可能已消耗上游 Token | 区分请求状态与 Usage 状态；取消不等于用量未知，也不等于成功 | 已确认，2026-12-22 |
| D-07 | Redis 使用范围 | M1 用于基础 RPM 限流 | 已确认：M1 接入 Redis，2026-12-23 |
| D-08 | 管理端登录方案 | 当前共享静态 Token，前端持久化 | 短期会话与 HttpOnly Cookie 为优先方案，过渡方案另行确认 | 已确认，2026-12-24：短期会话 + HttpOnly Cookie，不建设完整 RBAC |
| D-11 | 流式事实 Schema 与取消口径 | 方案 1（零迁移，`error_code` + `usage_source`）或方案 2（迁移 005 与 CHECK） | M1 沿用方案 1，方案 2 延后到 M2/M3 | 已确认，2026-12-24：方案 1；取消计入 `success_rate` 分母但不计成功 |
| D-12 | 流式中途进程退出残余风险 | A：披露接受、零 Schema 变更；B：零迁移有限优雅关闭+fail-stop；C：完整启动收敛 | 选择 A，B/C 延后到 M2/M3 | 已确认，2026-12-24：方案 A（M1 披露接受，不实施 fail-stop） |

决策记录见 `docs/m1/adr/README.md`。D-01～D-12 均已确认方向；具体 R2 事实模型与生产迁移仍须按各自审批执行，不得将 M1 标记为验收完成。

## 6. 推荐执行顺序

1. 确认 D-01 至 D-08，冻结 M1 业务不变量。
2. 修复 Compose、迁移和基础文档，建立可复现开发环境。
3. 先补正确性测试，再修复流式、取消、事务和幂等。
4. 完成 Provider 注册、真实路由和基础限流。
5. 补齐超时、重试、健康状态和观测字段。
6. 修复管理端凭据与 Playground 问题。
7. 完成运行验收、演示脚本、测试报告和性能记录。
8. 更新简历材料，仅描述已实现且已验证的能力。

下一步执行边界见 `docs/m1/test-plan.md` 和 `docs/m1/decisions.md`。
