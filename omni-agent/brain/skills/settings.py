"""管理者可調設定。

預設值來自環境變數；admin 透過 admin_settings 工具寫進 home_context `setting:<name>` 覆寫，
reset 刪掉覆寫值、回到環境變數預設。讀取失敗（無 DB、值壞掉）一律退回預設，不讓設定擋住功能。
"""

import json
import logging
import os

logger = logging.getLogger("brain.skills.settings")

# --- 影片長度上限（analyze_video_url）---
VIDEO_MAX_MINUTES_ENV = "VIDEO_MAX_MINUTES"
VIDEO_MAX_MINUTES_DEFAULT = 30
# 下限 = video_fetch 的「需確認」門檻（6 分鐘）：上限比它低，6 分鐘內的影片反而不受上限管。
VIDEO_MAX_MINUTES_FLOOR = 6
# 上限受 TURN_PROCESSING_TIMEOUT（600s）約束：非 YouTube 影片要下載＋轉檔＋Gemini 分析，
# 45 分鐘時各段逾時合計已接近 600s；再長只會逾時失敗、使用者收不到回覆。
VIDEO_MAX_MINUTES_CEILING = 45
_VIDEO_KEY = "setting:video_max_minutes"


def _valid_minutes(v) -> int | None:
    try:
        m = int(v)
    except (TypeError, ValueError):
        return None
    return m if VIDEO_MAX_MINUTES_FLOOR <= m <= VIDEO_MAX_MINUTES_CEILING else None


def env_video_max_minutes() -> int:
    raw = os.getenv(VIDEO_MAX_MINUTES_ENV)
    if raw is None:
        return VIDEO_MAX_MINUTES_DEFAULT
    m = _valid_minutes(raw)
    if m is None:
        logger.warning("%s=%r 不在 %d–%d 分鐘，改用預設 %d", VIDEO_MAX_MINUTES_ENV, raw,
                       VIDEO_MAX_MINUTES_FLOOR, VIDEO_MAX_MINUTES_CEILING, VIDEO_MAX_MINUTES_DEFAULT)
        return VIDEO_MAX_MINUTES_DEFAULT
    return m


async def get_video_max_minutes(pool) -> tuple[int, str]:
    """回傳 (分鐘, 來源)；來源為 "admin"（home_context 覆寫）或 "default"（環境變數／內建預設）。"""
    if pool:
        try:
            row = await pool.fetchrow("SELECT value FROM home_context WHERE key = $1", _VIDEO_KEY)
            if row:
                v = row["value"]
                v = json.loads(v) if isinstance(v, str) else v  # asyncpg 未註冊 jsonb codec 時回 str
                m = _valid_minutes(v)
                if m is not None:
                    return m, "admin"
                logger.warning("%s 值 %r 無效，忽略", _VIDEO_KEY, v)
        except Exception as e:  # noqa: BLE001 — 讀設定失敗不擋功能
            logger.warning("讀取 %s 失敗，改用預設: %s", _VIDEO_KEY, e)
    return env_video_max_minutes(), "default"


async def set_video_max_minutes(pool, minutes) -> dict:
    m = _valid_minutes(minutes)
    if m is None:
        return {"success": False,
                "error": f"影片長度上限要是 {VIDEO_MAX_MINUTES_FLOOR}–{VIDEO_MAX_MINUTES_CEILING} 分鐘之間的整數。"}
    if not pool:
        return {"success": False, "error": "資料庫目前無法連線，設定沒有儲存。"}
    await pool.execute(
        "INSERT INTO home_context (key, value, updated_at) VALUES ($1, $2, NOW()) "
        "ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()",
        _VIDEO_KEY, json.dumps(m),
    )
    logger.info("video_max_minutes set to %d by admin", m)
    return {"success": True, "data": {"video_max_minutes": m, "source": "admin"}}


async def reset_video_max_minutes(pool) -> dict:
    if not pool:
        return {"success": False, "error": "資料庫目前無法連線，設定沒有變更。"}
    await pool.execute("DELETE FROM home_context WHERE key = $1", _VIDEO_KEY)
    m = env_video_max_minutes()
    logger.info("video_max_minutes reset to default %d", m)
    return {"success": True, "data": {"video_max_minutes": m, "source": "default"}}


async def admin_settings(pool, args: dict) -> dict:
    """admin_settings 工具入口（admin 限定、set/reset 需確認由 graph 把關）。never raise。"""
    action = str((args or {}).get("action") or "get")
    try:
        if action == "get":
            m, src = await get_video_max_minutes(pool)
            return {"success": True, "data": {
                "video_max_minutes": m, "source": src,
                "default_minutes": env_video_max_minutes(),
                "allowed_range": [VIDEO_MAX_MINUTES_FLOOR, VIDEO_MAX_MINUTES_CEILING],
            }}
        if action == "set":
            return await set_video_max_minutes(pool, (args or {}).get("video_max_minutes"))
        if action == "reset":
            return await reset_video_max_minutes(pool)
        return {"success": False, "error": f"不支援的動作：{action}（可用 get／set／reset）"}
    except Exception as e:  # noqa: BLE001 — 工具契約 never raise
        logger.exception("admin_settings failed")
        return {"success": False, "error": f"設定時發生錯誤（{type(e).__name__}）"}
