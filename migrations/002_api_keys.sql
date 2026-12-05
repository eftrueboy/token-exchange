CREATE TABLE IF NOT EXISTS api_keys (
                                        id          TEXT PRIMARY KEY,
                                        tenant_id   TEXT NOT NULL,
                                        user_id     TEXT NOT NULL,
                                        key_hash    TEXT NOT NULL UNIQUE,
                                        status      TEXT NOT NULL DEFAULT 'active',
                                        created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
    );

-- 插入一个测试用的 Demo Key。
-- 明文是 sk-demo-123456，SHA256 哈希值如下：
INSERT INTO api_keys (id, tenant_id, user_id, key_hash)
VALUES (
           'key_demo_01',
           'tenant_demo_01',
           'user_demo_01',
           '8f434346648f6b96df89dda901c5176b10a6d83961dd3c1ac88b59b2dc327aa4'
       ) ON CONFLICT (id) DO NOTHING;
