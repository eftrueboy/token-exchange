CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS model_aliases (
                                             alias          TEXT PRIMARY KEY,
                                             provider       TEXT NOT NULL,
                                             upstream_model TEXT NOT NULL,
                                             priority       INT  NOT NULL DEFAULT 1,
                                             enabled        BOOLEAN NOT NULL DEFAULT TRUE,
                                             created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
    );

CREATE TABLE IF NOT EXISTS model_prices (
                                            id                 BIGSERIAL PRIMARY KEY,
                                            model_alias        TEXT NOT NULL,
                                            cost_input_per_1m  NUMERIC(18,6),
    cost_output_per_1m NUMERIC(18,6),
    sell_input_per_1m  NUMERIC(18,6),
    sell_output_per_1m NUMERIC(18,6),
    currency           TEXT NOT NULL DEFAULT 'CNY',
    effective_from     TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
    );

CREATE TABLE IF NOT EXISTS request_logs (
                                            request_id     UUID PRIMARY KEY,
                                            attempt_id     UUID NOT NULL,
                                            tenant_id      TEXT NOT NULL,
                                            user_id        TEXT NOT NULL,
                                            api_key_id     TEXT NOT NULL,
                                            model_alias    TEXT NOT NULL,
                                            provider       TEXT NOT NULL,
                                            upstream_model TEXT NOT NULL,
                                            status         TEXT NOT NULL,
                                            http_status    INT,
                                            latency_ms     INT,
                                            error_code     TEXT,
                                            created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
    );

CREATE TABLE IF NOT EXISTS usage_events (
                                            event_id      UUID PRIMARY KEY,
                                            event_type    TEXT NOT NULL,
                                            tenant_id     TEXT NOT NULL,
                                            user_id       TEXT NOT NULL,
                                            api_key_id    TEXT NOT NULL,
                                            request_id    UUID NOT NULL,
                                            attempt_id    UUID NOT NULL,
                                            resource_id   TEXT,
                                            usage_details JSONB NOT NULL DEFAULT '{}',
                                            usage_source  TEXT NOT NULL,
                                            status        TEXT NOT NULL,
                                            created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
    );

CREATE INDEX IF NOT EXISTS idx_usage_events_request ON usage_events(request_id);
CREATE INDEX IF NOT EXISTS idx_usage_events_tenant_time ON usage_events(tenant_id, created_at DESC);

INSERT INTO model_aliases(alias, provider, upstream_model, priority)
VALUES ('chat-default', 'tokenhub', 'hy4', 1)
    ON CONFLICT (alias) DO NOTHING;