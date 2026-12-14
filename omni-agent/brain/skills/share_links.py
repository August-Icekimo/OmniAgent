"""影片分析回覆固定附原始連結：使用者把 Cindy 的回覆轉傳給朋友時，一則訊息就帶著影片。

- clean_share_url：去掉分享者追蹤參數（YouTube si、IG igsh、B站 spm_id_from…），轉傳時不洩漏分享者；
  打開影片必需的參數（YouTube v／t／list、小紅書 xsec_token…）一律保留。
- append_source_links：回覆裡還沒有這支影片的連結才補在結尾（模型常自己用 [標題](網址) 帶上，不重複）。
純函式、無外部相依。
"""

import re
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

# 只拿掉「分享追蹤」參數；不認得的參數一律保留（寧可多帶，也不要把連結弄壞）
_TRACKING_PARAMS = frozenset({
    "si", "igsh", "igshid", "fbclid", "feature",
    "spm_id_from", "vd_source", "share_source", "share_medium", "share_plat", "share_tag",
})

_YOUTUBE_ID_RE = re.compile(
    r"(?:youtu\.be/|youtube\.com/(?:watch\?(?:.*&)?v=|shorts/|live/|embed/))([A-Za-z0-9_-]{11})"
)

SOURCE_LINK_PREFIX = "🔗 原始影片："


def clean_share_url(url: str) -> str:
    try:
        parts = urlsplit(url.strip())
    except ValueError:
        return url.strip()
    if not parts.scheme or not parts.netloc:
        return url.strip()
    query = [(k, v) for k, v in parse_qsl(parts.query, keep_blank_values=True)
             if k.lower() not in _TRACKING_PARAMS and not k.lower().startswith("utm_")]
    return urlunsplit((parts.scheme, parts.netloc, parts.path, urlencode(query), parts.fragment))


def _youtube_id(url: str) -> str | None:
    m = _YOUTUBE_ID_RE.search(url)
    return m.group(1) if m else None


def _link_present(reply: str, url: str) -> bool:
    """回覆裡是否已有這支影片的連結（忽略 http(s) 與 www 差異；YouTube 以影片 ID 判斷，
    youtu.be／watch?v= 等寫法都算）。"""
    vid = _youtube_id(url)
    if vid:
        # 直接在整段回覆裡找所有 YouTube ID：中文排版沒空白時 \S+ 會把多支連結黏成一段、只認到第一支
        return any(vid == m.group(1) for m in _YOUTUBE_ID_RE.finditer(reply))
    bare = re.sub(r"^https?://(www\.)?", "", url).rstrip("/")
    return bool(bare) and bare in reply


def append_source_links(reply: str, urls: list[str]) -> str:
    """把回覆裡還沒出現的影片連結補在結尾，一支一行。"""
    missing = []
    for u in urls:
        if u and u not in missing and not _link_present(reply, u):
            missing.append(u)
    if not missing:
        return reply
    return reply.rstrip() + "\n\n" + "\n".join(f"{SOURCE_LINK_PREFIX}{u}" for u in missing)
