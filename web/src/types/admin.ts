export interface Overview {
    total_requests: number
    success_requests: number
    error_requests: number
    success_rate: number
    avg_latency_ms: number
    p95_latency_ms: number
    prompt_tokens: number
    completion_tokens: number
    total_tokens: number
    reasoning_tokens: number
    usage_source_dist: Record<string, number>
    model_count: number
    provider_count: number
}

export interface TimeseriesPoint {
    bucket: string
    requests: number
    errors: number
    avg_latency_ms: number
}

export interface RequestLog {
    request_id: string
    attempt_id: string
    tenant_id: string
    user_id: string
    api_key_id: string
    model_alias: string
    provider: string
    upstream_model: string
    status: string
    http_status: number
    latency_ms: number
    error_code: string
    created_at: string
}

export interface UsageEvent {
    event_id: string
    event_type: string
    tenant_id: string
    user_id: string
    api_key_id: string
    request_id: string
    attempt_id: string
    resource_id: string
    usage_details: Record<string, unknown>
    usage_source: string
    status: string
    created_at: string
}

export interface ModelAlias {
    alias: string
    provider: string
    upstream_model: string
    priority: number
    enabled: boolean
    created_at: string
}

export interface ModelPrice {
    model_alias: string
    cost_input_per_1m: number
    cost_output_per_1m: number
    sell_input_per_1m: number
    sell_output_per_1m: number
    currency: string
}

export interface Provider {
    name: string
    base_url: string
    models: string[]
    enabled: boolean
    key_configured: boolean
}