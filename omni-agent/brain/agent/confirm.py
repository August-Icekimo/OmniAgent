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

# pending 逾時後才回「好」（或按「好，繼續」）：明說沒執行，而不是沒反應或當成新話題。
EXPIRED_REPLY = "這個確認已經過期了（超過 10 分鐘沒回覆），剛剛那個動作沒有執行。需要的話請再跟我說一次。"

# 群組裡 admin 發起的確認，其他成員回「好」／「取消」（有點名時）：說明要等 admin。
ADMIN_ONLY_CONFIRM_REPLY = "這個動作是管理員要求的，要由管理員本人確認或取消喔。"

# pending 確認的有效期：逾時的 pending 一律作廢（不恢復舊 tool_calls）。
# gateway/internal/handler/chats.go 的 confirmNoticeWindow（1 小時）須大於這個值：逾時後到 1 小時內的確認詞會送來，brain 回 EXPIRED_REPLY。
CONFIRM_PENDING_TTL_SECONDS = 600.0

_AFFIRMATIVE = {"好", "好的", "好啊", "好喔", "可以", "確認", "繼續", "yes", "y", "ok", "okay", "go"}
_CANCEL = {"取消", "不要", "不用", "不用了", "算了", "no", "n", "cancel"}

# 空白、全半形標點、常見語氣符號與 emoji 以外的裝飾（保留文字與數字）
_STRIP_RE = re.compile(r"[\s\W_]+", re.UNICODE)


# 群組裡回確認要點名才過得了 gateway：「@Cindy 好」「Cindy 好」→ 先去掉叫 Cindy 的部分再比對。
# gateway 已依平台提及位置把點名 Cindy 統一改寫成「@Cindy」；手打的「@OmniAgent_Cindy」也認。
# 手打的 @提及只認 Cindy 自己的寫法（@Cindy、@Cindy_bot、@CindyBot、@OmniAgent_Cindy），後面不能再接英數底線。
# 「@CindyLee」「@alice_cindy」是別人：只會去掉 cindy、留下 @，整句就不算確認。
_ADDRESS_RE = re.compile(r"@(?:omniagent_)?cindy(?:_?bot)?(?![A-Za-z0-9_])|cindy", re.IGNORECASE)

# 問號的各種寫法（含 emoji）。須與 gateway chats.go questionMarks 一致。
_QUESTION_MARKS = "?？❓❔⁇⁈⁉"

# 帶問號是在反問（「好？」「取消？」）；去掉 Cindy 之後還有 @ 是在叫別人（「@老公 好」「@❤️ 好」）。
# 兩者都不算回覆確認。須與 gateway chats.go isConfirmReply 一致。
_NOT_A_REPLY_CHARS = (*_QUESTION_MARKS, "@")


def _normalize(text: str | None) -> str:
    return _STRIP_RE.sub("", _ADDRESS_RE.sub("", text or "")).lower()


def _disqualified(text: str | None) -> bool:
    rest = _ADDRESS_RE.sub("", text or "")
    return any(c in rest for c in _NOT_A_REPLY_CHARS)


def is_affirmative(text: str | None) -> bool:
    return not _disqualified(text) and _normalize(text) in _AFFIRMATIVE


def is_cancel(text: str | None) -> bool:
    return not _disqualified(text) and _normalize(text) in _CANCEL


def is_confirm_question(text: str | None) -> bool:
    """「好？」「取消？」：對確認在反問。這種回覆不該消耗掉 pending（使用者問完通常還會再回「好」）。"""
    rest = _ADDRESS_RE.sub("", text or "")
    return any(q in rest for q in _QUESTION_MARKS) and _normalize(text) in (_AFFIRMATIVE | _CANCEL)


def pick_confirm_text(plain_by_msg: list[tuple], is_group: bool) -> str | None:
    """從一個 turn 的 [(訊息, 原文)] 挑出拿來比對同意／取消的那一句；None＝這個 turn 不碰 pending。

    群組的 burst 會混多人，而恢復的 tool_calls 以最後一則的發話者身分執行：所以只看「那個人自己」的
    最後一句，不能拿別人的「好」配他的權限（例：成員「@Cindy 好」＋admin 一張沒文字的圖）。
    最後一則是訪客就整個不碰。私訊只有一個人，取最後一句有文字的。不併句（「好」「好」不會變「好好」）。
    """
    if not plain_by_msg:
        return None
    speaker = plain_by_msg[-1][0]
    if is_group and (speaker.sender_role == "guest" or not speaker.user_id):
        return None
    texts = [t for m, t in plain_by_msg
             if t.strip() and (not is_group or m.user_id == speaker.user_id)]
    return texts[-1] if texts else None
