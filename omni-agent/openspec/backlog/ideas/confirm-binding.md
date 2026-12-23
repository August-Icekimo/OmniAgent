---
slug: confirm-binding
status: idea
domain: gateway
size: M
priority: P1
created: 2026-12-24
---

# 每筆確認綁定專屬 ID，「好」只核准它回應的那一件事

## Why
2026-12-23 review 12-14 的確認流程，找到 6 個問題。借用他人身分、整批未揭露、誤認確認三項已修並上線
（`dd30e5c`、`c4dcca7`、`69a4bdd`）。剩下三項同源：**確認只是一句「好」，沒有記錄它在回應哪一筆、來自哪個對話**。
以下都是讀程式推論，尚未在真平台重現。

1. **舊確認可能核准新動作**：Telegram 按鈕的 `callback_data` 只有文字「好」。先打字回「好」執行了 A，
   A 的舊按鈕還在；等 Cindy 問 B 時誤點舊按鈕，就會執行 B。webhook 重送同理：gateway 每次產生新的 UUID，
   入列前沒有用平台的事件／訊息 ID 去重。
2. **Telegram 群組的確認按鈕沒反應**：`callbackToMessage` 拿群組 chat ID 去查 `telegram_accounts`（存的是個人 ID），
   查不到就忽略。即使查到，轉出的訊息也沒帶 `Chat.Type`，會被當成私訊處理。目前只能打字回「好」。
3. **私訊的 pending 跨平台共用**：鍵是 `confirm:pending:{user_id}`。LINE 私訊留下的確認，
   會被 Telegram 私訊的「好」執行，也會被那邊任何一句一般訊息清掉。

## What (high-level)
- 每筆 pending 產生 `confirmation_id`；按鈕帶著它，取出時比對，不符就回「這個確認已經失效」、不執行
- gateway 依平台事件去重，同一則訊息重送不會再次入列
- Telegram 群組按鈕：用 `from.id` 認點擊的人，走既有 `groupGate`；確定有權限後才移除按鈕，
  避免沒權限的成員先把管理員的按鈕按掉
- 私訊 pending 改以 chat 區分，`/chat` 與 `/turn` 用同一個鍵

## Acceptance hints
- A 已確認後，點 A 的舊按鈕：不會執行 B，B 的確認仍在
- 同一則「好」的 webhook 送兩次：只入列一次
- Telegram 群組：管理員點按鈕會執行；成員點管理員的確認不執行、按鈕仍在；訪客點了沒作用
- LINE 私訊有待確認時，在 Telegram 私訊回「好」或聊別的：LINE 那筆不執行也不消失
- 打字回「好」「@Cindy 好」照常可用；`test_confirm_safety.py` 與 gateway 測試全過

## Open questions
- 打字的「好」沒有 ID，要對應哪一筆？傾向對應該對話當下最新一筆，並用訊息時間排除「確認提出之前就送出」的「好」
- LINE Quick Reply 目前送出的是純文字。要不要改用 postback（帶 ID、以 displayText 顯示「好」）？
- 去重要存在哪裡？若在 `message_queue` 加欄位或唯一索引，屬於 schema 變更，要先確認；
  各平台該用哪個 ID 當鍵、保留多久也要定
- 群組裡管理員閒聊的「好」（沒點名）目前仍會核准，是原本的設計。寫入型動作要不要改成必須點名或按按鈕？
- 對別人說「@CindyLee 好」已不會執行，但那筆 pending 仍會被清掉。要不要改成只有回覆確認才會動到 pending？

## Links
- Related spec: openspec/specs/brain/spec.md（確認詞整句比對）
- Related: brain/main.py（`_confirm_key`、`_take_pending_confirm`）、brain/agent/confirm.py（`CONFIRM_OPTIONS`）
- Related: gateway/internal/handler/telegram.go（`callbackToMessage`）、gateway/internal/handler/chats.go（`groupGate`、`hasPendingConfirm`、`enqueueMessage`）
- 測試：repo 根目錄 test_confirm_safety.py
- 前作：docs/archive/change_reply-quick-options.md、[[group-chat-participation]]
