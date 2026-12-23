# ADR-0008：管理端短期会话与 HttpOnly Cookie

**状态：** Accepted
**日期：** 2026-12-24
**对应决策：** D-08
**实施状态：** 已同步主工作区；全量测试与独立 R2 审核通过，生产环境验收待执行

## 1. 背景

当前管理端使用共享静态 `ADMIN_TOKEN`，前端通过 `X-Admin-Token` 请求头发送并持久化在 `localStorage`。静态令牌长期有效且可被脚本读取，存在泄露与越权风险。管理员账号体系与 RBAC 超出 M1 范围。

## 2. 决定

- 保留 `ADMIN_TOKEN` 作为一次性登录口令，不再作为每个管理请求的鉴权头。
- 新增：
  - `POST /admin/login`：恒定时间校验口令，成功后生成 32 字节随机会话 ID，写入进程内会话表并下发 `HttpOnly; SameSite=Lax; Path=/` Cookie（生产默认 `Secure`）。
  - `POST /admin/logout`：删除会话并清除 Cookie。
  - `GET /admin/session`：校验当前会话是否存在且未过期。
- 其余 `/admin/*` 路由仅接受有效会话 Cookie，缺失/过期/伪造返回 401。
- 会话默认有效期 `ADMIN_SESSION_TTL=15m`，支持配置；过期惰性清理。
- CSRF 防护：SameSite=Lax + 对状态变更 POST 校验 `Origin` 与 `Host` 一致（存在 Origin 时）。
- 前端移除 `localStorage` 令牌存储，改为 `credentials: 'include'` 与会话状态探测。

## 3. 约束与不变量

- 会话状态在单实例进程内存中（与 D-09 的单实例约束一致）；多实例部署需重新设计共享会话存储并审核。
- 不建设管理员账号体系、RBAC 或持久化会话表。
- 不在日志、错误信息或响应体中输出会话 ID 与 `ADMIN_TOKEN`。
- 会话过期或被注销后，所有受保护管理接口立即拒绝。
- 不修改 API Key 鉴权契约与数据库迁移。

## 4. 测试与验证

- HTTP 测试覆盖错误口令、成功登录、Cookie 属性、会话有效期、过期/伪造/注销后拒绝、Origin 校验、并发会话。
- 前端测试/构建覆盖无令牌持久化、登录/登出与会话探测。
- 全量真实 PostgreSQL/Redis 回归与独立 R2 审核。
