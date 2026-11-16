package handler

// family-onboarding：admin 的 Telegram `/members` 帳號關係管理。
//
// callback_data 前綴 "mb:"（≤64 bytes）：成員以 UUID 去 dash 前 8 碼識別（須唯一），
// 平台縮寫 l=LINE、t=Telegram。所有操作只限 admin chat；不能對自己做刪除／降級／解除目前這個 Telegram。
//
//	mb:list                    成員列表
//	mb:u:<u8>                  成員詳情
//	mb:rn:<u8>                 改名（下一則文字訊息即新名字，/cancel 取消）
//	mb:ro:<u8>                 切換 admin／member
//	mb:ul:<u8>:<p>:<ext>       解除帳號 → 確認 mb:ulok:...
//	mb:del:<u8>                刪除成員 → 確認 mb:delok:<u8>

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"omni-agent/gateway/internal/messenger"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const memberCallbackPrefix = "mb:"

type memberRow struct {
	ID   uuid.UUID
	Name string
	Role string
}

type accountRow struct {
	Platform   string // line / telegram
	ExternalID string
	Label      string // 平台顯示名稱 / @username（取自 stranger_knocks）
}

func shortID(id uuid.UUID) string { return strings.ReplaceAll(id.String(), "-", "")[:8] }

func platformCode(p string) string {
	if p == "line" {
		return "l"
	}
	return "t"
}

func platformFromCode(c string) string {
	if c == "l" {
		return "line"
	}
	return "telegram"
}

func roleLabel(r string) string {
	switch r {
	case "admin":
		return "管理員"
	case "member":
		return "家人"
	}
	return r
}

func resolveMember(ctx context.Context, db *pgxpool.Pool, short string) (*memberRow, error) {
	var m memberRow
	var n int
	err := db.QueryRow(ctx, `
		SELECT (array_agg(id))[1], (array_agg(name))[1], (array_agg(role))[1], count(*) FROM users
		WHERE replace(id::text, '-', '') LIKE $1 || '%'`, short).Scan(&m.ID, &m.Name, &m.Role, &n)
	if err != nil || n != 1 {
		return nil, fmt.Errorf("找不到（或無法唯一辨識）這位成員")
	}
	return &m, nil
}

func memberAccounts(ctx context.Context, db *pgxpool.Pool, userID uuid.UUID) []accountRow {
	rows, err := db.Query(ctx, `
		SELECT a.platform, a.ext,
		       COALESCE(NULLIF(sk.display_name, ''), '') ||
		       COALESCE(' @' || NULLIF(sk.profile->>'username', ''), '')
		FROM (
		    SELECT 'line' AS platform, line_id AS ext FROM line_accounts WHERE user_id = $1
		    UNION ALL
		    SELECT 'telegram', chat_id FROM telegram_accounts WHERE user_id = $1
		) a
		LEFT JOIN stranger_knocks sk ON sk.platform = a.platform AND sk.external_id = a.ext
		ORDER BY a.platform, a.ext`, userID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []accountRow
	for rows.Next() {
		var a accountRow
		if rows.Scan(&a.Platform, &a.ExternalID, &a.Label) == nil {
			out = append(out, a)
		}
	}
	return out
}

// adminSelf 回傳此 admin chat 對應的 users.id。
func adminSelf(ctx context.Context, db *pgxpool.Pool, chat string) uuid.UUID {
	var id uuid.UUID
	_ = db.QueryRow(ctx, "SELECT user_id FROM telegram_accounts WHERE chat_id = $1", chat).Scan(&id)
	return id
}

func membersListView(ctx context.Context, db *pgxpool.Pool) (string, [][]messenger.TelegramButton) {
	rows, err := db.Query(ctx, `
		SELECT u.id, u.name, u.role,
		       (SELECT count(*) FROM line_accounts WHERE user_id = u.id),
		       (SELECT count(*) FROM telegram_accounts WHERE user_id = u.id)
		FROM users u WHERE u.role IN ('admin', 'member') ORDER BY u.role, u.name`)
	if err != nil {
		return "讀取成員失敗：" + err.Error(), nil
	}
	defer rows.Close()
	var b strings.Builder
	b.WriteString("👥 成員與帳號\n")
	var kb [][]messenger.TelegramButton
	for rows.Next() {
		var id uuid.UUID
		var name, role string
		var nl, nt int
		if rows.Scan(&id, &name, &role, &nl, &nt) != nil {
			continue
		}
		fmt.Fprintf(&b, "\n• %s（%s）LINE×%d　Telegram×%d", name, roleLabel(role), nl, nt)
		kb = append(kb, []messenger.TelegramButton{{Text: "👤 " + name, Data: memberCallbackPrefix + "u:" + shortID(id)}})
	}
	b.WriteString("\n\n點成員看詳情與管理。")
	return b.String(), kb
}

func memberDetailView(ctx context.Context, db *pgxpool.Pool, m *memberRow, self uuid.UUID) (string, [][]messenger.TelegramButton) {
	s := shortID(m.ID)
	var b strings.Builder
	fmt.Fprintf(&b, "👤 %s（%s）\n", m.Name, roleLabel(m.Role))
	accts := memberAccounts(ctx, db, m.ID)
	if len(accts) == 0 {
		b.WriteString("\n（沒有綁定任何帳號）")
	}
	var kb [][]messenger.TelegramButton
	for _, a := range accts {
		label := a.Label
		if strings.TrimSpace(label) == "" {
			label = "—"
		}
		fmt.Fprintf(&b, "\n%s：%s（%s）", platformLabel(a.Platform), strings.TrimSpace(label), a.ExternalID)
		data := memberCallbackPrefix + "ul:" + s + ":" + platformCode(a.Platform) + ":" + a.ExternalID
		if len(data) <= 64 {
			kb = append(kb, []messenger.TelegramButton{{
				Text: fmt.Sprintf("🔓 解除 %s %s", platformLabel(a.Platform), excerpt(a.ExternalID, 8)), Data: data}})
		}
	}
	kb = append(kb, []messenger.TelegramButton{{Text: "✏️ 改名", Data: memberCallbackPrefix + "rn:" + s}})
	if m.ID != self {
		roleBtn := "⭐ 設為管理員"
		if m.Role == "admin" {
			roleBtn = "取消管理員"
		}
		kb = append(kb, []messenger.TelegramButton{
			{Text: roleBtn, Data: memberCallbackPrefix + "ro:" + s},
			{Text: "🗑 刪除成員", Data: memberCallbackPrefix + "del:" + s},
		})
	}
	kb = append(kb, []messenger.TelegramButton{{Text: "↩ 成員列表", Data: memberCallbackPrefix + "list"}})
	return b.String(), kb
}

// HandleMembersCommand：admin 送 `/members` → 送出成員列表。
func HandleMembersCommand(ctx context.Context, db *pgxpool.Pool, chat string) {
	text, kb := membersListView(ctx, db)
	_, _ = messenger.SendTelegramRich(chat, text, "", messenger.TelegramKeyboard(kb))
}

func awaitKey(chat string) string { return "admin:await:" + chat }

// HandleAdminAwaitedInput：admin 按過 [改名] 後的下一則文字訊息即新名字。回 true 表示已處理。
func HandleAdminAwaitedInput(ctx context.Context, db *pgxpool.Pool, chat, text string) bool {
	var raw []byte
	if err := db.QueryRow(ctx, "SELECT value FROM home_context WHERE key = $1", awaitKey(chat)).Scan(&raw); err != nil {
		return false
	}
	_, _ = db.Exec(ctx, "DELETE FROM home_context WHERE key = $1", awaitKey(chat))
	var v struct {
		Action string `json:"action"`
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(raw, &v)
	text = strings.TrimSpace(text)
	if text == "/cancel" {
		_, _ = messenger.SendTelegramRich(chat, "好，取消改名。", "", nil)
		return true
	}
	if strings.HasPrefix(text, "/") {
		return false // 其他指令：放棄等待，照一般流程處理
	}
	if v.Action != "rename" {
		return false
	}
	if text == "" || utf8.RuneCountInString(text) > 30 {
		_, _ = messenger.SendTelegramRich(chat, "名字請給 1–30 個字，再按一次 [✏️ 改名]。", "", nil)
		return true
	}
	if _, err := db.Exec(ctx, "UPDATE users SET name = $2, updated_at = NOW() WHERE id = $1", v.UserID, text); err != nil {
		_, _ = messenger.SendTelegramRich(chat, "改名失敗："+err.Error(), "", nil)
		return true
	}
	_, _ = messenger.SendTelegramRich(chat, fmt.Sprintf("好，之後叫「%s」。（/members 查看）", text), "", nil)
	return true
}

// HandleMemberCallback 處理 "mb:" 按鈕；非此前綴回 false。
func HandleMemberCallback(db *pgxpool.Pool, cq *telegramCallbackQuery) bool {
	if !strings.HasPrefix(cq.Data, memberCallbackPrefix) {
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
		log.Printf("members: callback from non-admin chat %s ignored", chat)
		return true
	}
	self := adminSelf(ctx, db, chat)
	parts := strings.SplitN(strings.TrimPrefix(cq.Data, memberCallbackPrefix), ":", 4)
	show := func(text string, kb [][]messenger.TelegramButton) {
		if err := messenger.EditTelegramText(chat, msgID, text, kb); err != nil {
			log.Printf("members: edit view failed: %v", err)
		}
	}
	if parts[0] == "list" {
		show(membersListView(ctx, db))
		return true
	}
	if len(parts) < 2 {
		return true
	}
	m, err := resolveMember(ctx, db, parts[1])
	if err != nil {
		show(err.Error(), [][]messenger.TelegramButton{{{Text: "↩ 成員列表", Data: memberCallbackPrefix + "list"}}})
		return true
	}
	back := []messenger.TelegramButton{{Text: "↩ 返回", Data: memberCallbackPrefix + "u:" + shortID(m.ID)}}

	switch parts[0] {
	case "u":
		show(memberDetailView(ctx, db, m, self))

	case "rn":
		val, _ := json.Marshal(map[string]string{"action": "rename", "user_id": m.ID.String()})
		_, _ = db.Exec(ctx, `
			INSERT INTO home_context (key, value) VALUES ($1, $2::jsonb)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, awaitKey(chat), string(val))
		_, _ = messenger.SendTelegramRich(chat, fmt.Sprintf("要把「%s」改叫什麼？直接打字送出（/cancel 取消）。", m.Name), "", nil)

	case "ro":
		if m.ID == self {
			return true
		}
		newRole, level := "admin", 10
		if m.Role == "admin" {
			newRole, level = "member", 1
		}
		_, _ = db.Exec(ctx, "UPDATE users SET role = $2, access_level = $3, updated_at = NOW() WHERE id = $1", m.ID, newRole, level)
		m.Role = newRole
		show(memberDetailView(ctx, db, m, self))

	case "ul", "ulok":
		if len(parts) < 4 {
			return true
		}
		platform, ext := platformFromCode(parts[2]), parts[3]
		if platform == "telegram" && ext == chat {
			show("不能解除你目前正在用的這個 Telegram 帳號（會把自己鎖在外面）。", [][]messenger.TelegramButton{back})
			return true
		}
		if parts[0] == "ul" {
			show(fmt.Sprintf("確定要把 %s 帳號 %s 從「%s」解除嗎？\n解除後這個帳號再傳訊息，會回到陌生人流程重新通知你。",
				platformLabel(platform), ext, m.Name),
				[][]messenger.TelegramButton{{
					{Text: "🔓 確定解除", Data: memberCallbackPrefix + "ulok:" + parts[1] + ":" + parts[2] + ":" + ext},
					back[0],
				}})
			return true
		}
		if err := unlinkAccount(ctx, db, m.ID, platform, ext); err != nil {
			show("解除失敗："+err.Error(), [][]messenger.TelegramButton{back})
			return true
		}
		show(memberDetailView(ctx, db, m, self))

	case "del", "delok":
		if m.ID == self {
			return true
		}
		if parts[0] == "del" {
			show(fmt.Sprintf("確定要刪除「%s」嗎？\n會一併刪除對方的帳號綁定、對話紀錄與記憶，無法復原。", m.Name),
				[][]messenger.TelegramButton{{
					{Text: "🗑 確定刪除", Data: memberCallbackPrefix + "delok:" + parts[1]},
					back[0],
				}})
			return true
		}
		if err := deleteMember(ctx, db, m.ID); err != nil {
			show("刪除失敗："+err.Error(), [][]messenger.TelegramButton{back})
			return true
		}
		text, kb := membersListView(ctx, db)
		show(fmt.Sprintf("🗑 已刪除「%s」。\n\n%s", m.Name, text), kb)
	}
	return true
}

// reopenKnock：帳號被解除／成員被刪除後，讓該帳號下次敲門重新通知 admin。
const reopenKnockSQL = `
	UPDATE stranger_knocks SET resolution = NULL, resolved_user_id = NULL, resolved_at = NULL, notified_at = NULL`

func unlinkAccount(ctx context.Context, db *pgxpool.Pool, userID uuid.UUID, platform, ext string) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	q := "DELETE FROM line_accounts WHERE user_id = $1 AND line_id = $2"
	if platform == "telegram" {
		q = "DELETE FROM telegram_accounts WHERE user_id = $1 AND chat_id = $2"
	}
	if _, err := tx.Exec(ctx, q, userID, ext); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, reopenKnockSQL+" WHERE platform = $1 AND external_id = $2", platform, ext); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func deleteMember(ctx context.Context, db *pgxpool.Pool, userID uuid.UUID) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	uid := userID.String()
	stmts := []string{
		reopenKnockSQL + " WHERE resolved_user_id = $1",
		"DELETE FROM conversations WHERE user_id = $1",
		"DELETE FROM file_workspace_log WHERE user_id = $1",
		"DELETE FROM memory_embeddings WHERE user_id = $1",
		"DELETE FROM message_queue WHERE user_id = $1 OR payload->>'user_id' = $1::text",
		"DELETE FROM turns WHERE user_id = $1",
		"DELETE FROM home_context WHERE key IN ('memory_index:' || $1::text, 'confirm:pending:' || $1::text)",
		"DELETE FROM users WHERE id = $1", // line/telegram_accounts、voice_transcripts 為 CASCADE
	}
	for _, s := range stmts {
		if _, err := tx.Exec(ctx, s, uid); err != nil {
			return fmt.Errorf("%w（%s）", err, strings.Fields(s)[2])
		}
	}
	return tx.Commit(ctx)
}
