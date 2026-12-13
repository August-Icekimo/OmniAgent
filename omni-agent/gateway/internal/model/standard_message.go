package model

type Attachment struct {
	FileID     string `json:"file_id"`
	FileName   string `json:"file_name"`
	MimeType   string `json:"mime_type"`
	SizeBytes  int64  `json:"size_bytes"`
	LocalPath  string `json:"local_path"`
	MediaType  string `json:"media_type,omitempty"` // image, voice, sticker, animation
	DurationMs int    `json:"duration_ms,omitempty"`
}

type StandardMessage struct {
	ID              string      `json:"id"`
	SourceMessageID string      `json:"source_message_id,omitempty"`
	Platform        string      `json:"platform"`
	UserID          string      `json:"user_id"`
	MessageType     string      `json:"message_type"` // text, image, voice, sticker, animation, file
	Text            string      `json:"text,omitempty"`
	Attachment      *Attachment `json:"attachment,omitempty"`

	// group-chat-participation：對話空間與發話者。UserID 為發話者 users.id（訪客為空字串）。
	ChatID     string `json:"chat_id,omitempty"`
	ChatKind   string `json:"chat_kind,omitempty"`  // dm / group
	ChatTitle  string `json:"chat_title,omitempty"` // 群組名
	SenderName string `json:"sender_name,omitempty"`
	SenderRole string `json:"sender_role,omitempty"` // admin / member / guest
	// ConfirmOnly：群組裡沒點名 Cindy，只因該群組有 pending 確認、且整句是確認詞才放行（chats.go groupGate）。
	// brain 若發現 pending 已不在（被別人先回掉、剛好逾時），整個 turn 都是這種訊息時就靜默收尾，不讓閒聊的「好」變成對 Cindy 說話。
	ConfirmOnly bool `json:"confirm_only,omitempty"`

	// LINE 專用：Reply API 免費但 token 單次使用、約 60 秒過期。
	// token 隨訊息過 message_queue，送出前由 messenger 檢查 TTL。
	ReplyToken          string `json:"reply_token,omitempty"`
	ReplyTokenExpiresAt int64  `json:"reply_token_expires_at,omitempty"` // unix 秒
	QuoteToken          string `json:"quote_token,omitempty"`            // 回覆時帶上可顯示引用框
}
