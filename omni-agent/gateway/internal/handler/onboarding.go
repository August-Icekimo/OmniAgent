package handler

// family-onboarding：陌生帳號攔截、admin 即時通知、按鈕綁定與改名。
//
// 流程：
//  1. webhook 查不到帳號 → RecordStranger upsert stranger_knocks（同帳號一列、累加次數）
//  2. 首次（或先前推播失敗）→ notifyAdminsOfKnock 以 Telegram 推給所有 admin，附按鈕
//  3. admin 點按鈕（callback_data 前綴 "kn:"）→ HandleKnockCallback 綁定／忽略
//  4. 「已新增」訊息被 admin 回覆 → HandleAdminRenameReply 改名

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"omni-agent/gateway/internal/messenger"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const knockCallbackPrefix = "kn:"

// StrangerKnock 為一次陌生帳號敲門的人類可辨識資訊。
type StrangerKnock struct {
	Platform    string // line / telegram
	ExternalID  string // LINE userId / TG chat_id（DM）或 user id（群組）
	DisplayName string
	PictureURL  string
	Profile     map[string]any // username、status_message、language…
	Text        string
	SeenInChat  string // 群組名（群組敲門時）
}

// strangerReplyText：首次敲門回給陌生人的一句話（可用環境變數覆寫）。
func strangerReplyText(platform string) string {
	env := map[string]string{"telegram": "TELEGRAM_STRANGER_REPLY", "line": "LINE_STRANGER_REPLY"}[platform]
	if v := os.Getenv(env); env != "" && v != "" {
		return v
	}
	return "你好！我是 Cindy，這個家的 AI 助理。我還不認識你，已經通知管理員了，請稍等一下 🙏"
}

func excerpt(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// knockResult：First＝首次敲門（應回陌生人一句話）；Ignored＝admin 已忽略（完全安靜）。
type knockResult struct {
	First   bool
	Ignored bool
}

// RecordStranger upsert 一筆敲門；已處置的帳號不再通知。通知在背景送出。
func RecordStranger(ctx context.Context, db *pgxpool.Pool, k StrangerKnock) knockResult {
	if k.Profile == nil {
		k.Profile = map[string]any{}
	}
	if k.PictureURL != "" {
		k.Profile["picture_url"] = k.PictureURL
	}
	profileJSON, _ := json.Marshal(k.Profile)
	msg := excerpt(k.Text, 100)
	var displayName, seenIn *string
	if k.DisplayName != "" {
		displayName = &k.DisplayName
	}
	if k.SeenInChat != "" {
		seenIn = &k.SeenInChat
	}

	var knockID uuid.UUID
	var inserted, needNotify bool
	var resolution *string
	err := db.QueryRow(ctx, `
		INSERT INTO stranger_knocks
		    (platform, external_id, first_message, last_message, display_name, profile, seen_in_chat)
		VALUES ($1, $2, $3, $3, $4, $5::jsonb, $6)
		ON CONFLICT (platform, external_id) DO UPDATE SET
		    message_count = stranger_knocks.message_count + 1,
		    last_message  = EXCLUDED.last_message,
		    last_seen_at  = NOW(),
		    display_name  = COALESCE(EXCLUDED.display_name, stranger_knocks.display_name),
		    profile       = CASE WHEN EXCLUDED.profile <> '{}'::jsonb THEN EXCLUDED.profile ELSE stranger_knocks.profile END,
		    seen_in_chat  = COALESCE(EXCLUDED.seen_in_chat, stranger_knocks.seen_in_chat)
		RETURNING id, (xmax = 0), resolution, notified_at IS NULL
	`, k.Platform, k.ExternalID, msg, displayName, string(profileJSON), seenIn).
		Scan(&knockID, &inserted, &resolution, &needNotify)
	if err != nil {
		log.Printf("onboarding: record stranger failed (%s/%s): %v", k.Platform, k.ExternalID, err)
		return knockResult{}
	}
	if resolution != nil {
		// 已處置過（ignored，或 bound 後帳號映射被手動刪除）：不再打擾 admin。
		return knockResult{Ignored: *resolution == "ignored"}
	}
	if needNotify {
		go notifyAdminsOfKnock(db, knockID)
	}
	return knockResult{First: inserted}
}

// adminTelegramChats 回傳所有 admin 的 Telegram chat_id。
func adminTelegramChats(ctx context.Context, db *pgxpool.Pool) []string {
	rows, err := db.Query(ctx,
		"SELECT ta.chat_id FROM telegram_accounts ta JOIN users u ON u.id = ta.user_id WHERE u.role = 'admin'")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

func isAdminTelegramChat(ctx context.Context, db *pgxpool.Pool, chatID string) bool {
	var ok bool
	_ = db.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM telegram_accounts ta JOIN users u ON u.id = ta.user_id
		               WHERE ta.chat_id = $1 AND u.role = 'admin')`, chatID).Scan(&ok)
	return ok
}

type knockRow struct {
	ID           uuid.UUID
	Platform     string
	ExternalID   string
	DisplayName  string
	Profile      map[string]any
	SeenInChat   string
	FirstMessage string
	Count        int
	Resolution   string
}

func loadKnock(ctx context.Context, db *pgxpool.Pool, id uuid.UUID) (*knockRow, error) {
	var r knockRow
	var profileRaw []byte
	err := db.QueryRow(ctx, `
		SELECT id, platform, external_id, COALESCE(display_name, ''), profile, COALESCE(seen_in_chat, ''),
		       COALESCE(first_message, ''), message_count, COALESCE(resolution, '')
		FROM stranger_knocks WHERE id = $1`, id).
		Scan(&r.ID, &r.Platform, &r.ExternalID, &r.DisplayName, &profileRaw, &r.SeenInChat,
			&r.FirstMessage, &r.Count, &r.Resolution)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(profileRaw, &r.Profile)
	return &r, nil
}

func platformLabel(p string) string {
	switch p {
	case "line":
		return "LINE"
	case "telegram":
		return "Telegram"
	}
	return p
}

func profileStr(p map[string]any, key string) string {
	if v, ok := p[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// formatKnock 組通知內文：讓 admin 從人類視角認出是誰。
func formatKnock(r *knockRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "🔔 陌生帳號敲門（%s）\n", platformLabel(r.Platform))
	name := r.DisplayName
	if name == "" {
		name = "（未提供名稱）"
	}
	fmt.Fprintf(&b, "名稱：%s\n", name)
	if u := profileStr(r.Profile, "username"); u != "" {
		fmt.Fprintf(&b, "帳號：@%s\n", u)
	}
	if s := profileStr(r.Profile, "status_message"); s != "" {
		fmt.Fprintf(&b, "狀態消息：%s\n", excerpt(s, 60))
	}
	if l := profileStr(r.Profile, "language"); l != "" {
		fmt.Fprintf(&b, "語言：%s\n", l)
	}
	if r.SeenInChat != "" {
		fmt.Fprintf(&b, "出現在群組：%s\n", r.SeenInChat)
	}
	if r.FirstMessage != "" {
		fmt.Fprintf(&b, "第一句：「%s」\n", excerpt(r.FirstMessage, 60))
	}
	fmt.Fprintf(&b, "ID：%s", r.ExternalID)
	return b.String()
}

func knockKey(id uuid.UUID) string { return strings.ReplaceAll(id.String(), "-", "") }

func knockMainKeyboard(id uuid.UUID) [][]messenger.TelegramButton {
	k := knockKey(id)
	return [][]messenger.TelegramButton{
		{{Text: "➕ 新增為家人", Data: knockCallbackPrefix + "new:" + k}},
		{{Text: "🔗 綁到既有成員 ▸", Data: knockCallbackPrefix + "pick:" + k}},
		{{Text: "🙈 忽略", Data: knockCallbackPrefix + "ign:" + k}},
	}
}

// notifyAdminsOfKnock 即時推播給所有 admin；至少一位成功才寫 notified_at（失敗留給每日摘要補送）。
func notifyAdminsOfKnock(db *pgxpool.Pool, knockID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := loadKnock(ctx, db, knockID)
	if err != nil {
		log.Printf("onboarding: load knock %s failed: %v", knockID, err)
		return
	}
	text := formatKnock(r)
	markup := messenger.TelegramKeyboard(knockMainKeyboard(r.ID))
	sent := false
	for _, chat := range adminTelegramChats(ctx, db) {
		if _, err := messenger.SendTelegramRich(chat, text, profileStr(r.Profile, "picture_url"), markup); err != nil {
			log.Printf("onboarding: notify admin %s failed: %v", chat, err)
			continue
		}
		sent = true
	}
	if sent {
		_, _ = db.Exec(ctx, "UPDATE stranger_knocks SET notified_at = NOW() WHERE id = $1", r.ID)
	}
}

// HandleKnockCallback 處理 admin 的 "kn:" 按鈕；非此前綴回 false（交給一般 callback 流程）。
func HandleKnockCallback(db *pgxpool.Pool, cq *telegramCallbackQuery) bool {
	if !strings.HasPrefix(cq.Data, knockCallbackPrefix) {
		return false
	}
	go messenger.AnswerTelegramCallback(cq.ID)
	if cq.Message == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	chat := fmt.Sprintf("%d", cq.Message.Chat.ID)
	msgID := cq.Message.MessageID
	if !isAdminTelegramChat(ctx, db, chat) {
		log.Printf("onboarding: knock callback from non-admin chat %s ignored", chat)
		return true
	}

	parts := strings.Split(strings.TrimPrefix(cq.Data, knockCallbackPrefix), ":")
	if len(parts) < 2 {
		return true
	}
	knockID, err := uuid.Parse(parts[1])
	if err != nil {
		return true
	}
	r, err := loadKnock(ctx, db, knockID)
	if err != nil {
		_, _ = messenger.SendTelegramRich(chat, "找不到這筆敲門紀錄了。", "", nil)
		return true
	}
	if r.Resolution != "" && parts[0] != "back" {
		_ = messenger.EditTelegramKeyboard(chat, msgID, nil)
		_, _ = messenger.SendTelegramRich(chat, "這個帳號已經處理過了（"+r.Resolution+"）。", "", nil)
		return true
	}

	switch parts[0] {
	case "new":
		knockCreateMember(ctx, db, chat, msgID, r)
	case "pick":
		knockShowMembers(ctx, db, chat, msgID, r)
	case "back":
		_ = messenger.EditTelegramKeyboard(chat, msgID, knockMainKeyboard(r.ID))
	case "to":
		if len(parts) == 3 {
			knockBindExisting(ctx, db, chat, msgID, r, parts[2])
		}
	case "ign":
		_, _ = db.Exec(ctx,
			"UPDATE stranger_knocks SET resolution = 'ignored', resolved_at = NOW() WHERE id = $1", r.ID)
		_ = messenger.EditTelegramKeyboard(chat, msgID, nil)
		_, _ = messenger.SendTelegramRich(chat, "🙈 已忽略，之後這個帳號不會再通知你。", "", nil)
	}
	return true
}

// bindAccount 寫入平台帳號映射＋knock 標 bound（同一 transaction）。
func bindAccount(ctx context.Context, db *pgxpool.Pool, r *knockRow, userID uuid.UUID, createName string) (uuid.UUID, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	if createName != "" {
		if err := tx.QueryRow(ctx,
			"INSERT INTO users (name, role, access_level) VALUES ($1, 'member', 1) RETURNING id",
			createName).Scan(&userID); err != nil {
			return uuid.Nil, err
		}
	}
	var q string
	switch r.Platform {
	case "line":
		q = "INSERT INTO line_accounts (line_id, user_id) VALUES ($1, $2)"
	case "telegram":
		q = "INSERT INTO telegram_accounts (chat_id, user_id) VALUES ($1, $2)"
	default:
		return uuid.Nil, fmt.Errorf("unsupported platform %s", r.Platform)
	}
	if _, err := tx.Exec(ctx, q, r.ExternalID, userID); err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE stranger_knocks SET resolution = 'bound', resolved_user_id = $2, resolved_at = NOW()
		WHERE id = $1`, r.ID, userID); err != nil {
		return uuid.Nil, err
	}
	return userID, tx.Commit(ctx)
}

func knockCreateMember(ctx context.Context, db *pgxpool.Pool, chat string, msgID int, r *knockRow) {
	name := r.DisplayName
	if name == "" {
		name = "新成員"
	}
	userID, err := bindAccount(ctx, db, r, uuid.Nil, name)
	if err != nil {
		log.Printf("onboarding: create member failed: %v", err)
		_, _ = messenger.SendTelegramRich(chat, "新增失敗："+err.Error(), "", nil)
		return
	}
	_ = messenger.EditTelegramKeyboard(chat, msgID, nil)
	confirmID, _ := messenger.SendTelegramRich(chat, fmt.Sprintf(
		"✅ 已新增「%s」為家人（%s）。\n要改稱呼的話，直接回覆這則訊息輸入新名字。", name, platformLabel(r.Platform)), "", nil)
	if confirmID != 0 {
		val, _ := json.Marshal(map[string]string{"user_id": userID.String()})
		_, _ = db.Exec(ctx, `
			INSERT INTO home_context (key, value) VALUES ($1, $2::jsonb)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`,
			renameKey(chat, confirmID), string(val))
	}
	welcome := fmt.Sprintf("嗨 %s！我是 Cindy 🌸 管理員已經把你加進來了，之後有什麼事都可以直接跟我說。", name)
	if err := messenger.SendReply(db, r.Platform, userID.String(), welcome); err != nil {
		log.Printf("onboarding: welcome to new member failed: %v", err)
	}
}

func knockShowMembers(ctx context.Context, db *pgxpool.Pool, chat string, msgID int, r *knockRow) {
	rows, err := db.Query(ctx, "SELECT id, name FROM users WHERE role IN ('admin', 'member') ORDER BY name")
	if err != nil {
		return
	}
	defer rows.Close()
	k := knockKey(r.ID)
	var kb [][]messenger.TelegramButton
	for rows.Next() {
		var id uuid.UUID
		var name string
		if rows.Scan(&id, &name) != nil {
			continue
		}
		short := strings.ReplaceAll(id.String(), "-", "")[:8]
		kb = append(kb, []messenger.TelegramButton{{Text: name, Data: knockCallbackPrefix + "to:" + k + ":" + short}})
	}
	kb = append(kb, []messenger.TelegramButton{{Text: "↩ 返回", Data: knockCallbackPrefix + "back:" + k}})
	_ = messenger.EditTelegramKeyboard(chat, msgID, kb)
}

func knockBindExisting(ctx context.Context, db *pgxpool.Pool, chat string, msgID int, r *knockRow, short string) {
	// callback_data 64 bytes 放不下兩個完整 UUID：成員以 UUID 前 8 碼識別，須唯一。
	var userID uuid.UUID
	var name string
	var n int
	if err := db.QueryRow(ctx, `
		SELECT (array_agg(id))[1], (array_agg(name))[1], count(*) FROM users
		WHERE replace(id::text, '-', '') LIKE $1 || '%'`, short).Scan(&userID, &name, &n); err != nil || n != 1 {
		_, _ = messenger.SendTelegramRich(chat, "找不到（或無法唯一辨識）這位成員。", "", nil)
		return
	}
	if _, err := bindAccount(ctx, db, r, userID, ""); err != nil {
		log.Printf("onboarding: bind existing failed: %v", err)
		_, _ = messenger.SendTelegramRich(chat, "綁定失敗："+err.Error(), "", nil)
		return
	}
	_ = messenger.EditTelegramKeyboard(chat, msgID, nil)
	_, _ = messenger.SendTelegramRich(chat, fmt.Sprintf("✅ 已把這個 %s 帳號綁到「%s」。", platformLabel(r.Platform), name), "", nil)
	welcome := fmt.Sprintf("嗨 %s！這個 %s 帳號也連上了 😊 之後在這裡找我也可以。", name, platformLabel(r.Platform))
	if err := messenger.SendReply(db, r.Platform, userID.String(), welcome); err != nil {
		log.Printf("onboarding: welcome to bound account failed: %v", err)
	}
}

func renameKey(chat string, msgID int) string {
	return fmt.Sprintf("onboard:rename:%s:%d", chat, msgID)
}

// HandleAdminRenameReply：admin 回覆「已新增」訊息 → 改該成員名稱。回 true 表示已處理。
func HandleAdminRenameReply(ctx context.Context, db *pgxpool.Pool, chat string, replyToMsgID int, text string) bool {
	if replyToMsgID == 0 {
		return false
	}
	var raw []byte
	if err := db.QueryRow(ctx, "SELECT value FROM home_context WHERE key = $1",
		renameKey(chat, replyToMsgID)).Scan(&raw); err != nil {
		return false
	}
	var v struct {
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(raw, &v)
	name := strings.TrimSpace(text)
	if name == "" || utf8.RuneCountInString(name) > 30 {
		_, _ = messenger.SendTelegramRich(chat, "名字請給 1–30 個字。", "", nil)
		return true
	}
	if _, err := db.Exec(ctx, "UPDATE users SET name = $2, updated_at = NOW() WHERE id = $1", v.UserID, name); err != nil {
		_, _ = messenger.SendTelegramRich(chat, "改名失敗："+err.Error(), "", nil)
		return true
	}
	_, _ = messenger.SendTelegramRich(chat, fmt.Sprintf("好，之後叫「%s」。", name), "", nil)
	return true
}
