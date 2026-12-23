-- Run before 004. Any duplicate group must be resolved through an approved
-- data-repair process; this script never deletes or merges historical rows.
SELECT COALESCE(count(*), 0) AS duplicate_groups
FROM (
    SELECT request_id, attempt_id, event_type
    FROM usage_events
    GROUP BY request_id, attempt_id, event_type
    HAVING count(*) > 1
) AS duplicates;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM usage_events
        GROUP BY request_id, attempt_id, event_type
        HAVING count(*) > 1
    ) THEN
        RAISE EXCEPTION '004 preflight failed: duplicate usage_events keys exist';
    END IF;
END
$$;

-- Before migration the index may be absent. After migration it must be unique
-- and use exactly the three key columns in the expected order.
SELECT indexname, indexdef
FROM pg_indexes
WHERE schemaname = current_schema()
  AND tablename = 'usage_events'
  AND indexname = 'uq_usage_events_request_attempt_type';

DO $$
BEGIN
    IF to_regclass(quote_ident(current_schema()) || '.uq_usage_events_request_attempt_type') IS NOT NULL THEN
        IF NOT EXISTS (
            SELECT 1
            FROM pg_index AS i
            WHERE i.indexrelid = to_regclass(quote_ident(current_schema()) || '.uq_usage_events_request_attempt_type')
              AND i.indrelid = 'usage_events'::regclass
              AND i.indisunique
              AND i.indisvalid
              AND i.indpred IS NULL
              AND (
                  SELECT array_agg(a.attname ORDER BY u.ord)::text[]
                  FROM unnest(i.indkey) WITH ORDINALITY AS u(attnum, ord)
                  JOIN pg_attribute AS a
                    ON a.attrelid = i.indrelid AND a.attnum = u.attnum
              ) = ARRAY['request_id', 'attempt_id', 'event_type']::text[]
        ) THEN
            RAISE EXCEPTION '004 preflight failed: unique index definition is invalid';
        END IF;
    END IF;
END
$$;
