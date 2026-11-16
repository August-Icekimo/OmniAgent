-- 014: group-chat-participation — 對話空間（chat）抽象：DM＝單人 chat、群組＝多人 chat。
-- turn 序列化改 per-chat；群組記憶以 chat_id 隔離（NULL＝個人／私訊記憶）。

CREATE TABLE IF NOT EXISTS chats (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    platform    text NOT NULL,
    external_id text NOT NULL,                 -- LINE userId/groupId/roomId；Telegram chat.id
    kind        text NOT NULL CHECK (kind IN ('dm', 'group')),
    title       text,
    settings    jsonb NOT NULL DEFAULT '{}',   -- 群組：{"enabled": true|false}（admin 核准後才回應）
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (platform, external_id)
);

CREATE TABLE IF NOT EXISTS chat_members (
    chat_id      uuid NOT NULL REFERENCES chats(id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (chat_id, user_id)
);

-- 群組旁聽脈絡（沒點名 Cindy 的訊息）；只供同一群組使用，保留 7 天
CREATE TABLE IF NOT EXISTS chat_messages (
    id             bigserial PRIMARY KEY,
    chat_id        uuid NOT NULL REFERENCES chats(id) ON DELETE CASCADE,
    sender_user_id uuid REFERENCES users(id) ON DELETE SET NULL,   -- NULL = 訪客
    sender_name    text,
    text           text,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS chat_messages_chat_created ON chat_messages (chat_id, created_at DESC);

ALTER TABLE message_queue     ADD COLUMN IF NOT EXISTS chat_id uuid;
ALTER TABLE turns             ADD COLUMN IF NOT EXISTS chat_id uuid REFERENCES chats(id);
ALTER TABLE conversations     ADD COLUMN IF NOT EXISTS chat_id uuid REFERENCES chats(id);
ALTER TABLE memory_embeddings ADD COLUMN IF NOT EXISTS chat_id uuid REFERENCES chats(id);

-- 群組訪客（未綁定成員）點名時的 turn 沒有 users.id
ALTER TABLE turns ALTER COLUMN user_id DROP NOT NULL;

CREATE INDEX IF NOT EXISTS message_queue_chat_pending ON message_queue (chat_id, created_at) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS conversations_chat_created ON conversations (chat_id, created_at DESC);
CREATE INDEX IF NOT EXISTS memory_embeddings_chat_id_idx ON memory_embeddings (chat_id);

-- 回填：每個既有帳號一個 dm chat；turns／conversations 依 (user, platform) 補 chat_id
INSERT INTO chats (platform, external_id, kind)
    SELECT 'line', line_id, 'dm' FROM line_accounts
    UNION ALL
    SELECT 'telegram', chat_id, 'dm' FROM telegram_accounts
ON CONFLICT (platform, external_id) DO NOTHING;

UPDATE turns t SET chat_id = c.id
FROM line_accounts la JOIN chats c ON c.platform = 'line' AND c.external_id = la.line_id
WHERE t.chat_id IS NULL AND t.platform = 'line' AND la.user_id = t.user_id;
UPDATE turns t SET chat_id = c.id
FROM telegram_accounts ta JOIN chats c ON c.platform = 'telegram' AND c.external_id = ta.chat_id
WHERE t.chat_id IS NULL AND t.platform = 'telegram' AND ta.user_id = t.user_id;
UPDATE conversations v SET chat_id = c.id
FROM line_accounts la JOIN chats c ON c.platform = 'line' AND c.external_id = la.line_id
WHERE v.chat_id IS NULL AND v.platform = 'line' AND la.user_id = v.user_id;
UPDATE conversations v SET chat_id = c.id
FROM telegram_accounts ta JOIN chats c ON c.platform = 'telegram' AND c.external_id = ta.chat_id
WHERE v.chat_id IS NULL AND v.platform = 'telegram' AND ta.user_id = v.user_id;

-- 序列化：每個 chat 一個進行中 turn（取代每個 user 一個）。
-- 先補完 chat_id 再換 index；舊的 active turn 若無 chat_id 不受新 index 約束（NULL 不衝突）。
DROP INDEX IF EXISTS turns_one_active_per_user;
CREATE UNIQUE INDEX IF NOT EXISTS turns_one_active_per_chat
    ON turns (chat_id) WHERE status IN ('assembling', 'processing');
