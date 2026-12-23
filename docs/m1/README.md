# M1 文档入口

本目录记录 M1 的当前实现、目标契约、验收差距和待确认决策。

## 1. 必读顺序

1. `acceptance.md`：当前实现与九项验收矩阵。
2. `decisions.md`：待确认决策和下一步任务边界。
3. `data-model.md`：现有表、约束、缺口和目标方向。
4. `api.md`：当前 HTTP API 契约与错误结构。
5. `state-machines.md`：请求、尝试、流式和用量的现状与建议状态。
6. `failure-modes.md`：超时、取消、断开、重试和恢复策略。
7. `test-plan.md`：计划中的测试、证据要求和执行记录。
8. `partial-facts-scope.md`：已批准的第一阶段非流式部分事实链路及延后清单。
9. `r2-design-simplified.md`：M1 简化 R2 设计。
10. `streaming-facts-design.md`：流式事实闭环设计、第 10 节已确认决策与集成实施状态。
11. `adr/README.md`：架构决策记录索引。

`r2-design.md` 是已被替代的完整设计，仅作为历史记录，不得作为实施依据。`r2-design-simplified.md` 当前为 `Blocked by Review v4`，剩余问题见 `r2-simplified-review.md`，同样不得进入实施。

## 2. 文档效力

| 标记 | 含义 |
|---|---|
| 当前实现 | 有代码证据，但不代表已经运行验证 |
| 验收要求 | 来自路线图或工程规范，必须满足 |
| 建议/目标 | 尚未确认或尚未实现，不得直接当成既成事实 |
| 待确认 | 需要项目负责人决策后，才能修改相关模型或契约 |

本目录不修改也不替代：

- `docs/roadmap/PROJECT_ROADMAP.md`
- `docs/engineering/ENGINEERING_RULES.md`
- `docs/m1-scope.md`
- `docs/architecture.md`

## 3. 当前阶段结论

M1 是单 Provider 网关原型，包含基础鉴权、模型别名、非流式、SSE、请求日志、原始 Usage 和只读管理后台。

M1 尚未完成验收。主要阻塞项：

- 第一阶段非流式事实闭环已实现且真实 PostgreSQL 集成测试通过，但生产迁移预检与演练未完成，暂不具备上线条件；范围见 `partial-facts-scope.md`。
- 流式事实闭环（零迁移方案）已按 `streaming-facts-design.md` 第 10 节确认决策集成：首包前失败、取消、上游断开/读失败、写失败均落库为 `error` 并区分 `error_code`，成功才记 `success`；复用 `facts.Service.FinalizeStream` 的同事务幂等与 10 秒脱离取消上下文。流式单元/HTTP 测试已通过；真实 PostgreSQL、并发与故障注入仍由主控统一验收，未通过前不得上线。
- 请求日志与 Usage 已由 `facts.Service` 同事务写入并依赖迁移 004 唯一索引保证幂等；预检 SQL 与临时 schema 演练已通过，生产数据库迁移仍未执行。
- 单 Provider，未实现真正的多 Provider 路由。
- Redis API Key RPM 限流已实现，真实 Redis 与多实例共享验收已通过，故障注入仍待执行。
- 超时、重试、健康状态和 Failover 不完整。
- 自动化测试覆盖不足，前端测试仍缺失；事实链路和 Admin 查询已有真实 PostgreSQL 集成测试，Docker 迁移已在 WSL 完成基础验证。
- 管理端已改为短期会话 + HttpOnly Cookie；生产须显式设置强 `ADMIN_TOKEN`，演示 Key 仅开发环境可用，真实生产部署验收仍未执行。

## 4. 相关代码

| 模块 | 路径 |
|---|---|
| 服务入口 | `gateway/cmd/gateway/main.go` |
| HTTP 路由 | `gateway/internal/httpapi/server.go` |
| Chat 与 SSE | `gateway/internal/httpapi/chat_handler.go`、`stream_writer.go`；编排 `gateway/internal/modules/inference/`；协议 `gateway/internal/transport/sse/` |
| Provider | `gateway/internal/modules/provider/`；契约 `gateway/internal/contracts/provider/`（旧 `gateway/internal/provider/` 已移除） |
| API Key 鉴权 | `gateway/internal/modules/auth/`；契约 `gateway/internal/contracts/auth/` |
| 模型别名路由 | `gateway/internal/modules/routing/`；契约 `gateway/internal/contracts/routing/` |
| 非流式与流式事实 | `gateway/internal/modules/facts/`；契约 `gateway/internal/contracts/facts/` |
| 数据访问 | `gateway/internal/store/`；业务查询已迁入对应模块 |
| Admin API 模块 | `gateway/internal/modules/adminapi/` |
| 公共 Admin 契约与 Mock | `gateway/internal/contracts/adminapi/` |
| 指标 | `gateway/internal/observability/metrics.go` |
| 数据库迁移 | `migrations/` |
| 管理后台 | `web/src/` |
