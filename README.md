# AI Token Exchange

面向 AI 推理资源的六阶段交易与结算基础设施。当前阶段为 **M1：Go LLM Gateway**，已具备单 Provider 网关原型和只读管理后台，但尚未完成 M1 全部验收。

## 1. 项目范围

- M1：OpenAI 兼容网关、模型路由、SSE、鉴权、请求与用量事实。
- M2：多模型聚合与供应商管理。
- M3：用量计量、定价、计费与账单。
- M4：AI 推理资源双边交易市场。
- M5：账本、冻结、结算、对账与纠错。
- M6：市场风险与运营。

完整规划见 `docs/roadmap/PROJECT_ROADMAP.md`。当前实现与验收差距见 `docs/m1/acceptance.md`。

## 2. 技术栈

| 层 | 技术 |
|---|---|
| 网关 | Go 1.27、标准库 `net/http`、pgx |
| 数据 | PostgreSQL 17、Redis 7（RPM 限流） |
| 管理后台 | React、TypeScript、Vite、Ant Design、ECharts |
| 部署 | Docker Compose |
| 指标 | Prometheus 文本格式 `/metrics` |

## 3. 目录结构

```text
gateway/              Go 网关
  cmd/gateway/        服务入口
  internal/           鉴权、Provider、HTTP、存储、生命周期、指标
migrations/           SQL 迁移文件
web/                  React 管理后台
compose.yaml          PostgreSQL、Redis、Gateway 编排
docs/
  architecture.md     架构概览
  m1-scope.md         M1 设计约束
  engineering/        项目工程规范
  roadmap/            六阶段路线图
  m1/                 M1 验收、接口、数据模型、状态机、测试与决策文档
```

## 4. 当前能力与限制

已实现：

- `POST /v1/chat/completions`，支持非流式和基础 SSE。
- API Key 哈希鉴权。
- 模型别名映射和上游模型名改写。
- 请求日志、原始 Usage JSON 和基础 Prometheus 指标。
- Provider 结构化错误分类与被动健康观测：仅 `http_5xx`/`timeout`/`connection`/`stream_interrupted`/`unknown` 计入连续失败并维护 `healthy` / `degraded` / `unavailable` 状态（0～2 / 3～4 / ≥5，成功清零）；`http_4xx`/`http_429` 计入 `gateway_provider_requests_total{result=failure}` 但对健康中性，客户端取消与下游写失败不计为 Provider 故障；新增 `gateway_provider_requests_total{provider,result}` 与 `gateway_provider_health_state{provider,state}` 指标及状态变化脱敏日志；**仅观测**，不拒绝请求、不熔断、不 Failover、不主动探测。
- 只读 Admin API。
- 管理后台登录、Dashboard、Playground、请求、用量和模型页面。

尚未完成：

- 第二个 Provider 的真实运行验收（静态多 Provider 已实现）。
- 完整的超时、重试、熔断和 Failover。
- 请求/尝试分层与完整 R2 状态机。
- CI 和空环境迁移的运行验证。
- 演示脚本和完整运行验收。

当前 Compose 依赖 Redis，网关使用 Redis 实现 API Key 维度 RPM 限流；Redis 不可用时 fail-open。仓库已提供 `DATABASE_URL` 示例、带版本记录的迁移脚本和 Compose 迁移服务；Docker 环境下的空库演练尚未执行，因此下文步骤仍需在开发环境验证。

## 5. 开发环境准备

需要：

- Docker 和 Docker Compose。
- Go 1.27（仅在宿主机运行或检查网关时需要）。
- 与当前 Vite、TypeScript 版本兼容的 Node.js 和 npm。
- 可访问的 OpenAI 兼容上游服务。

不要将 `.env`、真实 API Key 或数据库凭据提交到仓库。

## 6. 配置环境变量

先复制示例：

```bash
cp .env.example .env
```

然后编辑 `.env`，至少配置：

```dotenv
POSTGRES_PASSWORD=replace-with-a-strong-password
REDIS_PASSWORD=replace-with-another-strong-password
DATABASE_URL=postgres://tokenx:replace-with-a-strong-password@postgres:5432/token_exchange
PROVIDER_A_BASE_URL=https://your-provider.example/v1
PROVIDER_A_API_KEY=replace-with-your-upstream-key
ADMIN_TOKEN=replace-with-a-strong-admin-token
```

注意：

- Compose 内容器中的数据库主机名是 `postgres`；从宿主机直接连接时使用 `127.0.0.1`。
- `PROVIDER_A_MODEL` 当前不参与路由，实际上游模型由 `model_aliases` 决定。
- 当前代码允许管理员 Token 使用弱默认值，这是已知安全问题。不要在可访问环境中使用默认值。
- `migrations/002_api_keys.sql` 含公开演示 Key，只允许用于可丢弃的开发环境。

## 7. 启动步骤

迁移服务会按文件名顺序执行 `migrations/[0-9][0-9][0-9]_*.sql`，在 `schema_migrations` 中记录版本和校验和，跳过已执行且校验和一致的迁移。Gateway 等待迁移服务成功完成后才启动。

迁移容器通过 TCP 连接 `postgres:5432`，不使用 Unix Socket；Unix Socket 只存在于 PostgreSQL 容器内部，其他容器无法访问。迁移服务只注入数据库用户、数据库名和 `POSTGRES_PASSWORD`，不加载完整 `.env`。

以下命令仅适用于确认可以初始化的开发数据库。`002_api_keys.sql` 会创建演示数据，不要对包含有效数据的数据库直接执行。

启动全部服务：

```bash
docker compose up -d --build
```

查看迁移结果：

```bash
docker compose logs migrate
```

单独重新运行迁移检查：

```bash
docker compose run --rm migrate
```

查看服务和健康状态：

```bash
docker compose ps
```

当前端口：

- 网关：`http://127.0.0.1:18090`
- 管理后台开发服务：`http://127.0.0.1:5173`
- 健康检查：`GET /healthz`
- 指标：`GET /metrics`

Gateway 镜像包含 `ca-certificates` 和容器健康检查。`/healthz` 当前只表示进程可响应，不检查数据库或上游 Provider。迁移校验和不一致时服务会失败，不能用重新执行或删除记录的方式绕过；应先确认迁移文件是否被误改。

## 8. 启动管理后台

```bash
cd web
npm ci
npm run dev
```

Vite 将 `/admin` 和 `/v1` 代理到 `http://127.0.0.1:18090`，见 `web/vite.config.ts`。

生产静态部署尚未提供仓库内配置，需要另行处理 SPA fallback、反向代理、HTTPS 和 SSE 关闭缓冲。

## 9. 本地检查命令

后端：

```bash
cd gateway
go build ./...
go vet ./...
```

前端：

```bash
cd web
npm run build
npm run lint
```

当前已有 10 个 Go 基线单元测试，覆盖请求模型改写、流式 Usage 参数注入、错误响应和 TokenHub 适配器；前端没有 `test` 脚本。本轮 `go test ./...` 和 `go vet ./...` 均通过，但数据库集成、鉴权、流式取消和前端测试仍未覆盖。详细证据见 `docs/m1/test-plan.md`。

## 10. API 入口

- `POST /v1/chat/completions`：用户推理接口，使用 `Authorization: Bearer <API Key>`。
- `GET /admin/overview`：总览。
- `GET /admin/timeseries?hours=24`：趋势。
- `GET /admin/requests?limit=20`：请求记录。
- `GET /admin/usage/events?limit=20`：用量事件。
- `GET /admin/models`：模型别名和价格。
- `GET /admin/providers`：Provider 信息。

Admin API 使用 `POST /admin/login` 建立的短期会话（`tx_admin_session` HttpOnly Cookie，默认 15 分钟），登出调用 `POST /admin/logout`。完整现状契约见 `docs/m1/api.md`。

## 11. 安全提醒

当前版本不适合直接暴露到公网：

- 管理员口令仍是共享静态值（仅用于登录换取短期会话，不持久化在浏览器）；生产须设置至少 16 字符的强 `ADMIN_TOKEN`。
- `APP_ENV=production` 会拒绝弱默认口令并禁用迁移种子中的演示 Key；演示凭据仅适用于可丢弃开发环境。
- `/metrics` 未鉴权；Compose 已将网关绑定在 `127.0.0.1:18090`，仅本机可达，对外部署时须在反向代理层限制 `/metrics` 访问来源。
- 网关默认不绑定公网网卡；如需对外提供服务，请通过反向代理只暴露 `/v1/chat/completions`、`/admin/*` 与 `/healthz`。
- 请求体默认上限为 1 MiB，可通过 `MAX_REQUEST_BODY_BYTES` 配置；Redis RPM 限流默认每 API Key 60 次/分钟，可通过 `RATE_LIMIT_RPM` 调整。
- 完整上游请求体可能被写入日志。

这些问题已在 `docs/m1/acceptance.md` 中登记，修复前请使用隔离开发环境。

## 12. 协作文档

开始任何 AI 编程任务前先阅读 `AGENTS.md`。

M1 文档入口：`docs/m1/README.md`。

工程规范：`docs/engineering/ENGINEERING_RULES.md`。

路线图：`docs/roadmap/PROJECT_ROADMAP.md`。
