-- 013: family-onboarding — 陌生帳號可辨識通知＋一鍵綁定
-- 同一帳號只留一列（upsert 累加次數）；profile 存平台提供的人類可辨識資訊；resolution 記 admin 處置。
ALTER TABLE stranger_knocks
    ADD COLUMN IF NOT EXISTS display_name     text,
    ADD COLUMN IF NOT EXISTS profile          jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS seen_in_chat     text,
    ADD COLUMN IF NOT EXISTS message_count    int   NOT NULL DEFAULT 1,
    ADD COLUMN IF NOT EXISTS last_message     text,
    ADD COLUMN IF NOT EXISTS last_seen_at     timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN IF NOT EXISTS resolution       text,
    ADD COLUMN IF NOT EXISTS resolved_user_id uuid REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS resolved_at      timestamptz;

DO $$ BEGIN
    ALTER TABLE stranger_knocks ADD CONSTRAINT stranger_knocks_resolution_check
        CHECK (resolution IN ('bound', 'ignored'));
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;

CREATE UNIQUE INDEX IF NOT EXISTS stranger_knocks_platform_external
    ON stranger_knocks (platform, external_id);
