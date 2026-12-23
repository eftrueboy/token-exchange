# M1 HTTP API：当前契约

**证据类型：** 当前 Go 路由、Handler 和 Store 查询的静态审查
**说明：** 本文描述已写入代码的契约，不表示已经通过运行验证。目标能力与缺口见 `acceptance.md`。

## 1. 通用约定

- 服务默认端口：`8080`；Compose 映射到宿主机 `18090`。
- JSON 请求和响应使用 UTF-8。
- 用户推理接口使用 `Authorization: Bearer <API Key>`。
- Admin 接口使用 `POST /admin/login` 签发的短期会话 Cookie（`tx_admin_session`，HttpOnly、SameSite=Lax、生产默认 Secure），不再使用 `X-Admin-Token` 请求头。
- 当前没有平台 `request_id` 响应头；非流式响应中的上游 `id` 被原样透传。
- 当前没有统一的错误码字段，也没有统一的请求追踪 ID。

## 2. 用户接口

### `POST /v1/chat/completions`

请求头：

```http
Authorization: Bearer <API Key>
Content-Type: application/json
```

请求体：OpenAI Chat Completions JSON。网关至少要求：

```json
{
  "model": "chat-default",
  "messages": [
    {"role": "user", "content": "你好"}
  ],
  "stream": false
}
```

处理规则：

1. 校验 Bearer API Key。
2. 查询启用的模型别名。
3. 将 `model` 改写为 `upstream_model`。
4. 其余字段透传。
5. `stream=true` 时强制注入 `stream_options.include_usage=true`。
6. 按 `model_aliases.provider` 路由到已注册的具名 Provider（由 `PROVIDERS_JSON` 配置，未配置时回退到旧 `PROVIDER_A_*` 的 `tokenhub`）。

成功响应：上游 JSON 原样返回。当前未透传完整上游响应头。

流式响应：`Content-Type: text/event-stream`，逐行透传。当前 SSE 解析仅处理单行 `data:` JSON。

当前错误：

| HTTP 状态 | 场景 |
|---|---|
| `400` | 请求体读取失败、JSON 无效或 `model` 为空 |
| `413` | Chat 请求体超过 `MAX_REQUEST_BODY_BYTES`（默认 1 MiB） |
| `401` | 缺少 Authorization、API Key 无效或数据库鉴权查询失败 |
| `429` | API Key 超过 Redis RPM 限制，返回 `Retry-After` 与 `type="rate_limit_error"` |
| `404` | 别名查询失败，包括数据库错误 |
| `500` | ResponseWriter 不支持流式 |
| `502` | 上游请求失败或上游返回 4xx/5xx |

错误结构：

```json
{
  "error": {
    "message": "upstream error: ...",
    "type": "gateway_error"
  }
}
```

已知问题：上游 4xx 被统一转为 502；数据库错误与业务错误未区分。结构化 Provider 错误仅回显脱敏 `Cause`（如 `upstream error: upstream status 401`），不回显上游响应正文、请求 URL、凭据、请求体或内部 Provider 名称与错误分类。

## 3. Admin 接口

所有管理接口均校验 `tx_admin_session` 会话 Cookie；缺失、过期或伪造返回 401。

| 方法 | 路径 | 查询参数 | 说明 |
|---|---|---|---|
| POST | `/admin/login` | 无 | JSON `{"token":"<ADMIN_TOKEN>"}`，成功后下发短期会话 Cookie |
| POST | `/admin/logout` | 无 | 注销当前会话并清除 Cookie |
| GET | `/admin/session` | 无 | 检查当前会话是否有效 |
| GET | `/admin/overview` | 无 | 请求、延迟、Token、Usage 来源、模型和 Provider 数量 |
| GET | `/admin/timeseries` | `hours=24`，有效范围 1～168 | 按小时聚合请求数、错误数和平均延迟 |
| GET | `/admin/requests` | `limit=20`，有效范围 1～200 | 最近请求日志 |
| GET | `/admin/usage/events` | `limit=20`，有效范围 1～200 | 最近用量事件 |
| GET | `/admin/models` | 无 | 模型别名和全部价格历史版本 |
| GET | `/admin/providers` | 无 | 从别名聚合的 Provider 列表 |

无效参数当前回退到默认值，而不是返回 400。

### 3.1 总览

`GET /admin/overview`

响应字段：

- `total_requests`
- `success_requests`
- `error_requests`
- `success_rate`
- `avg_latency_ms`
- `p95_latency_ms`
- `prompt_tokens`
- `completion_tokens`
- `total_tokens`
- `reasoning_tokens`
- `usage_source_dist`
- `model_count`
- `provider_count`

### 3.2 时间序列

`GET /admin/timeseries?hours=24`

```json
{
  "data": [
    {
      "bucket": "2026-12-21T00:00:00Z",
      "requests": 1,
      "errors": 0,
      "avg_latency_ms": 100.0
    }
  ]
}
```

无数据时当前可能返回 `"data": null`。

### 3.3 请求记录

`GET /admin/requests?limit=20`

单条记录字段：

- `request_id`、`attempt_id`
- `tenant_id`、`user_id`、`api_key_id`
- `model_alias`、`provider`、`upstream_model`
- `status`、`http_status`、`latency_ms`、`error_code`
- `created_at`

### 3.4 用量事件

`GET /admin/usage/events?limit=20`

单条记录字段：

- `event_id`、`event_type`
- `tenant_id`、`user_id`、`api_key_id`
- `request_id`、`attempt_id`、`resource_id`
- `usage_details`、`usage_source`、`status`、`created_at`

### 3.5 模型与价格

`GET /admin/models`

```json
{
  "aliases": [],
  "prices": []
}
```

价格字段：

- `model_alias`
- `cost_input_per_1m`
- `cost_output_per_1m`
- `sell_input_per_1m`
- `sell_output_per_1m`
- `currency`

当前响应不包含价格 `id` 或 `effective_from`，且返回全部历史版本。

### 3.6 Provider

`GET /admin/providers`

```json
{
  "data": [
    {
      "name": "tokenhub",
      "base_url": "https://example.invalid/v1",
      "models": ["hy4"],
      "enabled": true,
      "key_configured": true
    }
  ]
}
```

Base URL 和 Key 配置状态按 `PROVIDERS_JSON` 中的具名 Provider 填充，只返回 `base_url` 与 `key_configured` 布尔值，不返回 API Key；未设置 `PROVIDERS_JSON` 时回退到旧 `PROVIDER_A_BASE_URL` / `PROVIDER_A_API_KEY` 的 `tokenhub` 配置。未在启动配置中出现的 Provider 两项分别保持为空字符串和 `false`。列表来自 `model_aliases`，不是独立 Provider 配置。

### 3.7 Admin 错误

- 无效 Admin Token：`401`。
- 数据库查询失败：`500`，当前可能把底层错误文本返回客户端。

## 4. 健康检查与指标

### `GET /healthz`

```json
{"status":"ok"}
```

当前不检查数据库、Redis 或上游 Provider。

### `GET /metrics`

返回 Prometheus 文本格式，当前无鉴权。Compose 默认将网关绑定在 `127.0.0.1:18090`，因此 `/metrics` 仅本机可达；对外部署时须在反向代理层限制其访问来源。已有指标：

- `gateway_requests_total{model_alias,provider,status}`
- `gateway_request_duration_seconds{model_alias,provider}`
- `gateway_tokens_total{model_alias,type}`
- `gateway_fact_persistence_failures_total{model_alias,provider,phase}`
- `gateway_rate_limit_checks_total{result=allowed|limited|error}`

## 5. 契约缺口

- 缺少平台 request_id 和上游 request_id 的明确传播契约。
- 缺少标准错误码和错误分类；429 已使用 `rate_limit_error`，其他错误仍未统一。
- 缺少请求幂等键契约。
- 缺少 Key 启用、禁用和轮换 API。
- 缺少 Provider 健康状态 API。
- Admin 查询缺少服务端分页、筛选和稳定排序。
- 空列表返回 `null` 与 `[]` 不一致。
- 原始 Usage 的字段类型和非负整数约束尚未统一。
- 管理端会话仅保存在单实例进程内存中，多实例部署需要共享会话存储方案。
