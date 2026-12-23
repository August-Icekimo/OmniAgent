---
slug: telegram-markdown-rendering
status: done
domain: gateway
size: S
priority: P2
created: 2026-12-24
---

# Telegram 回覆正確顯示粗體、連結與程式碼，不再露出 Markdown 符號

## Why
gateway 送 Telegram 時沒有設定 `parse_mode`，一律是純文字；模型回覆裡的 `**粗體**`、`[標題](網址)`、
程式碼區塊會把符號直接露給家人看。Telegram bot 用 `parse_mode` 不需要 Premium（2026-12-24 查官方文件）。

## What (high-level)
- 投遞 Telegram 前，把模型輸出的 Markdown 轉成 Telegram 支援的 HTML 標籤，以 `parse_mode=HTML` 送出
- `sendMessage` 沒有標題、清單、表格：標題轉粗體、清單轉「•」、表格另訂降級方式
- 格式解析失敗時，同一段改用純文字重送，訊息不能因為格式而消失
- 只改 Telegram；LINE 維持現狀

## Acceptance hints
- 粗體、斜體、連結、行內程式碼、程式碼區塊在 Telegram 正確顯示，看不到 Markdown 符號
- 內文有 `<`、`>`、`&`、`a_b_c`、`2*3*4`、網址含底線時，內容完整、沒有誤加格式
- 沒閉合的 `**` 或 ``` 照樣送達
- 長回覆切段後每一段格式都完整，不會把標籤切成兩半；按鈕仍只在最後一段
- 模擬 Telegram 回 400（格式錯誤）：退回純文字，且只送達一次
- 頁尾、檢視連結、「🔗 原始影片」顯示正常；LINE 輸出與修改前一致

## 結果（2026-12-24，admin 指示直接實作，未走 sprint／propose）
- 自己寫轉換，沒有新增套件：`gateway/internal/messenger/telegram_format.go`
- 先依行切段再轉換；跨段的程式碼區塊各段自行開合
- 含表格的回覆改走 `sendRichMessage`（真正的表格）；被拒或超過上限時退回每列一行、以「｜」分欄
- 不用它的 markdown 欄位：可夾帶 HTML 按鈕、外部媒體與公式，模型輸出一律先跳脫再組 HTML
- brain 原本會刪掉所有程式碼區塊，改成只有跑過 terminal 的那一輪才刪（`4096aec`）
- 轉換有掃描量上限，符號大量堆疊時改送純文字
- 驗證：231 則過去回覆本機比對內容無遺漏；17 個樣本通過 Telegram 解析器
- 2026-12-24 admin 以 iPhone 實機驗收通過：粗體、清單、程式碼區塊、表格；舊版 Telegram app 的顯示未確認

## Links
- Related spec: openspec/specs/gateway/spec.md
- Related: gateway/internal/messenger/messenger.go（`buildTelegramPayloads`、`sendTelegramMessage`、`chunkTextUTF16`）
- 官方文件：https://core.telegram.org/bots/api#formatting-options
