import asyncio
import logging
import os
from typing import List, Optional

import asyncpg
from google import genai
from google.genai import types as genai_types

logger = logging.getLogger("brain.memory.long_term")

from config.config_loader import get_embedding_model

# Embedding model 來自 routing_config.json 的 embedding.model。
# 原生輸出 3072 維，截為 768 以符合 pgvector HNSW index 上限（2000 維）。
# 注意：更換 embedding model 需重新 embed 既有記憶（向量空間不相容）。
EMBEDDING_DIMS = 768


class LongTermMemory:
    def __init__(self, pool: asyncpg.Pool, router=None):
        self.pool = pool
        self._embedding_model = get_embedding_model()
        self.router = router
        api_key = os.getenv("GEMINI_API_KEY")
        if api_key:
            self._genai_client = genai.Client(api_key=api_key)
        else:
            self._genai_client = None
            logger.warning("GEMINI_API_KEY not set — long-term memory embedding disabled")

    async def _get_embedding(self, text: str) -> List[float]:
        """Gets embedding from Google Gemini Embedding API."""
        if not self._genai_client:
            logger.error("Gemini client not available for embedding")
            return []

        try:
            result = self._genai_client.models.embed_content(
                model=self._embedding_model,
                contents=text,
                config=genai_types.EmbedContentConfig(
                    output_dimensionality=EMBEDDING_DIMS,
                ),
            )
            return list(result.embeddings[0].values)
        except Exception as e:
            logger.error(f"Gemini embedding failed: {e}")
            return []

    async def _summarize_conversation(self, messages: List[dict]) -> str:
        """Uses LLM (Gemini) to summarize the conversation round."""
        if not self.router:
            # Fallback to simple concatenation
            return "\n".join([f"{m['role']}: {m['content']}" for m in messages[-2:]])

        # Import inside to avoid circular dependency
        from llm import Message, Role

        system_prompt = (
            "你是一個負責提取家庭對話重點的秘書。請用 100 字以內摘要這段對話的關鍵資訊，"
            "例如家人的偏好、提到的計畫或重要生活瑣事。如果沒有有意義的資訊，回傳「無重要資訊」。"
        )

        # messages is a list of dicts from conversations table
        # Convert to LLM Message objects
        llm_messages = [Message(role=Role(m['role']), content=m['content']) for m in messages]

        try:
            # We want to force Gemini for this as per requirement
            response = await self.router.chat(llm_messages, system_prompt=system_prompt)
            if response and response.content:
                return response.content.strip()
            else:
                logger.warning("Summarization returned empty content, using fallback")
                for m in reversed(messages):
                    if m['role'] == 'user':
                        return m['content']
                return ""
        except Exception as e:
            logger.error(f"Summarization failed: {e}")
            # Fallback to last user message
            for m in reversed(messages):
                if m['role'] == 'user':
                    return m['content']
            return ""

    async def store(self, user_id: str, messages: List[dict], chat_id: str | None = None):
        """
        Extracts key info, generates embedding, and stores in `memory_embeddings`.
        Intended to be called asynchronously.
        chat_id：群組記憶（只在該群組召回）；None＝個人／私訊記憶。
        """
        if not self.pool:
            return

        summary = await self._summarize_conversation(messages)
        if not summary or "無重要資訊" in summary:
            return

        embedding = await self._get_embedding(summary)
        if not embedding:
            return

        try:
            # Convert embedding to pgvector-compatible string format
            embedding_str = "[" + ",".join(str(v) for v in embedding) + "]"

            async with self.pool.acquire() as conn:
                await conn.execute(
                    "INSERT INTO memory_embeddings (user_id, content, embedding, chat_id) "
                    "VALUES ($1, $2, $3::vector, $4)",
                    user_id or None, summary, embedding_str, chat_id
                )
            logger.info(f"Stored long-term memory for user {user_id}, dims={len(embedding)}")
        except Exception as e:
            logger.error(f"Failed to store long-term memory: {e}")

    async def recall(self, user_id: str, query: str, limit: int = 3, chat_id: str | None = None) -> List[str]:
        """
        Performs semantic search using pgvector.
        隱私隔離（group-chat-participation）：chat_id 給定 → 只搜該群組記憶；
        否則只搜此人的個人記憶（chat_id IS NULL），群組記憶不會進私訊。
        """
        if not self.pool:
            return []

        query_embedding = await self._get_embedding(query)
        if not query_embedding:
            return []

        try:
            embedding_str = "[" + ",".join(str(v) for v in query_embedding) + "]"

            async with self.pool.acquire() as conn:
                # Using cosine similarity operator <=>
                # pgvector 0.8+ uses <=> for cosine distance
                if chat_id:
                    rows = await conn.fetch(
                        """
                        SELECT content FROM memory_embeddings
                        WHERE chat_id = $1::uuid AND (embedding <=> $2::vector) < 0.8
                        ORDER BY embedding <=> $2::vector ASC
                        LIMIT $3
                        """,
                        chat_id, embedding_str, limit
                    )
                else:
                    rows = await conn.fetch(
                        """
                        SELECT content FROM memory_embeddings
                        WHERE user_id = $1 AND chat_id IS NULL AND (embedding <=> $2::vector) < 0.8
                        ORDER BY embedding <=> $2::vector ASC
                        LIMIT $3
                        """,
                        user_id, embedding_str, limit
                    )
                return [row['content'] for row in rows]
        except Exception as e:
            logger.error(f"Failed to recall long-term memory: {e}")
            return []
