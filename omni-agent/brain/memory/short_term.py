import json
import logging
from datetime import datetime
import asyncpg

logger = logging.getLogger("brain.memory.short_term")

class ShortTermMemory:
    def __init__(self, pool: asyncpg.Pool):
        self.pool = pool

    async def save(self, user_id: str, platform: str, messages: list[dict], metadata: dict = None,
                   chat_id: str | None = None, index_scope: str | None = None):
        """
        Saves user and assistant messages to the `conversations` table.
        Updates the memory index (summary) for the user.
        chat_id：所屬 chat（群組歷史以此隔離）；index_scope：memory_index 的鍵（預設 user_id；群組用 chat:<id>）。
        """
        if not self.pool:
            logger.warning(f"No DB pool, skipping short-term save for user {user_id}")
            return

        try:
            # 將 metadata 注入到最後一則 (Assistant) 訊息中
            if metadata:
                for msg in reversed(messages):
                    if msg['role'] == 'assistant':
                        msg.update(metadata)
                        break

            # Serialize each message dict to JSON string for jsonb[] column
            serialized = [json.dumps(m, ensure_ascii=False) for m in messages]

            async with self.pool.acquire() as conn:
                # Ensure user exists (Gateway already handles this)
                # await conn.execute("...")

                # Store the full conversation
                await conn.execute(
                    "INSERT INTO conversations (user_id, platform, messages, chat_id) VALUES ($1, $2, $3::jsonb[], $4)",
                    user_id or None, platform, serialized, chat_id
                )

                # Update memory index (lightweight summary) - accumulate history
                key = f"memory_index:{index_scope or user_id}"
                row = await conn.fetchrow("SELECT value FROM home_context WHERE key = $1", key)

                existing_summary = []
                if row and row['value']:
                    v = row['value']
                    existing_summary = json.loads(v) if isinstance(v, str) else v

                new_entries = []
                for msg in messages:
                    if msg['role'] == 'user':
                        text = msg['content'][:50] + ("..." if len(msg['content']) > 50 else "")
                        new_entries.append(text)

                # Prepend new entries and truncate to last 5
                updated_summary = (new_entries + existing_summary)[:5]

                if updated_summary:
                    await conn.execute(
                        """
                        INSERT INTO home_context (key, value)
                        VALUES ($1, $2::jsonb)
                        ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()
                        """,
                        key, json.dumps(updated_summary, ensure_ascii=False)
                    )
        except Exception as e:
            logger.error(f"Failed to save short-term memory for user {user_id}: {e}")
            # Do not re-raise to avoid breaking /chat

    async def load(self, user_id: str, limit: int = 5, chat_id: str | None = None) -> list[dict]:
        """
        Loads the most recent N rounds of conversation history.
        chat_id 給定 → 該群組的歷史；否則此人的私訊歷史（跨平台，不含群組）。
        """
        if not self.pool:
            return []

        try:
            async with self.pool.acquire() as conn:
                if chat_id:
                    rows = await conn.fetch(
                        "SELECT messages, created_at FROM conversations WHERE chat_id = $1::uuid "
                        "ORDER BY created_at DESC LIMIT $2",
                        chat_id, limit
                    )
                else:
                    rows = await conn.fetch(
                        "SELECT messages, created_at FROM conversations "
                        "WHERE user_id = $1 AND (chat_id IS NULL OR chat_id IN (SELECT id FROM chats WHERE kind = 'dm')) "
                        "ORDER BY created_at DESC LIMIT $2",
                        user_id, limit
                    )

                history = []
                # Rows are newest first, we want them oldest first
                for row in reversed(rows):
                    # 每 row = 一輪對話；附上該輪時間（_ts）供 prompt 端做 gap-aware 標時。
                    # created_at 為 timestamptz（asyncpg 回 UTC-aware）。
                    round_ts = row['created_at']
                    for msg in row['messages']:
                        # jsonb[] elements may come back as strings
                        m = json.loads(msg) if isinstance(msg, str) else dict(msg)
                        m["_ts"] = round_ts
                        history.append(m)
                return history
        except Exception as e:
            logger.error(f"Failed to load short-term memory for user {user_id}: {e}")
            return []
