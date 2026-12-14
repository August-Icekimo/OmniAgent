"""工具註冊表：skill → ToolSpec（provider-native function calling）+ 執行分派。

ToolSpec 描述提供給模型（見 llm/base.py）；執行分派沿用既有 skill 實作
（terminal→sandbox、web_search→SearXNG、fetch_url／analyze_video_url→brain 內抓取、其餘→SKILLS_URL）。安全把關（terminal
admin 閘門、危險命令封鎖）在 graph 的工具迴圈執行前進行，不在此。
"""

import logging
import os

import httpx

from llm import ToolSpec

logger = logging.getLogger("brain.agent.tools")


# 提供給模型的工具清單（描述沿用 tools_prompt 的語意，附 JSON schema）
TOOL_SPECS: list[ToolSpec] = [
    ToolSpec(
        name="terminal",
        description=(
            "在 HomeLab 受限沙箱執行 shell 命令（查看系統狀態、磁碟、程序、檔案等）。"
            "僅管理者本人可用；使用者明確要求「執行/跑/查看系統」某個命令時才用，閒聊不要用。"
        ),
        parameters={
            "type": "object",
            "properties": {
                "command": {"type": "string", "description": "要執行的 shell 命令"},
                "timeout": {"type": "integer", "description": "逾時秒數，預設 30"},
                "background": {"type": "boolean", "description": "長命令是否背景執行，預設 false"},
            },
            "required": ["command"],
        },
    ),
    ToolSpec(
        name="web_search",
        description=(
            "搜尋網路上的即時資訊（新聞、天氣、店家、時事，或你不確定的最新知識）。"
            "涉及「現在/今天/最新/最近」或訓練資料之後的事實優先用；一般閒聊或意見交流不用。"
            "結果只有標題與摘要；摘要不足以回答（例如要具體數字、版本、日期、條文）時，"
            "再用 fetch_url 讀 1–2 個最相關結果的正文。"
        ),
        parameters={
            "type": "object",
            "properties": {
                "query": {"type": "string", "description": "搜尋關鍵字"},
                "limit": {"type": "integer", "description": "結果數，預設 5"},
            },
            "required": ["query"],
        },
    ),
    ToolSpec(
        name="fetch_url",
        description=(
            "打開網頁（或 PDF）讀取正文，會自動處理需要 JavaScript 的頁面。"
            "用於 web_search 摘要不夠、或使用者直接給了網址要你看內容時；一次最多 3 個網址，長頁面只回頭尾。"
            "只能讀公開網路，內網／區網位址會被拒絕。"
            "讀取失敗代表「頁面打不開」，不等於「查無資料」，請如實告知或換一個來源。"
        ),
        parameters={
            "type": "object",
            "properties": {
                "urls": {
                    "type": "array",
                    "items": {"type": "string"},
                    "description": "要讀取的網址（http/https），最多 3 個",
                },
            },
            "required": ["urls"],
        },
    ),
    ToolSpec(
        name="analyze_video_url",
        description=(
            "看影片連結的內容（YouTube、TikTok、Instagram Reels、抖音、X、小紅書、B站）："
            "下載影片後交給多模態模型實際觀看，回傳影片內容描述。"
            "使用者丟短影音／影片連結、問「這影片在講什麼」時用；影片連結不要用 fetch_url（它只讀網頁文字）。"
            "只處理單支影片，有長度上限（管理者可調，預設 30 分鐘；超過 6 分鐘系統會自動先問使用者）。"
            "失敗訊息（需要 cookie、被平台封鎖、超過長度…）請照實轉述給使用者。"
        ),
        parameters={
            "type": "object",
            "properties": {
                "url": {"type": "string", "description": "影片網址（含分享短網址，如 vt.tiktok.com）"},
                "instruction": {
                    "type": "string",
                    "description": "使用者想知道的重點（例如「影片裡的食譜步驟」）；沒有特別要求可省略",
                },
            },
            "required": ["url"],
        },
    ),
    ToolSpec(
        name="delegate_to_specialist",
        description=(
            "把『長文摘要/總結』這類外包工作，委派給隔離容器中的 specialist agent 處理。"
            "使用者貼一段長文要你摘要、或要求總結長內容時用；一般短回答、閒聊不要用。"
        ),
        parameters={
            "type": "object",
            "properties": {
                "task": {
                    "type": "string",
                    "description": "要委派的內容（要摘要的長文，可含指示）",
                },
            },
            "required": ["task"],
        },
    ),
    ToolSpec(
        name="admin_settings",
        description=(
            "查看或調整 Cindy 的管理設定（目前只有影片分析長度上限 video_max_minutes）。"
            "僅管理者可用；管理者問「影片上限是多少」用 get，說「把影片上限改成 N 分鐘」用 set，"
            "說「恢復預設」用 reset。"
        ),
        parameters={
            "type": "object",
            "properties": {
                "action": {"type": "string", "enum": ["get", "set", "reset"]},
                "video_max_minutes": {
                    "type": "integer",
                    "description": "set 時必填：影片長度上限（分鐘，6–45）",
                },
            },
            "required": ["action"],
        },
    ),
    ToolSpec(
        name="wake_on_lan",
        description="喚醒指定的伺服器（送 Wake-on-LAN magic packet）。",
        parameters={
            "type": "object",
            "properties": {
                "mac": {"type": "string", "description": "目標機器 MAC 位址，格式 AA:BB:CC:DD:EE:FF"},
            },
            "required": ["mac"],
        },
    ),
    ToolSpec(
        name="cockpit",
        description="HomeLab 伺服器管理：查詢狀態或重啟服務。",
        parameters={
            "type": "object",
            "properties": {
                "action": {"type": "string", "enum": ["status", "restart_service"]},
                "service": {"type": "string", "description": "服務名稱（restart_service 時必填）"},
            },
            "required": ["action"],
        },
    ),
]

# 名稱 → ToolSpec，方便查詢
TOOL_SPECS_BY_NAME = {t.name: t for t in TOOL_SPECS}

# family-onboarding：會動到主機／家中設備的工具只給 admin。
ADMIN_ONLY_TOOLS = frozenset({"terminal", "wake_on_lan", "cockpit", "admin_settings"})


def tool_allowed(name: str, role: str | None) -> bool:
    """role：admin／member／guest（未知一律當 member，保守）。guest 不給任何工具。"""
    if role == "admin":
        return True
    if role == "guest":
        return False
    return name not in ADMIN_ONLY_TOOLS


def tools_for_role(role: str | None) -> list:
    return [t for t in TOOL_SPECS if tool_allowed(t.name, role)]


def tool_needs_confirmation(name: str, args: dict) -> bool:
    """此 tool_call 是否需「執行前確認」。

    terminal **不需確認**：沙箱已隔離（read_only fs、危險命令封鎖、資源限制），
    執行安全由沙箱顧好，直接跑。其餘有真實世界副作用、不受沙箱保護的寫入工具
    （wake_on_lan、cockpit restart_service…）仍需確認。
    """
    # delegate_to_specialist：摘要類唯讀工作，無真實世界副作用 → 不需確認。
    # fetch_url：唯讀 GET（SSRF 已擋內網），無副作用 → 不需確認。
    # analyze_video_url：唯讀下載＋分析、暫存即刪，無副作用 → 不需確認。
    if name in ("web_search", "fetch_url", "analyze_video_url", "terminal", "delegate_to_specialist"):
        return False
    if name == "cockpit":
        return (args or {}).get("action") == "restart_service"
    if name == "admin_settings":  # 查看不需確認；set／reset 會改設定 → 確認
        return (args or {}).get("action", "get") != "get"
    return True  # wake_on_lan 及未知工具：保守視為寫入需確認


async def execute_tool(name: str, args: dict, model_router, confirmed: bool = False) -> dict:
    """執行單一工具，回傳統一 dict 結果（沿用既有 skill 實作）。

    confirmed：本輪是使用者同意後的確認往返恢復（供「執行中才知道要不要問」的工具使用，
    例如 analyze_video_url 的長影片）。"""
    args = args or {}

    if name == "terminal":
        from skills.terminal import get_terminal_skill
        skill = get_terminal_skill()
        command = str(args.get("command") or "").strip()
        if not command and not args.get("task_id"):
            return {"success": False, "error": "缺少命令 command"}
        return await skill.execute(
            command,
            timeout=args.get("timeout", 30),
            background=bool(args.get("background", False)),
            task_id=args.get("task_id"),
        )

    if name == "delegate_to_specialist":
        from skills.specialist import get_specialist_client, redact_names
        from skills import specialist_breaker as breaker
        client = get_specialist_client()
        task = str(args.get("task") or "").strip()
        if not task:
            return {"success": False, "error": "缺少委派內容 task"}
        pool = getattr(model_router, "_db_pool", None) if model_router else None
        # 429 circuit breaker：open 期間直接降級、不送 AGY（D3）。
        # 先問「能不能送」再做 de-id，open 期間不浪費名單查詢。
        allowed, half_open = await breaker.allow(pool)
        if not allowed:
            return {"success": False, "error": "specialist 暫時休息中（API 額度保護），稍後再試"}
        # 去識別化：送出前抹除家人姓名（容器邊界即隱私邊界，AGY 永不見 people memory）。
        # 範圍：users.name 的字面替換；暱稱/稱謂等不在本 PoC 涵蓋（見 change doc Task 4）。
        if pool:
            try:
                rows = await pool.fetch(
                    "SELECT name FROM users WHERE name IS NOT NULL AND length(name) >= 2"
                )
                task = redact_names(task, [r["name"] for r in rows])
            except Exception as e:  # noqa: BLE001 — 取名單失敗不阻斷委派
                logger.warning("de-id 取名單失敗，改以原文委派: %s", e)
        else:
            logger.warning("無 DB pool，跳過 de-id（委派內容未遮蔽）")
        result = await client.delegate(task)
        if result.get("success"):
            if half_open:
                await breaker.close(pool)  # 試打成功 → 關閉 breaker
        elif breaker.is_quota_error(result.get("error", "")):
            await breaker.trip(pool, reason=result.get("error", ""))  # 偵測 429 → 開啟
        return result

    if name == "web_search":
        from skills.web_search import get_web_search_provider
        provider = get_web_search_provider()
        query = str(args.get("query") or "").strip()
        if not query:
            return {"success": False, "error": "缺少搜尋關鍵字 query"}
        return await provider.search(query, limit=args.get("limit", 5))

    if name == "fetch_url":
        from skills.web_fetch import fetch_urls
        return await fetch_urls(args.get("urls") or args.get("url") or [])

    if name == "analyze_video_url":
        from skills.video_fetch import analyze_video_url
        return await analyze_video_url(args.get("url"), args.get("instruction"), model_router,
                                       confirmed=confirmed)

    if name == "admin_settings":
        from skills.settings import admin_settings
        return await admin_settings(getattr(model_router, "_db_pool", None) if model_router else None, args)

    # 其餘技能（wake_on_lan / cockpit …）走 Go Skills Server
    skills_url = os.getenv("SKILLS_URL")
    if not skills_url:
        return {"status": "error", "error": "SKILLS_URL not configured"}
    try:
        async with httpx.AsyncClient() as client:
            resp = await client.post(
                f"{skills_url}/skill/execute",
                json={"skill": name, "params": args},
                timeout=10.0,
            )
            return resp.json()
    except Exception as e:  # noqa: BLE001
        logger.error(f"Skill execution failed ({name}): {e}")
        return {"status": "error", "error": str(e)}
