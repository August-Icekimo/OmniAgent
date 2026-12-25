package forwarder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"omni-agent/gateway/internal/messenger"
	"omni-agent/gateway/internal/model"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// turn 組裝設定。DB 驅動（單一 forwarder 迴圈，但 deadline 落 DB 以求 crash-safe）。
//   - silence：每來一則訊息重置的靜默窗（reset-on-each）。
//   - ceiling：自首訊息起的硬上限，防慢打字者餓死。
func turnSilenceSeconds() int { return envInt("TURN_SILENCE_SECONDS", 4) }
func turnCeilingSeconds() int { return envInt("TURN_CEILING_SECONDS", 30) }

// 投遞重試上限：達此次數仍失敗（或遇終局錯誤）→ 標 undeliverable（dead-letter）。
const maxDeliveryAttempts = 5

// 派送重試：brain 連不上（多半在重建或重啟）時，每隔 dispatchRetrySeconds 再送，
// 自 turn 建立起超過 TURN_DISPATCH_RETRY_SECONDS 才放棄並通知使用者。
const dispatchRetrySeconds = 5

func dispatchGiveUpSeconds() int { return envInt("TURN_DISPATCH_RETRY_SECONDS", 300) }

const dispatchFailedReply = "抱歉，我剛剛出了點狀況，沒能處理你的訊息，麻煩再傳一次。"

// deliveryBackoff 由「已嘗試次數」算下次重試的退避：指數 base 5s、上限 300s。
// attempts=1→5s, 2→10s, 3→20s, 4→40s（attempts 達 maxDeliveryAttempts 時不再排程，改 undeliverable）。
func deliveryBackoff(attempts int) time.Duration {
	const baseSecs, capSecs = 5, 300
	secs := baseSecs << (attempts - 1) // attempts >= 1
	if secs <= 0 || secs > capSecs {
		secs = capSecs
	}
	return time.Duration(secs) * time.Second
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// turnPayload 是送往 brain /turn 的解耦請求：一個 turn 含其組裝起來的多則訊息。
type turnPayload struct {
	TurnID    string            `json:"turn_id"`
	UserID    string            `json:"user_id"` // turn 發起者（群組訪客為空）
	Platform  string            `json:"platform"`
	ChatID    string            `json:"chat_id,omitempty"`
	ChatKind  string            `json:"chat_kind,omitempty"`
	ChatTitle string            `json:"chat_title,omitempty"`
	Messages  []json.RawMessage `json:"messages"`
}

// assembleTurns 把待處理、尚未歸入 turn 的訊息收斂進使用者的組裝中 turn。
// per-user 序列化由 turns_one_active_per_user（partial unique index）保證：
// 使用者有 processing turn 時不會建立新的組裝 turn，訊息留 pending 等下一回合。
func assembleTurns(db *pgxpool.Pool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	silence := turnSilenceSeconds()
	ceiling := turnCeilingSeconds()

	// 1. 反正規化 user_id（供 per-user 收斂查詢；payload 內已是 users.id UUID）。
	if _, err := db.Exec(ctx, `
		UPDATE message_queue
		SET user_id = (payload->>'user_id')::uuid
		WHERE status = 'pending' AND user_id IS NULL
		  AND payload->>'user_id' ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
	`); err != nil {
		log.Printf("turn assemble: backfill user_id failed: %v", err)
		return
	}

	// 1.1 防護網：turn 以 chat 組裝（group-chat-participation）；沒有 chat_id 的 pending 訊息
	//     （舊版入口、iMessage 原始 ID 等）無法歸屬，直接標 failed，不能卡住全體。
	if tag, err := db.Exec(ctx, `
		UPDATE message_queue SET status = 'failed'
		WHERE status = 'pending' AND chat_id IS NULL
	`); err == nil && tag.RowsAffected() > 0 {
		log.Printf("turn assemble: dropped %d message(s) without chat_id", tag.RowsAffected())
	}

	// 1.5 撤回偵測（commit-point）：使用者在 turn 仍 processing 且未過 commit point
	//     （commit_passed=false）時又送新訊息 → 視為更正，標記取消該 turn。
	//     status='processing' 條件確保不會取消「已 commit（done）」的 turn——
	//     那種情況下新訊息自然開新 turn（post-commit 語意）。brain 輪詢到
	//     cancel_requested 後會把該 turn 轉 cancelled。
	if _, err := db.Exec(ctx, `
		UPDATE turns t
		SET cancel_requested = true, updated_at = NOW()
		WHERE t.status = 'processing' AND t.commit_passed = false
		  AND t.cancel_requested = false
		  AND EXISTS (
		      SELECT 1 FROM message_queue mq
		      WHERE mq.chat_id = t.chat_id AND mq.user_id IS NOT DISTINCT FROM t.user_id
		        AND mq.status = 'pending' AND mq.turn_id IS NULL
		  )
	`); err != nil {
		log.Printf("turn assemble: withdrawal detection failed: %v", err)
	}

	// 1.6 已取消的 turn：把其訊息釋回（turn_id=NULL），與更正訊息一起重新組裝成新 turn，
	//     讓模型看到「原訊息 + 更正」的完整脈絡。對已完成/投遞的 turn 不動。
	if _, err := db.Exec(ctx, `
		UPDATE message_queue mq
		SET turn_id = NULL
		FROM turns t
		WHERE mq.turn_id = t.id AND t.status = 'cancelled' AND mq.status = 'pending'
	`); err != nil {
		log.Printf("turn assemble: release cancelled-turn messages failed: %v", err)
	}

	// 2. 為「有待處理散訊息、但目前無進行中 turn」的使用者建立組裝 turn。
	//    NOT EXISTS 在單一 forwarder 迴圈下足以避免重複建立；unique index 為防護網。
	if _, err := db.Exec(ctx, `
		INSERT INTO turns (user_id, chat_id, platform, silence_deadline, hard_deadline)
		SELECT DISTINCT ON (mq.chat_id)
		       mq.user_id,
		       mq.chat_id,
		       mq.payload->>'platform',
		       NOW() + make_interval(secs => $1),
		       NOW() + make_interval(secs => $2)
		FROM message_queue mq
		WHERE mq.status = 'pending' AND mq.turn_id IS NULL AND mq.chat_id IS NOT NULL
		  AND NOT EXISTS (
		      SELECT 1 FROM turns t
		      WHERE t.chat_id = mq.chat_id AND t.status IN ('assembling', 'processing')
		  )
		ORDER BY mq.chat_id, mq.created_at ASC
	`, silence, ceiling); err != nil {
		log.Printf("turn assemble: create turns failed: %v", err)
		return
	}

	// 3. 把散訊息掛進組裝中 turn，並 bump 該 turn 的 silence_deadline（reset-on-each）。
	//    只對「本回合新掛入訊息」的 turn bump，故靜默窗只在真有新訊息時重置。
	if _, err := db.Exec(ctx, `
		WITH attached AS (
			UPDATE message_queue mq
			SET turn_id = t.id
			FROM turns t
			WHERE mq.status = 'pending' AND mq.turn_id IS NULL
			  AND t.chat_id = mq.chat_id AND t.status = 'assembling'
			RETURNING t.id
		)
		UPDATE turns
		SET silence_deadline = NOW() + make_interval(secs => $1), updated_at = NOW()
		WHERE id IN (SELECT DISTINCT id FROM attached) AND status = 'assembling'
	`, silence); err != nil {
		log.Printf("turn assemble: attach messages failed: %v", err)
	}
}

// dispatchDueTurn 取一個到期（靜默或封頂）的組裝 turn，轉 processing，
// 把整個 turn 的訊息打包送到 brain /turn（解耦：brain 非同步處理、寫回 turns.result）。
// 回傳 true 表示本回合處理了一個 turn。
func dispatchDueTurn(db *pgxpool.Pool, turnURL string) bool {
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		return false
	}
	defer tx.Rollback(ctx)

	var turnID, userID, platform, chatID, chatKind, chatTitle string
	err = tx.QueryRow(ctx, `
		WITH picked AS (
		UPDATE turns
		SET status = 'processing', updated_at = NOW()
		WHERE id = (
			SELECT id FROM turns
			WHERE status = 'assembling'
			  AND (NOW() >= silence_deadline OR NOW() >= hard_deadline)
			ORDER BY hard_deadline ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING id, user_id, platform, chat_id
		)
		SELECT p.id, COALESCE(p.user_id::text, ''), p.platform, COALESCE(p.chat_id::text, ''),
		       COALESCE(c.kind, 'dm'), COALESCE(c.title, '')
		FROM picked p LEFT JOIN chats c ON c.id = p.chat_id
	`).Scan(&turnID, &userID, &platform, &chatID, &chatKind, &chatTitle)
	if err != nil {
		return false // 無到期 turn
	}

	// 收集此 turn 的訊息（依到達順序）。
	rows, err := tx.Query(ctx, `
		SELECT payload FROM message_queue
		WHERE turn_id = $1 ORDER BY created_at ASC
	`, turnID)
	if err != nil {
		log.Printf("turn dispatch: load messages failed (turn=%s): %v", turnID, err)
		return true
	}
	var messages []json.RawMessage
	for rows.Next() {
		var p []byte
		if err := rows.Scan(&p); err != nil {
			continue
		}
		messages = append(messages, json.RawMessage(p))
	}
	rows.Close()

	if len(messages) == 0 {
		// 空 turn（理論上不會發生）：直接收尾，避免卡住。
		_, _ = tx.Exec(ctx, "UPDATE turns SET status = 'failed', updated_at = NOW() WHERE id = $1", turnID)
		tx.Commit(ctx)
		return true
	}

	body, _ := json.Marshal(turnPayload{
		TurnID:    turnID,
		UserID:    userID,
		Platform:  platform,
		ChatID:    chatID,
		ChatKind:  chatKind,
		ChatTitle: chatTitle,
		Messages:  messages,
	})

	log.Printf("turn dispatch: turn %s (chat=%s/%s, user=%s, %d msgs) → %s", turnID, chatKind, chatID, userID, len(messages), turnURL)
	resp, err := http.Post(turnURL, "application/json", bytes.NewReader(body))
	if err != nil {
		log.Printf("turn dispatch: brain POST failed (turn=%s): %v", turnID, err)
		// 只有連線沒建立時才重送：其他錯誤（如回應途中斷線）brain 可能已收下，重送會重複執行動作。
		var opErr *net.OpError
		neverSent := errors.As(err, &opErr) && opErr.Op == "dial"
		if !neverSent || !requeueTurn(tx, ctx, turnID) {
			failTurnWithNotice(tx, ctx, turnID)
		}
		tx.Commit(ctx)
		return true
	}
	defer resp.Body.Close()

	// 解耦：brain 接受 turn 後回 202/200 立即返回，實際結果稍後寫入 turns.result。
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		log.Printf("turn dispatch: brain returned %d (turn=%s)", resp.StatusCode, turnID)
		failTurnWithNotice(tx, ctx, turnID)
		tx.Commit(ctx)
		return true
	}

	tx.Commit(ctx)
	return true
}

// deliverDoneTurn 投遞一個 brain 已完成（status='done'、result 已寫）且已到退避期的 turn。
// 用該 turn 最後一則訊息的 reply token / 平台資訊投遞。
//   - 成功 → status='delivered'、message_queue done。
//   - 失敗且可重試且未達上限 → 留 status='done'、排 next_delivery_at 退避（不標 message_queue done）。
//   - 終局錯誤或達上限 → status='undeliverable'（保留 result）、message_queue failed、LINE 取件按鈕轉 error。
//
// next_delivery_at 閘門確保失敗 turn 不緊迴圈、不阻塞其他 done turn。
func deliverDoneTurn(db *pgxpool.Pool) bool {
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		return false
	}
	defer tx.Rollback(ctx)

	var turnID, userID, platform, result, target, chatKind string
	var attempts int
	var optionsRaw []byte // turns.options（reply-quick-options）；NULL = 無按鈕
	// 投遞目標＝chat 的 external_id（群組 → 群組；私訊等同發話者帳號）；舊 turn 無 chat 時退回 user_id 解析。
	err = tx.QueryRow(ctx, `
		SELECT t.id, COALESCE(t.user_id::text, ''), t.platform, COALESCE(t.result, ''), t.delivery_attempts, t.options,
		       COALESCE(c.external_id, ''), COALESCE(c.kind, 'dm')
		FROM turns t LEFT JOIN chats c ON c.id = t.chat_id
		WHERE t.status = 'done'
		  AND (t.next_delivery_at IS NULL OR NOW() >= t.next_delivery_at)
		ORDER BY t.next_delivery_at ASC NULLS FIRST, t.updated_at ASC
		FOR UPDATE OF t SKIP LOCKED
		LIMIT 1
	`).Scan(&turnID, &userID, &platform, &result, &attempts, &optionsRaw, &target, &chatKind)
	if err != nil {
		return false
	}

	// 取最後一則訊息作為投遞依據（最新 reply token 最不易過期）。
	var lastPayload []byte
	_ = tx.QueryRow(ctx, `
		SELECT payload FROM message_queue
		WHERE turn_id = $1 ORDER BY created_at DESC LIMIT 1
	`, turnID).Scan(&lastPayload)

	var lastMsg model.StandardMessage
	if lastPayload != nil {
		_ = json.Unmarshal(lastPayload, &lastMsg)
	}

	// 整個 turn 的輸入指示器收尾（Telegram）。
	stopTurnTyping(db, ctx, turnID)

	// 空 result：無內容可投，直接收尾為 delivered（與舊行為一致）。
	if result == "" {
		log.Printf("turn deliver: empty result (turn=%s)", turnID)
		markTurnDelivered(tx, ctx, turnID)
		tx.Commit(ctx)
		return true
	}

	// 慢回應按鈕已送出：答案進快取，改由 postback 取件（不經平台 API，視為投遞成功）。僅私訊。
	if chatKind != "group" && claimPendingLineReply(db, ctx, &lastMsg, result, optionsRaw) {
		log.Printf("turn deliver: turn %s cached for LINE postback", turnID)
		markTurnDelivered(tx, ctx, turnID)
		tx.Commit(ctx)
		return true
	}

	// 直接投遞。重試（attempts>0）一律 push-only：清掉 LINE reply/quote token
	//（單次使用、首次已消耗），改走 push；Telegram 照送（接受可能重複）。
	opts := &messenger.SendOptions{
		ReplyToken:          lastMsg.ReplyToken,
		ReplyTokenExpiresAt: lastMsg.ReplyTokenExpiresAt,
		QuoteToken:          lastMsg.QuoteToken,
		QuickReplies:        messenger.ParseReplyOptions(optionsRaw),
	}
	if attempts > 0 {
		opts.ReplyToken = ""
		opts.QuoteToken = ""
	}
	if platform == "telegram" {
		opts.ReplyToMessageID = lastMsg.SourceMessageID
	}

	if target == "" {
		target = userID
	}
	sendErr := messenger.SendReplyWithOptions(db, platform, target, result, opts)
	if sendErr == nil {
		markTurnDelivered(tx, ctx, turnID)
		tx.Commit(ctx)
		return true
	}

	// 投遞失敗：遞增嘗試次數，依分類決定退避重試或進 dead-letter。
	attempts++
	if !messenger.IsRetryable(sendErr) || attempts >= maxDeliveryAttempts {
		log.Printf("turn deliver: giving up (turn=%s, attempts=%d, retryable=%v): %v",
			turnID, attempts, messenger.IsRetryable(sendErr), sendErr)
		_, _ = tx.Exec(ctx,
			"UPDATE turns SET status = 'undeliverable', delivery_attempts = $2, updated_at = NOW() WHERE id = $1",
			turnID, attempts)
		_, _ = tx.Exec(ctx, "UPDATE message_queue SET status = 'failed' WHERE turn_id = $1", turnID)
		failPendingLineReply(db, ctx, &lastMsg) // LINE 取件按鈕轉 error，避免永久等待
		tx.Commit(ctx)
		return true
	}

	backoff := deliveryBackoff(attempts)
	log.Printf("turn deliver: retry scheduled (turn=%s, attempts=%d, in=%s): %v",
		turnID, attempts, backoff, sendErr)
	_, _ = tx.Exec(ctx, `
		UPDATE turns
		SET delivery_attempts = $2, next_delivery_at = NOW() + make_interval(secs => $3), updated_at = NOW()
		WHERE id = $1
	`, turnID, attempts, int(backoff.Seconds()))
	tx.Commit(ctx)
	return true
}

// markTurnDelivered 標投遞完成：turn delivered + 該 turn 訊息 done。
func markTurnDelivered(tx pgx.Tx, ctx context.Context, turnID string) {
	_, _ = tx.Exec(ctx, "UPDATE turns SET status = 'delivered', updated_at = NOW() WHERE id = $1", turnID)
	_, _ = tx.Exec(ctx, "UPDATE message_queue SET status = 'done' WHERE turn_id = $1", turnID)
}

// requeueTurn 把沒送出去的 turn 退回組裝狀態、稍後再送；期間的新訊息會併入同一個 turn。
// 已超過重試期限則不動並回 false。
func requeueTurn(tx pgx.Tx, ctx context.Context, turnID string) bool {
	tag, err := tx.Exec(ctx, `
		UPDATE turns
		SET status = 'assembling', updated_at = NOW(),
		    silence_deadline = NOW() + make_interval(secs => $2),
		    hard_deadline = NOW() + make_interval(secs => $2)
		WHERE id = $1 AND created_at > NOW() - make_interval(secs => $3)
	`, turnID, dispatchRetrySeconds, dispatchGiveUpSeconds())
	return err == nil && tag.RowsAffected() == 1
}

// failTurnWithNotice 放棄派送：以道歉訊息當結果，交給 deliverDoneTurn 投遞
// （沿用投遞重試與 LINE 取件按鈕），訊息也會跟著收尾，不會留在 pending。
func failTurnWithNotice(tx pgx.Tx, ctx context.Context, turnID string) {
	if _, err := tx.Exec(ctx, `
		UPDATE turns SET status = 'done', result = $2, commit_passed = true, updated_at = NOW() WHERE id = $1
	`, turnID, dispatchFailedReply); err != nil {
		log.Printf("turn dispatch: mark failed turn (turn=%s): %v", turnID, err)
	}
}

// stopTurnTyping 停掉 turn 內所有訊息的輸入指示器。
func stopTurnTyping(db *pgxpool.Pool, ctx context.Context, turnID string) {
	rows, err := db.Query(ctx, "SELECT id::text FROM message_queue WHERE turn_id = $1", turnID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			messenger.StopTyping(id)
		}
	}
}
