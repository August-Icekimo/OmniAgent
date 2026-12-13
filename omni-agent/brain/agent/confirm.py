"""確認往返的同意／取消判斷與回覆選項（reply-quick-options）。

舊判斷是子字串比對（`"好" in text`），「不好」「不可以」「好像怪怪的」都會被當成同意。
改為「整句」比對：去掉空白與標點後必須完全等於同意詞／取消詞之一。
按鈕送出的文字（CONFIRM_OPTIONS 的 text）必定落在對應詞組內。
"""

import re

# 點按後以使用者身分送出的文字；label 是按鈕上顯示的字。
# LINE Quick Reply label ≤ 20 字、Telegram callback_data ≤ 64 bytes，皆遠低於上限。
CONFIRM_OPTIONS = [
    {"label": "好，繼續", "text": "好"},
    {"label": "取消", "text": "取消"},
]

CANCELLED_REPLY = "好，已取消。"

# pending 確認的有效期：逾時的 pending 一律作廢（不恢復舊 tool_calls）。
# 須與 gateway/internal/handler/chats.go 的 confirmPendingTTL 一致。
CONFIRM_PENDING_TTL_SECONDS = 600.0

_AFFIRMATIVE = {"好", "好的", "好啊", "好喔", "可以", "確認", "繼續", "yes", "y", "ok", "okay", "go"}
_CANCEL = {"取消", "不要", "不用", "不用了", "算了", "no", "n", "cancel"}

# 空白、全半形標點、常見語氣符號與 emoji 以外的裝飾（保留文字與數字）
_STRIP_RE = re.compile(r"[\s\W_]+", re.UNICODE)


# 群組裡回確認要點名才過得了 gateway：「@OmniAgent_Cindy 好」「Cindy 好」→ 先去掉叫 Cindy 的部分再比對。
# 只去掉含 cindy 的 @提及（「@Cindy好」沒空白也行）；「@老公 可以」這種叫別人的不動，整句就不是確認詞。
_ADDRESS_RE = re.compile(r"(?:@[^\s@]*)?cindy", re.IGNORECASE)

# 帶問號是在反問（「好？」「取消？」），不算回覆確認。須與 gateway chats.go isConfirmReply 一致。
_QUESTION_MARKS = ("?", "？")


def _normalize(text: str | None) -> str:
    return _STRIP_RE.sub("", _ADDRESS_RE.sub("", text or "")).lower()


def _is_question(text: str | None) -> bool:
    return any(q in (text or "") for q in _QUESTION_MARKS)


def is_affirmative(text: str | None) -> bool:
    return not _is_question(text) and _normalize(text) in _AFFIRMATIVE


def is_cancel(text: str | None) -> bool:
    return not _is_question(text) and _normalize(text) in _CANCEL
