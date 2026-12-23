package handler

// group-chat-participation：對話空間（chat）解析。
//
// DM＝單人 chat；群組＝多人 chat。群組需 admin 啟用（chats.settings.enabled）才會回應；
// 啟用後沒點名 Cindy 的訊息只記 chat_messages（旁聽脈絡），點名才入 queue。
// 群組內未綁定的發話者以訪客（guest）身分回應，並記 knock 通知 admin。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"omni-agent/gateway/internal/messenger"
	"omni-agent/gateway/internal/model"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

const groupCallbackPrefix = "gc:"

// chatCtx 是一則訊息所屬對話空間與發話者。
type chatCtx struct {
	ChatID       uuid.UUID
	Kind         string // dm / group
	Title        string
	SenderUserID uuid.UUID // uuid.Nil = 訪客
	SenderName   string
	SenderRole   string // admin / member / guest
	ConfirmOnly  bool   // 群組：只因 pending 確認＋確認詞才算點名（見 model.StandardMessage.ConfirmOnly）
}

func (cc *chatCtx) apply(m *model.StandardMessage) {
	m.ChatID = cc.ChatID.String()
	m.ChatKind = cc.Kind
	m.ChatTitle = cc.Title
	m.SenderName = cc.SenderName
	m.SenderRole = cc.SenderRole
	m.ConfirmOnly = cc.ConfirmOnly
	if cc.SenderUserID != uuid.Nil {
		m.UserID = cc.SenderUserID.String()
	} else {
		m.UserID = ""
	}
}

// enqueueMessage 寫入 message_queue（chat_id／user_id 直接落欄位，forwarder 以 chat 組裝 turn）。
func enqueueMessage(ctx context.Context, db *pgxpool.Pool, msgID string, payload []byte, cc *chatCtx) error {
	var uid any
	if cc.SenderUserID != uuid.Nil {
		uid = cc.SenderUserID
	}
	_, err := db.Exec(ctx,
		"INSERT INTO message_queue (id, payload, priority, status, chat_id, user_id) VALUES ($1, $2, 5, 'pending', $3, $4)",
		msgID, payload, cc.ChatID, uid)
	return err
}

// ensureChat 取得（或建立）chat。titleFn 只在需要時呼叫（新 chat 或缺 title）。
// 回傳 inserted=true 表示首次看到。
func ensureChat(ctx context.Context, db *pgxpool.Pool, platform, ext, kind string, titleFn func() string) (id uuid.UUID, title string, enabled, inserted bool, err error) {
	var settings []byte
	var t *string
	err = db.QueryRow(ctx, "SELECT id, title, settings FROM chats WHERE platform = $1 AND external_id = $2",
		platform, ext).Scan(&id, &t, &settings)
	if err == nil {
		if t != nil {
			title = *t
		}
		if title == "" && titleFn != nil && kind == "group" {
			if title = titleFn(); title != "" {
				_, _ = db.Exec(ctx, "UPDATE chats SET title = $2, updated_at = NOW() WHERE id = $1", id, title)
			}
		}
		var s struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.Unmarshal(settings, &s)
		return id, title, s.Enabled || kind == "dm", false, nil
	}
	if titleFn != nil {
		title = titleFn()
	}
	var tp *string
	if title != "" {
		tp = &title
	}
	err = db.QueryRow(ctx, `
		INSERT INTO chats (platform, external_id, kind, title) VALUES ($1, $2, $3, $4)
		ON CONFLICT (platform, external_id) DO UPDATE SET updated_at = NOW()
		RETURNING id, (xmax = 0)`, platform, ext, kind, tp).Scan(&id, &inserted)
	if err != nil {
		return uuid.Nil, "", false, false, err
	}
	if inserted && kind == "group" {
		go notifyAdminsOfGroup(db, id)
	}
	return id, title, kind == "dm", inserted, nil
}

// dmChat：私訊的 chatCtx（發話者已確認為已綁定使用者）。
func dmChat(ctx context.Context, db *pgxpool.Pool, platform, ext string, userID uuid.UUID, role string) (*chatCtx, error) {
	id, _, _, _, err := ensureChat(ctx, db, platform, ext, "dm", nil)
	if err != nil {
		return nil, err
	}
	var name string
	_ = db.QueryRow(ctx, "SELECT name FROM users WHERE id = $1", userID).Scan(&name)
	return &chatCtx{ChatID: id, Kind: "dm", SenderUserID: userID, SenderName: name, SenderRole: role}, nil
}

// groupSender 描述群組訊息的發話者（平台側資訊）。
type groupSender struct {
	ExternalID  string // LINE userId / Telegram from.id
	DisplayName string
	ProfileFn   func() StrangerKnock // 訪客時才取（LINE 需打 API）
}

// groupGate：群組訊息的閘門。回傳 (cc, true) 表示要入 queue（已點名且允許回應）。
// 其餘情況（未啟用、沒點名、被忽略的訪客）回 false；沒點名的訊息在此寫入旁聽脈絡。
func groupGate(ctx context.Context, db *pgxpool.Pool, platform, groupExt string, titleFn func() string,
	sender groupSender, addressed bool, text string) (*chatCtx, bool) {

	chatID, title, enabled, _, err := ensureChat(ctx, db, platform, groupExt, "group", titleFn)
	if err != nil {
		log.Printf("group: ensure chat failed (%s/%s): %v", platform, groupExt, err)
		return nil, false
	}
	if !enabled {
		return nil, false // 未啟用：完全安靜、不記脈絡
	}

	cc := &chatCtx{ChatID: chatID, Kind: "group", Title: title, SenderRole: "guest", SenderName: sender.DisplayName}
	accountQ := "SELECT u.id, u.name, u.role FROM users u JOIN line_accounts a ON a.user_id = u.id WHERE a.line_id = $1"
	if platform == "telegram" {
		accountQ = "SELECT u.id, u.name, u.role FROM users u JOIN telegram_accounts a ON a.user_id = u.id WHERE a.chat_id = $1"
	}
	var uid uuid.UUID
	var name, role string
	if db.QueryRow(ctx, accountQ, sender.ExternalID).Scan(&uid, &name, &role) == nil && role != "stranger" {
		cc.SenderUserID, cc.SenderName, cc.SenderRole = uid, name, role
		_, _ = db.Exec(ctx, `
			INSERT INTO chat_members (chat_id, user_id) VALUES ($1, $2)
			ON CONFLICT (chat_id, user_id) DO UPDATE SET last_seen_at = NOW()`, chatID, uid)
	}

	// 確認往返：Cindy 在群組問「要繼續嗎？（回「好」繼續）」後，成員直接回「好」／按 Quick Reply 按鈕
	// 不會點名 → 原本被當旁聽丟掉，確認永遠完成不了。群組有 pending 確認時，已綁定成員的同意／取消詞視同點名。
	// 訪客不行：避免訪客替 admin 同意暫停中的工具呼叫。
	if !addressed && cc.SenderUserID != uuid.Nil && isConfirmReply(text) && hasPendingConfirm(ctx, db, chatID) {
		addressed = true
		cc.ConfirmOnly = true
	}

	if !addressed {
		var sid any
		if cc.SenderUserID != uuid.Nil {
			sid = cc.SenderUserID
		}
		if strings.TrimSpace(text) != "" {
			_, _ = db.Exec(ctx,
				"INSERT INTO chat_messages (chat_id, sender_user_id, sender_name, text) VALUES ($1, $2, $3, $4)",
				chatID, sid, cc.SenderName, excerpt(text, 500))
		}
		return nil, false
	}

	if cc.SenderRole == "guest" {
		k := StrangerKnock{Platform: platform, ExternalID: sender.ExternalID, DisplayName: sender.DisplayName, Text: text}
		if sender.ProfileFn != nil {
			k = sender.ProfileFn()
			k.Text = text
		}
		k.SeenInChat = firstNonEmpty(title, "（未命名群組）")
		if k.DisplayName != "" {
			cc.SenderName = k.DisplayName
		}
		if RecordStranger(ctx, db, k).Ignored {
			return nil, false // admin 已忽略此帳號：群組裡也不理
		}
		if cc.SenderName == "" {
			cc.SenderName = "訪客"
		}
	}
	return cc, true
}

// confirmWords 須與 brain/agent/confirm.py 的 _AFFIRMATIVE ∪ _CANCEL 一致（整句比對，去空白標點、不分大小寫）。
var confirmWords = map[string]bool{
	"好": true, "好的": true, "好啊": true, "好喔": true, "可以": true, "確認": true, "繼續": true,
	"yes": true, "y": true, "ok": true, "okay": true, "go": true,
	"取消": true, "不要": true, "不用": true, "不用了": true, "算了": true, "no": true, "n": true, "cancel": true,
}

// questionMarks：問號的各種寫法（含 emoji），須與 brain/agent/confirm.py 的 _QUESTION_MARKS 一致。
const questionMarks = "?？❓❔⁇⁈⁉"

// isConfirmReply：整句（只留文字與數字、小寫）等於同意／取消詞。帶問號（「好？」）是反問、
// 帶 @ 是在叫別人（「@❤️ 好」顯示名稱全被剝掉也一樣），都不算。這條路徑本來就沒點名 Cindy。
func isConfirmReply(text string) bool {
	if strings.ContainsAny(text, questionMarks+"@") {
		return false
	}
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return confirmWords[b.String()]
}

// confirmNoticeWindow：pending 建立後多久內，群組成員沒點名的確認詞仍送 brain。
// 前 10 分鐘（brain/agent/confirm.py CONFIRM_PENDING_TTL_SECONDS）brain 真的恢復／取消；
// 10 分鐘～1 小時 brain 回「確認已過期」（LINE Quick Reply 按鈕送出的就是一般「好」，分不出是按的還是打的）。
// 超過 1 小時就當閒聊，不再送；brain 那邊這筆舊 pending 留到下次有人點名 Cindy 時清掉。
const confirmNoticeWindow = time.Hour

// hasPendingConfirm：brain 的群組確認鍵（main.py _confirm_key）是否存在且建立未滿 confirmNoticeWindow。
func hasPendingConfirm(ctx context.Context, db *pgxpool.Pool, chatID uuid.UUID) bool {
	var one int
	return db.QueryRow(ctx,
		"SELECT 1 FROM home_context WHERE key = $1 AND updated_at > NOW() - make_interval(secs => $2)",
		"confirm:pending:chat:"+chatID.String(), confirmNoticeWindow.Seconds()).Scan(&one) == nil
}

var cindyNameRe = regexp.MustCompile(`(?i)cindy`)

// cindyMentionToken：點名 Cindy 的 @提及統一改寫成這個字樣。brain 的 confirm._ADDRESS_RE 會去掉它
// 再比對確認詞，所以不論 bot 在 LINE／Telegram 顯示成什麼名字（「@辛蒂」「@Omni Agent」）都能確認。
const cindyMentionToken = "@Cindy"

// mentionSpan：平台給的提及位置，單位是 UTF-16 code unit（LINE mentionee index/length、Telegram entity offset/length）。
type mentionSpan struct{ Offset, Length int }

// canonicalizeMentions 把 spans 指到的片段換成 cindyMentionToken。requireAt：片段必須以 @ 開頭才換
// （防平台的位移單位跟預期不同時誤改到別的字）；超出範圍或重疊的 span 略過，原文不動。
func canonicalizeMentions(text string, spans []mentionSpan, requireAt bool) string {
	if len(spans) == 0 || text == "" {
		return text
	}
	u := utf16.Encode([]rune(text))
	sorted := append([]mentionSpan(nil), spans...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Offset > sorted[j].Offset }) // 由後往前換，前面的位移不變
	token := utf16.Encode([]rune(cindyMentionToken))
	end := len(u) + 1
	for _, sp := range sorted {
		if sp.Offset < 0 || sp.Length <= 0 || sp.Offset+sp.Length > len(u) || sp.Offset+sp.Length > end {
			continue
		}
		if requireAt && u[sp.Offset] != '@' {
			continue
		}
		rest := u[sp.Offset+sp.Length:]
		tok := token
		// 後面緊接英數底線（「@辛蒂ok」）要補空白：brain _ADDRESS_RE 會把 @Cindy 後面的英數底線一起去掉
		if len(rest) > 0 && isASCIIWordUnit(rest[0]) {
			tok = append(append([]uint16(nil), token...), ' ')
		}
		u = append(append(append([]uint16(nil), u[:sp.Offset]...), tok...), rest...)
		end = sp.Offset
	}
	return string(utf16.Decode(u))
}

func isASCIIWordUnit(c uint16) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// mentionsCindyByName：文字直接叫名字（不分大小寫）。
func mentionsCindyByName(text string) bool { return cindyNameRe.MatchString(text) }

// --- admin：群組啟用 ---

func notifyAdminsOfGroup(db *pgxpool.Pool, chatID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var platform, ext string
	var title *string
	if err := db.QueryRow(ctx, "SELECT platform, external_id, title FROM chats WHERE id = $1", chatID).
		Scan(&platform, &ext, &title); err != nil {
		return
	}
	name := "（未命名群組）"
	if title != nil && *title != "" {
		name = *title
	}
	text := fmt.Sprintf("👥 Cindy 被加進新群組（%s）\n群組：%s\nID：%s\n\n啟用後：被點名（@Cindy／回覆 Cindy／提到 Cindy）才回應，"+
		"其餘訊息只當脈絡；群組記憶只留在該群組。未啟用：完全安靜。", platformLabel(platform), name, ext)
	k := strings.ReplaceAll(chatID.String(), "-", "")
	kb := [][]messenger.TelegramButton{{
		{Text: "✅ 啟用", Data: groupCallbackPrefix + "on:" + k},
		{Text: "🚫 不啟用", Data: groupCallbackPrefix + "off:" + k},
	}}
	for _, chat := range adminTelegramChats(ctx, db) {
		if _, err := messenger.SendTelegramRich(chat, text, "", messenger.TelegramKeyboard(kb)); err != nil {
			log.Printf("group: notify admin %s failed: %v", chat, err)
		}
	}
}

// HandleGroupCallback 處理 "gc:" 按鈕（admin 啟用／停用群組）。
func HandleGroupCallback(db *pgxpool.Pool, cq *telegramCallbackQuery) bool {
	if !strings.HasPrefix(cq.Data, groupCallbackPrefix) {
		return false
	}
	go messenger.AnswerTelegramCallback(cq.ID)
	if cq.Message == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	chat := fmt.Sprintf("%d", cq.Message.Chat.ID)
	if !isAdminTelegramChat(ctx, db, chat) {
		return true
	}
	parts := strings.Split(strings.TrimPrefix(cq.Data, groupCallbackPrefix), ":")
	if len(parts) != 2 {
		return true
	}
	id, err := uuid.Parse(parts[1])
	if err != nil {
		return true
	}
	enabled := parts[0] == "on"
	var title *string
	if err := db.QueryRow(ctx, `
		UPDATE chats SET settings = settings || jsonb_build_object('enabled', $2::boolean), updated_at = NOW()
		WHERE id = $1 AND kind = 'group' RETURNING title`, id, enabled).Scan(&title); err != nil {
		_, _ = messenger.SendTelegramRich(chat, "找不到這個群組。", "", nil)
		return true
	}
	name := "這個群組"
	if title != nil && *title != "" {
		name = "「" + *title + "」"
	}
	_ = messenger.EditTelegramKeyboard(chat, cq.Message.MessageID, nil)
	msg := fmt.Sprintf("✅ 已啟用%s。被點名才會回應。", name)
	if !enabled {
		msg = fmt.Sprintf("🚫 %s不啟用，Cindy 在裡面會保持安靜。", name)
	}
	_, _ = messenger.SendTelegramRich(chat, msg, "", nil)
	return true
}
