---
slug: family-onboarding
status: in-progress
domain: identity
size: M
priority: P0
created: 2026-11-16
---

# 家人上線：陌生帳號可辨識通知＋一鍵綁定

## Why
陌生帳號通知只有 `[telegram] 8588666938: /status`，admin 無法從人類視角判斷是誰；且只有每日 21:00 摘要、
系統沒有任何綁定流程（只能手動 SQL）。更嚴重：LINE 未綁定帳號會以原始 ID 進 queue，
`assembleTurns` 的 `::uuid` 轉型失敗 → **全體 turn 停擺**。家人正式加入前必須修好。

## What (high-level)
- 陌生帳號在 gateway 攔下（LINE／Telegram 一致），upsert `stranger_knocks`（同帳號一列、累加次數）
- 首次敲門即時推播 admin：顯示名稱、大頭貼、狀態消息、username、語言、第一句；附 [新增為家人]／[綁到既有成員]／[忽略]
- 綁定後 Cindy 主動招呼；回覆確認訊息可改名
- 工具權限：terminal／wake_on_lan／cockpit 限 admin
- system prompt 注入「目前對話者」名字與角色

## Acceptance hints
- LINE 陌生人傳訊息不影響其他人的 turn
- 通知含足以辨識的人類資訊；重複敲門不重複推播
- 按鈕綁定後，該帳號下一則訊息正常對話
- member 叫 terminal 被拒、admin 正常

## Open questions

## Links
- Related spec: openspec/specs/identity/spec.md
- Related: group-chat-participation（群組訪客敲門沿用本卡流程）
