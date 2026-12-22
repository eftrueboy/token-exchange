-- One llm_call usage fact per request attempt. Existing duplicate rows make this
-- migration fail; resolve them through an approved data-repair process first.
CREATE UNIQUE INDEX IF NOT EXISTS uq_usage_events_request_attempt_type
    ON usage_events (request_id, attempt_id, event_type);
