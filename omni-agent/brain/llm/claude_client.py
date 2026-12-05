"""Claude provider — 使用 anthropic 官方 SDK，啟用 Prompt Caching。"""

import asyncio
import os
import anthropic
from .base import (
    CHECK_MODEL_TIMEOUT, ModelClient, Message, LLMResponse, Role, ToolCall, ToolSpec,
)


def _to_anthropic_messages(messages: list[Message]) -> list[dict]:
    """內部 Message → Anthropic messages。

    Anthropic 沒有 tool role：工具結果以 `tool_result` block 放進 **user** 訊息，
    且同一輪的多個 tool_result 必須**合併進同一則 user 訊息**（緊跟在帶 tool_use
    的 assistant 訊息之後）。assistant 的 tool_calls → tool_use block。
    """
    out: list[dict] = []
    pending_results: list[dict] = []

    def flush_results():
        if pending_results:
            out.append({"role": "user", "content": list(pending_results)})
            pending_results.clear()

    for m in messages:
        if m.role == Role.SYSTEM:
            continue
        if m.role == Role.TOOL:
            pending_results.append({
                "type": "tool_result", "tool_use_id": m.tool_call_id, "content": m.content or ""})
            continue
        flush_results()
        if m.role == Role.ASSISTANT and m.tool_calls:
            blocks: list[dict] = []
            if m.content:
                blocks.append({"type": "text", "text": m.content})
            for tc in m.tool_calls:
                blocks.append({"type": "tool_use", "id": tc.id, "name": tc.name, "input": tc.arguments})
            out.append({"role": "assistant", "content": blocks})
        else:
            out.append({"role": m.role.value, "content": m.content})
    flush_results()
    return out


class ClaudeClient(ModelClient):
    """Anthropic Claude 客戶端，支援 prompt caching。"""

    def __init__(self, model: str):
        # model 來自 routing_config.json（唯一來源），不留預設值
        self._client = anthropic.AsyncAnthropic(
            api_key=os.environ["ANTHROPIC_API_KEY"],
        )
        self._model = model

    async def chat(
        self,
        messages: list[Message],
        *,
        system_prompt: str | None = None,
        temperature: float | None = 0.7,
        max_tokens: int = 4096,
        tools: list[ToolSpec] | None = None,
        tool_choice: str = "auto",
        thinking_budget: int | None = None,
        model: str | None = None,
    ) -> LLMResponse:
        # 與 Gemini／Local 簽名對齊，讓 router 的第一次呼叫（帶 thinking_budget 與 model）直接成立，
        # 不再落到 except TypeError 的無 model 重試（那條路徑會讓 routing_config 的覆寫失效）。
        # thinking_budget 對 Claude 目前無對應（extended thinking 未接線），接受但忽略。
        kwargs: dict = {
            "model": model or self._model,
            "max_tokens": max_tokens,
            "messages": _to_anthropic_messages(messages),
        }
        # None = routing_config 宣告此 model 不收 temperature（supports_temperature: false）
        if temperature is not None:
            kwargs["temperature"] = temperature

        if tools:
            kwargs["tools"] = [
                {"name": t.name, "description": t.description, "input_schema": t.parameters}
                for t in tools
            ]
            kwargs["tool_choice"] = {"type": tool_choice}  # "auto" | "any"

        # Prompt Caching：將 system prompt 標記為可快取
        # 這會讓 Anthropic 在伺服器端快取此段 prompt，後續請求直接命中
        # 對於每次都注入的 SOUL.md 來說，cache hit rate 會非常高
        if system_prompt:
            kwargs["system"] = [
                {
                    "type": "text",
                    "text": system_prompt,
                    "cache_control": {"type": "ephemeral"},
                }
            ]

        response = await self._client.messages.create(**kwargs)

        usage = {}
        if response.usage:
            usage = {
                "input_tokens": response.usage.input_tokens,
                "output_tokens": response.usage.output_tokens,  # 已含 thinking
            }
            details = getattr(response.usage, "output_tokens_details", None)
            if details and getattr(details, "thinking_tokens", None) is not None:
                usage["reasoning_tokens"] = details.thinking_tokens
            # cache 相關 usage 欄位（如果有的話）
            if hasattr(response.usage, "cache_creation_input_tokens"):
                usage["cache_creation_tokens"] = response.usage.cache_creation_input_tokens
            if hasattr(response.usage, "cache_read_input_tokens"):
                usage["cache_read_tokens"] = response.usage.cache_read_input_tokens

        cached = usage.get("cache_read_tokens", 0) > 0

        # 解析 content blocks：text 串接為 content，tool_use 正規化為 tool_calls
        text_parts: list[str] = []
        tool_calls: list[ToolCall] = []
        for block in response.content:
            if block.type == "text":
                text_parts.append(block.text)
            elif block.type == "tool_use":
                tool_calls.append(ToolCall(id=block.id, name=block.name, arguments=block.input or {}))

        finish_reason = "tool_calls" if response.stop_reason == "tool_use" else (response.stop_reason or "")

        return LLMResponse(
            content="".join(text_parts),
            # 回報 API 實際使用的 id（router 可能以 config 覆寫），非建構子預設值
            model=getattr(response, "model", None) or kwargs["model"],
            provider="claude",
            usage=usage,
            cached=cached,
            finish_reason=finish_reason,
            tool_calls=tool_calls,
        )

    def provider_name(self) -> str:
        return "claude"

    def model_name(self) -> str:
        return self._model

    async def check_model(self, model_id: str) -> None:
        # GET /v1/models/{id}：退役或不存在的 id 回 404（NotFoundError）、key 無效回 401。
        await asyncio.wait_for(
            self._client.models.retrieve(model_id), timeout=CHECK_MODEL_TIMEOUT
        )

    async def supports_vision(self) -> bool:
        # 模型本身支援 vision，但本 client 尚未實作內部 image block →
        # Anthropic source 格式的轉換，原樣轉送會 400 — 在轉換完成前回報 False，
        # 讓 router 能力閘門跳過，避免 image payload 白打一次 API。
        return False
