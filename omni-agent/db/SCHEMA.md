# The Hippocampus — 資料庫結構 (Database Schema)

本文件詳述 **OmniAgent** 所使用的 PostgreSQL 資料庫結構。所有時區均預設為 `Asia/Taipei`。

## 0. 全域設定與擴充 (Extensions)

- **Extensions**: `vector` (pgvector 0.8.2) — 提供語意向量儲存與檢索。
- **唯一資料源**: 專案中所有的持久化狀態均存儲於此，實現「單一事實來源」(Single Source of Truth)。

---

## 1. 核心實體關係圖 (ER Diagram)

```mermaid
erDiagram
    users ||--o{ line_accounts : "1:1 mapping"
    users ||--o{ telegram_accounts : "1:1 mapping"
    users ||--o{ conversations : "has many"
    users ||--o{ memory_embeddings : "owns"
    
    message_queue }o--|| users : "referenced in payload"
    stranger_knocks ||--o| users : "converts to"
```

---

## 2. 身分與用戶 (Identity & Users)

### `users` — 用戶核心表
儲存家庭成員與管理員的核心資料。

| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `id` | uuid | `gen_random_uuid()` | 主鍵 |
| `name` | text | | 用戶名稱 |
| `role` | text | `'member'` | `admin` 或 `member` |
| `preferences` | jsonb | `'{}'` | 個人化偏好設定 |
| `access_level` | integer | `1` | 權限層級 |
| `created_at` | timestamptz | `now()` | 建立時間 |
| `updated_at` | timestamptz | `now()` | 更新時間 |

### `line_accounts` — LINE 帳號映射
| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `line_id` | text | | LINE 內部 ID (主鍵) |
| `user_id` | uuid | | 關聯至 `users.id` (外鍵, CASCADE) |
| `created_at` | timestamptz | `now()` | 建立時間 |

### `telegram_accounts` — Telegram 帳號映射
| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `chat_id` | text | | Telegram Chat ID (主鍵) |
| `user_id` | uuid | | 關聯至 `users.id` (外鍵, CASCADE) |
| `created_at` | timestamptz | `now()` | 建立時間 |

---

## 3. 對話與通訊 (Messaging & Conversations)

### `chats` — 對話空間（014 新增）
DM＝單人 chat、群組＝多人 chat。turn 序列化、投遞目標、群組記憶隔離皆以此為單位。

| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `id` | uuid | `gen_random_uuid()` | 主鍵 |
| `platform` | text | | `line` / `telegram` |
| `external_id` | text | | LINE userId／groupId／roomId；Telegram chat.id（投遞目標） |
| `kind` | text | | `dm` / `group` |
| `title` | text | | 群組名 |
| `settings` | jsonb | `'{}'` | 群組：`{"enabled": true}` 經 admin 核准才回應；未啟用＝完全安靜、不記脈絡 |
| `created_at` / `updated_at` | timestamptz | `now()` | |

UNIQUE `(platform, external_id)`。

### `chat_members` — 群組成員（014）
`(chat_id, user_id)` 主鍵、`last_seen_at`；只記已綁定的家人（訪客不入表）。

### `chat_messages` — 群組旁聽脈絡（014）
已啟用群組中**沒點名 Cindy** 的訊息；只供同一群組的 prompt 使用，保留 7 天（brain workspace cleanup 迴圈清理）。

| 欄位 | 類型 | 說明 |
| :--- | :--- | :--- |
| `id` | bigserial | 主鍵 |
| `chat_id` | uuid | 所屬群組（CASCADE） |
| `sender_user_id` | uuid | 發話者；NULL＝訪客 |
| `sender_name` | text | 顯示用名字 |
| `text` | text | 內容（≤500 字；非文字為 `[圖片]` 等佔位） |
| `created_at` | timestamptz | |

索引：`chat_messages_chat_created (chat_id, created_at DESC)`。

### `conversations` — 對話歷史
| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `id` | uuid | `gen_random_uuid()` | 主鍵 |
| `user_id` | uuid | | 關聯至 `users.id` |
| `platform` | text | | `line`, `telegram`, `bluebubbles` 等 |
| `messages` | jsonb[] | `'{}'` | 包含對話內容、角色與 timestamp 的陣列 |
| `chat_id` | uuid | | （014）所屬 chat；私訊歷史讀 `chat_id IS NULL` 或 dm，群組只讀該 chat |
| `created_at` | timestamptz | `now()` | 建立時間 |
| `updated_at` | timestamptz | `now()` | 更新時間 |

### `message_queue` — 訊息處理佇列
使用 `SKIP LOCKED` 實現輕量級的 Task Queue。

| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `id` | uuid | `gen_random_uuid()` | 主鍵 |
| `payload` | jsonb | | 訊息本體 (StandardMessage) |
| `priority` | integer | `5` | 優先順序 (數字愈大愈優先) |
| `status` | text | `'pending'` | `pending`/`processing`/`done`/`failed` |
| `stress_level` | text | | 寫入時的系統壓力等級 |
| `created_at` | timestamptz | `now()` | 寫入時間 |
| `locked_at` | timestamptz | | 被大腦取走處理的時間 |
| `user_id` | uuid | | （009）從 payload 反正規化，供 per-user turn 收斂查詢/鎖定 |
| `turn_id` | uuid | | （009）所屬 `turns.id`；被收斂進某個 turn 後填入 |
| `chat_id` | uuid | | （014）所屬 chat，gateway 入列時直接寫入；turn 以此組裝。NULL 的 pending 訊息會被標 failed |

**關鍵索引**: 
- `message_queue_pending`: `(priority DESC, created_at)` WHERE status = 'pending'
- `message_queue_user_pending`: `(user_id, created_at)` WHERE status = 'pending'（debounce 認領）

### `turns` — 對話回合（turn 組裝與原子性，009 新增）
把同一人短時間內的多則訊息（burst）收斂成一個 **turn** 再叫 brain，turn 為**原子單位**直到 commit point。debounce 計時、per-user 序列化、解耦交付與 cancel-on-withdrawal 皆以本表為單一事實來源（gateway 多 worker，用 DB 驅動避免 in-memory timer race）。

| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `id` | uuid | `gen_random_uuid()` | 主鍵 |
| `user_id` | uuid | | turn 發起者（014 起可為 NULL＝群組訪客） |
| `chat_id` | uuid | | （014）所屬 chat；投遞目標為 `chats.external_id` |
| `platform` | text | | `line` / `telegram` |
| `status` | text | `'assembling'` | `assembling`/`processing`/`done`/`delivered`/`cancelled`/`failed`/`undeliverable`（active = 前兩者；`undeliverable` = 投遞耗盡的 dead-letter，保留 result，010 新增） |
| `silence_deadline` | timestamptz | | reset-on-each silence timer（每來一則 bump，~4s） |
| `hard_deadline` | timestamptz | | 首訊息 + ceiling（~30s）封頂，防慢打字者餓死 |
| `commit_passed` | boolean | `false` | 原子性 commit point：true 後新輸入開新 turn |
| `cancel_requested` | boolean | `false` | withdrawal/supersede 訊號（brain 輪詢，所有路徑中斷） |
| `result` | text | | 解耦交付：brain 寫回覆全文（含 footer），forwarder 投遞 |
| `delivery_attempts` | int | `0` | （010）投遞已嘗試次數；達 5 仍失敗 → `undeliverable` |
| `next_delivery_at` | timestamptz | | （010）投遞退避閘門：NULL=立即可投，未來時間=等到期才重試（指數 base 5s、上限 300s） |
| `options` | jsonb | | （012）回覆附的可點選選項 `[{label, text}]`；LINE→Quick Reply、Telegram→Inline Keyboard；NULL=無按鈕 |
| `created_at` | timestamptz | `now()` | 建立時間 |
| `updated_at` | timestamptz | `now()` | 狀態變更時間 |

**索引**:
- `turns_one_active_per_chat`: UNIQUE `(chat_id)` WHERE status IN ('assembling','processing')（014 起 per-chat 序列化，取代 per-user）
- `turns_due`: `(silence_deadline)` WHERE status = 'assembling'（到期掃描）
- `turns_deliverable`: `(next_delivery_at NULLS FIRST, updated_at)` WHERE status = 'done'（投遞掃描，010 加退避閘門）
- `turns_undeliverable`: `(updated_at)` WHERE status = 'undeliverable'（010；dead-letter / admin 摘要掃描）

### `stranger_knocks` — 陌生人訊息紀錄
紀錄尚未綁定 `users` 的外部聯繫。

| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `id` | uuid | `gen_random_uuid()` | 主鍵 |
| `platform` | text | | 來源平台 |
| `external_id` | text | | 外部平台 ID |
| `first_message` | text | | 第一條訊息內容 |
| `notified_at` | timestamptz | | 管理員收到通知的時間（即時推播成功即寫；NULL 者由每日摘要補送） |
| `created_at` | timestamptz | `now()` | 發生時間 |
| `display_name` | text | | （013）平台顯示名稱（LINE displayName／TG first+last name） |
| `profile` | jsonb | `'{}'` | （013）人類可辨識資訊：`username`、`picture_url`、`status_message`、`language` 等 |
| `seen_in_chat` | text | | （013）在群組中敲門時的群組名 |
| `message_count` | int | `1` | （013）累計敲門次數（同帳號 upsert 累加） |
| `last_message` | text | | （013）最近一則訊息 |
| `last_seen_at` | timestamptz | `now()` | （013）最近一次敲門 |
| `resolution` | text | | （013）admin 處置：NULL＝待處理、`bound`、`ignored`（ignored 後完全安靜） |
| `resolved_user_id` | uuid | | （013）綁定到的 `users.id` |
| `resolved_at` | timestamptz | | （013）處置時間 |

**索引**: `stranger_knocks_platform_external` UNIQUE `(platform, external_id)`（013，同帳號一列）。

### `line_pending_replies` — LINE 慢回應 postback 快取
LLM 超過門檻未回覆時，gateway 送出「取得答案」按鈕並在此建立 `pending` 列；brain 回覆先快取（`ready`），待使用者點按 postback 以新 reply token 免費投遞（`delivered`）。失敗為 `error`。清理：`pending` 留 24h、其餘留 1h，由 forwarder 心跳順手刪除。

| 欄位 | 類型 | 預設值 | 說明 |
| :--- | :--- | :--- | :--- |
| `rid` | uuid | `gen_random_uuid()` | 主鍵，postback data 攜帶的取件碼 |
| `line_id` | text | | LINE 使用者 ID（U 開頭） |
| `state` | text | `'pending'` | `pending` / `ready` / `delivered` / `error` |
| `payload` | text | | `ready` 時的回覆全文（含 footer） |
| `quote_token` | text | | 原訊息的 quoteToken，取件投遞時掛引用框（008 新增） |
| `options` | jsonb | | `ready` 時的回覆選項（同 `turns.options`），取件投遞時一起帶出（012 新增） |
| `created_at` | timestamptz | `now()` | 建立時間 |
| `updated_at` | timestamptz | `now()` | 狀態變更時間 |

索引：`idx_lpr_line_id_state (line_id, state)`。

---

## 4. 記憶與環境 (Memory & Context)

### `memory_embeddings` — 長期向量記憶 (RAG)
| 欄位 | 類型 | 說明 |
| :--- | :--- | :--- |
| `id` | uuid | 主鍵 |
| `user_id` | uuid | 關聯之用戶 ID |
| `chat_id` | uuid | （014）群組記憶所屬群組；NULL＝個人記憶（私訊）。召回時兩者互不混用 |
| `content` | text | 記憶文本內容 |
| `embedding` | vector(768) | **關鍵**: 768 維向量 (用於 Gemini/Local Embedding) |
| `metadata` | jsonb | 包含來源、類別等詮釋資料 |
| `created_at` | timestamptz | 建立時間 |

**索引**:
- `memory_embeddings_hnsw`: HNSW 索引，使用 `vector_cosine_ops` 進行語意搜尋。

### `home_context` — 家庭環境狀態
| 欄位 | 類型 | 說明 |
| :--- | :--- | :--- |
| `key` | text | 狀態鍵名 (主鍵) |
| `value` | jsonb | 狀態數值 |
| `active` | boolean | 是否有效 |
| `updated_at` | timestamptz | 最後更新時間 |

---

## 5. 系統監控 (Monitoring)

### `stress_logs` — 小腦袋壓力日誌
| 欄位 | 類型 | 說明 |
| :--- | :--- | :--- |
| `id` | uuid | 主鍵 |
| `level` | text | 壓力等級 (Calm/Busy/Overload/Critical) |
| `metrics` | jsonb | 當時的 Queue 深度、回應延遲等指標 |
| `action_taken` | text | 系統採取的應對動作 |
| `mood` | text | 供靈魂模組注入用的情緒代碼 |
| `created_at` | timestamptz | 紀錄時間 |

### `llm_usage` — LLM 呼叫用量帳（011 新增）
每次 `Router.chat` 的 provider 嘗試寫一筆（best-effort）；SIWC 拿不到 ChatGPT Plus 剩餘額度，以此估算各 provider 用量。
| 欄位 | 類型 | 說明 |
| :--- | :--- | :--- |
| `id` | bigserial | 主鍵 |
| `created_at` | timestamptz | 嘗試完成時間 |
| `provider` | text | chatgpt／gemini／claude／local |
| `model` | text | 實際模型 id |
| `caller` | text | 呼叫端標記（agent、image_ocr、pdf_summary…；未帶為 `unknown`） |
| `ok` | boolean | 是否成功；失敗嘗試 token 欄位為 NULL |
| `error_type` | text | 失敗時的例外類別名 |
| `fallback` | boolean | 是否為前一 provider 實際失敗後的嘗試 |
| `latency_ms` | int | 單次嘗試耗時 |
| `input_tokens` | int | 輸入 token |
| `output_tokens` | int | 計費輸出 token（含 reasoning／thinking；Gemini 為 candidates + thoughts） |
| `reasoning_tokens` | int | 其中的思考 token |
| `cache_read_tokens` | int | 命中快取的輸入 token |

**索引**: `llm_usage_created_at (created_at)`。
