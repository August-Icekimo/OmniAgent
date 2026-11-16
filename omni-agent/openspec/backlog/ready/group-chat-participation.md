---
slug: group-chat-participation
status: in-progress
domain: gateway
size: L
priority: P1
created: 2026-11-11
---

# Cindy 參與多人群組對話（該不該開口的判斷）

## Why
Cindy 目前只支援 LINE／Telegram **1:1**：gateway 以 `event.Source.UserId` 識別使用者
（gateway/internal/handler/line.go），turn 依 per-user 序列化；conversational-turn-assembly 與
topic-threading-and-open-loops 兩卡皆明列「群組 deferred」。家庭群組是家人最自然的使用場景，
現在 Cindy 在群組裡等於不存在。

## What (high-level)
Cindy 能加入家庭群組，在被點名或「隱性被問」（例：「誰知道明天會不會下雨？」）時適度回應，
其餘時間安靜旁聽；插話敏感度可調（亂插話比漏接代價高，預設保守）。

## Acceptance hints
- 明確點名（@Cindy／回覆 Cindy 的訊息／提及名字）必回
- 一般閒聊不插話
- 判斷層失效（逾時／離線）時退回「只回應明確點名」——fail-closed、不卡 turn（記取 local-llm-retirement Task 1 卡 361s 的教訓）
- 群組內容不洩漏到私訊（依 Open question 2 的隱私決策）

## Decisions（2026-11-16 groom，原 Open questions 收斂）
1. **身分模型**：新增 `chats`／`chat_members`／`chat_messages`；turn 序列化改 per-chat（DM＝單人 chat）。schema 已確認（migration 014）。
2. **隱私**：群組記憶只留在該群組（`memory_embeddings.chat_id`）；私訊記憶不帶進群組，反之亦然。
3. **平台能見度**：TG 需 admin 於 BotFather `/setprivacy` Disable 才有旁聽脈絡；未關閉時仍可回應點名。LINE 需開啟允許加入群組。
4. **判斷層**：本期只做規則點名（@mention／回覆 Cindy／文字含 Cindy），fail-closed；分類器延後。
5. **成本**：規則判斷 0 成本；只有點名才叫 LLM。
6. 影子模式：延後。
7. LINE 配額：點名回覆優先用 reply token（免費）。
- **未綁定成員**：回應但當訪客——無工具、不讀寫記憶；記一筆 knock 通知 admin（附群組名）。

## Open questions

## Links
- Roadmap: openspec/backlog/ROADMAP.md（隱私顆粒度：LINE 群組 vs 私訊）
- Depends on: conversational-turn-assembly（已歸檔）
- Related: topic-threading-and-open-loops、local-llm-retirement
- 參考：Jev 文章 https://x.com/criscxuan/status/2101841402896474478 ；macOS 27 `fm` 教學 https://www.kocpc.com.tw/archives/669991
