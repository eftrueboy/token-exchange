# Token Exchange Console（前端管理后台与 Playground）

React + TypeScript + Vite 管理控制台，提供 Dashboard、Playground、Requests、Usage 与 Models & Providers 只读视图。

## 开发启动

1. 在仓库根目录启动网关（默认 `127.0.0.1:18090`，需 PostgreSQL 17 + Redis 7 与已应用的 001～004 迁移）。
2. 在 `web/` 运行 `npm ci && npm run dev`，访问 `http://127.0.0.1:5173`。
3. 使用 `ADMIN_TOKEN` 登录；Playground 需自行输入可用 API Key（开发环境种子为 `sk-demo-123456`，生产禁止使用）。

`vite.config.ts` 将 `/admin`、`/v1`、`/metrics`、`/healthz` 代理到 `127.0.0.1:18090`，并保持 `changeOrigin: false`，使浏览器请求的 `Host` 与 `Origin` 一致，满足管理端 `/admin/login`、`/admin/logout` 的 CSRF Origin 校验（否则会返回 403）。对外部署时必须由反向代理执行同等 Host/Origin 一致性策略，并限制 `/metrics` 访问来源。

## 检查与验收

```sh
npm --prefix web run lint
npm --prefix web run build
sh scripts/demo.sh                     # 冒烟演示（非流式 + SSE + Admin 总览）
RUN_PERF=1 PERF_REQUESTS=12 PERF_CONCURRENCY=4 sh scripts/demo.sh
```

Playwright 端到端浏览器回归位于 `web/e2e/console.spec.ts`，由 CI `e2e` job 自动执行（本地桩 Provider + PostgreSQL/Redis，不依赖真实上游凭据）。本地运行需先安装 `npx playwright install chromium`，并启动网关、桩 Provider（`node web/e2e/stub-provider.mjs`）与 Vite，然后执行 `E2E_ADMIN_TOKEN=<token> npm --prefix web run test:e2e`。

端到端浏览器验收与 CI 回归证据见 `docs/m1/test-plan.md` §35、§37。
