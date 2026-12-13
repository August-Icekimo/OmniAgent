package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"omni-agent/gateway/internal/messenger"
	"omni-agent/gateway/internal/model"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type telegramUpdate struct {
	UpdateID      int                    `json:"update_id"`
	Message       *telegramMessage       `json:"message"`
	CallbackQuery *telegramCallbackQuery `json:"callback_query"`
}

// telegramCallbackQuery：使用者點 Inline Keyboard 按鈕（reply-quick-options）。
// Data 為按鈕要以使用者身分送出的文字；Message 為帶按鈕的那則 bot 訊息。
type telegramCallbackQuery struct {
	ID   string `json:"id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *struct {
		MessageID int `json:"message_id"`
		Chat      struct {
			ID int64 `json:"id"`
		} `json:"chat"`
	} `json:"message"`
	Data string `json:"data"`
}

type telegramMessage struct {
	MessageID int `json:"message_id"`
	From      struct {
		ID           int64  `json:"id"`
		IsBot        bool   `json:"is_bot"`
		FirstName    string `json:"first_name"`
		LastName     string `json:"last_name"`
		Username     string `json:"username"`
		LanguageCode string `json:"language_code"`
	} `json:"from"`
	Chat struct {
		ID    int64  `json:"id"`
		Type  string `json:"type"` // private / group / supergroup / channel
		Title string `json:"title"`
	} `json:"chat"`
	// 被回覆的那則訊息（改名流程比對 message_id；群組判斷是否回覆 Cindy）
	ReplyToMessage *struct {
		MessageID int `json:"message_id"`
		From      *struct {
			ID int64 `json:"id"`
		} `json:"from"`
	} `json:"reply_to_message"`
	Entities        []telegramEntity `json:"entities"`
	CaptionEntities []telegramEntity `json:"caption_entities"`
	Text            string           `json:"text"`
	Photo           []struct {
		FileID       string `json:"file_id"`
		FileUniqueID string `json:"file_unique_id"`
		FileSize     int64  `json:"file_size"`
	} `json:"photo"`
	Document *struct {
		FileID   string `json:"file_id"`
		FileName string `json:"file_name"`
		MimeType string `json:"mime_type"`
		FileSize int64  `json:"file_size"`
	} `json:"document"`
	Voice *struct {
		FileID   string `json:"file_id"`
		Duration int    `json:"duration"`
		MimeType string `json:"mime_type"`
		FileSize int64  `json:"file_size"`
	} `json:"voice"`
	Sticker *struct {
		FileID     string `json:"file_id"`
		IsAnimated bool   `json:"is_animated"`
		IsVideo    bool   `json:"is_video"`
		FileSize   int64  `json:"file_size"`
	} `json:"sticker"`
	Animation *struct {
		FileID   string `json:"file_id"`
		FileName string `json:"file_name"`
		MimeType string `json:"mime_type"`
		FileSize int64  `json:"file_size"`
	} `json:"animation"`
	Video *struct {
		FileID   string `json:"file_id"`
		Duration int    `json:"duration"`
		FileSize int64  `json:"file_size"`
	} `json:"video"`
	Caption string `json:"caption"`
}

func TelegramWebhook(db *pgxpool.Pool) gin.HandlerFunc {
	webhookSecret := os.Getenv("TELEGRAM_WEBHOOK_SECRET")
	return func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "read body error"})
			return
		}

		secretToken := c.GetHeader("X-Telegram-Bot-Api-Secret-Token")
		if secretToken == "" || secretToken != webhookSecret {
			log.Printf("Unauthorized Telegram webhook request, token mismatch. Received: [%s], Expected: [%s]", secretToken, webhookSecret)
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}

		var payload telegramUpdate
		if err := json.Unmarshal(body, &payload); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid json"})
			return
		}

		// 按鈕點擊：轉成「使用者送出按鈕文字」的一般文字訊息，走下方同一條流程
		if payload.Message == nil && payload.CallbackQuery != nil {
			// family-onboarding：admin 的陌生人處置按鈕（kn:）由 gateway 直接處理，不進 brain。
			if HandleKnockCallback(db, payload.CallbackQuery) || HandleMemberCallback(db, payload.CallbackQuery) ||
				HandleGroupCallback(db, payload.CallbackQuery) {
				c.JSON(http.StatusOK, gin.H{"status": "knock_callback"})
				return
			}
			msg, ok := callbackToMessage(c.Request.Context(), db, payload.CallbackQuery)
			if !ok {
				c.JSON(http.StatusOK, gin.H{"status": "callback_ignored"})
				return
			}
			payload.Message = msg
		}

		// Only handle message events
		if payload.Message == nil {
			c.JSON(http.StatusOK, gin.H{"status": "ignored"})
			return
		}

		chatIDStr := strconv.FormatInt(payload.Message.Chat.ID, 10)

		// 1. Identity Lookup（私訊）／群組閘門（group-chat-participation）
		var userID uuid.UUID
		var role string
		var cc *chatCtx
		if t := payload.Message.Chat.Type; t == "group" || t == "supergroup" {
			m := payload.Message
			from := m.From
			var ok bool
			cc, ok = groupGate(c.Request.Context(), db, "telegram", chatIDStr,
				func() string { return m.Chat.Title },
				groupSender{
					ExternalID:  strconv.FormatInt(from.ID, 10),
					DisplayName: strings.TrimSpace(from.FirstName + " " + from.LastName),
					ProfileFn: func() StrangerKnock {
						return StrangerKnock{Platform: "telegram", ExternalID: strconv.FormatInt(from.ID, 10),
							DisplayName: strings.TrimSpace(from.FirstName + " " + from.LastName),
							Profile:     map[string]any{"username": from.Username, "language": from.LanguageCode}}
					},
				},
				telegramAddressesBot(m), firstNonEmpty(m.Text, m.Caption, telegramPlaceholder(m)))
			if !ok {
				c.JSON(http.StatusOK, gin.H{"status": "group_ignored"})
				return
			}
			// 點名 Cindy 的 @提及統一成 @Cindy（brain 比對確認詞前會去掉）
			m.Text = canonicalizeMentions(m.Text, telegramBotMentionSpans(m.Text, m.Entities), false)
			m.Caption = canonicalizeMentions(m.Caption, telegramBotMentionSpans(m.Caption, m.CaptionEntities), false)
			userID, role = cc.SenderUserID, cc.SenderRole
		} else {
			err = db.QueryRow(c.Request.Context(),
				"SELECT u.id, u.role FROM users u JOIN telegram_accounts ta ON u.id = ta.user_id WHERE ta.chat_id = $1",
				chatIDStr).Scan(&userID, &role)

			if err != nil || role == "stranger" {
				// Stranger handling（family-onboarding）：upsert knock、即時通知 admin；只在首次敲門回一句話。
				log.Printf("Stranger/Unauthorized chat_id: %s", chatIDStr)
				from := payload.Message.From
				first := RecordStranger(c.Request.Context(), db, StrangerKnock{
					Platform:    "telegram",
					ExternalID:  chatIDStr,
					DisplayName: strings.TrimSpace(from.FirstName + " " + from.LastName),
					Profile: map[string]any{
						"username": from.Username,
						"language": from.LanguageCode,
					},
					Text: firstNonEmpty(payload.Message.Text, payload.Message.Caption, "（非文字訊息）"),
				}).First
				if first {
					messenger.SendReply(db, "telegram", chatIDStr, strangerReplyText("telegram"))
				}
				c.JSON(http.StatusOK, gin.H{"status": "stranger_handled"})
				return
			}

			// admin 帳號關係管理（不進 brain）：等待中的改名輸入、回覆「已新增」改名、/members
			if role == "admin" && payload.Message.Text != "" {
				ctx := c.Request.Context()
				text := strings.TrimSpace(payload.Message.Text)
				handled := HandleAdminAwaitedInput(ctx, db, chatIDStr, text) ||
					(payload.Message.ReplyToMessage != nil &&
						HandleAdminRenameReply(ctx, db, chatIDStr, payload.Message.ReplyToMessage.MessageID, text))
				if !handled && (text == "/members" || strings.HasPrefix(text, "/members@")) {
					HandleMembersCommand(ctx, db, chatIDStr)
					handled = true
				}
				if handled {
					c.JSON(http.StatusOK, gin.H{"status": "admin_handled"})
					return
				}
			}
			if cc, err = dmChat(c.Request.Context(), db, "telegram", chatIDStr, userID, role); err != nil {
				log.Printf("Telegram: dm chat resolve failed: %v", err)
				c.JSON(http.StatusOK, gin.H{"error": "db error"})
				return
			}
		}

		// 即時回饋：單次輸入中指示（約 5 秒），覆蓋附件下載空窗；
		// 入 queue 後由 StartTelegramTyping 的刷新迴圈接手。
		go messenger.SendTelegramTypingOnce(chatIDStr)

		// 2. Message Parsing
		messageType := ""
		text := ""
		var attachment *model.Attachment

		if payload.Message.Text != "" {
			messageType = "text"
			text = payload.Message.Text
		} else if payload.Message.Voice != nil {
			messageType = "voice"
			text = payload.Message.Caption
			attachment, err = downloadTelegramFile(c.Request.Context(), userID.String(), payload.Message.Voice.FileID, "voice.ogg", "audio/ogg", payload.Message.Voice.FileSize)
			if err != nil {
				handleDownloadError(db, chatIDStr, err)
				c.JSON(http.StatusOK, gin.H{"status": "download_failed"})
				return
			}
			attachment.MediaType = "voice"
			attachment.DurationMs = payload.Message.Voice.Duration * 1000
		} else if len(payload.Message.Photo) > 0 {
			messageType = "image"
			text = payload.Message.Caption
			// Pick the largest photo
			photo := payload.Message.Photo[len(payload.Message.Photo)-1]
			fileName := fmt.Sprintf("photo_%s.jpg", photo.FileUniqueID)
			attachment, err = downloadTelegramFile(c.Request.Context(), userID.String(), photo.FileID, fileName, "image/jpeg", photo.FileSize)
			if err != nil {
				handleDownloadError(db, chatIDStr, err)
				c.JSON(http.StatusOK, gin.H{"status": "download_failed"})
				return
			}
			attachment.MediaType = "image"
		} else if payload.Message.Sticker != nil {
			messageType = "sticker"
			fileName := "sticker.webp"
			attachment, err = downloadTelegramFile(c.Request.Context(), userID.String(), payload.Message.Sticker.FileID, fileName, "image/webp", payload.Message.Sticker.FileSize)
			if err != nil {
				handleDownloadError(db, chatIDStr, err)
				c.JSON(http.StatusOK, gin.H{"status": "download_failed"})
				return
			}
			attachment.MediaType = "sticker"
			// Check for TGS (Gzipped JSON)
			if isGzipped(attachment.LocalPath) {
				attachment.MediaType = "tgs_sticker"
			} else if payload.Message.Sticker.IsAnimated || payload.Message.Sticker.IsVideo {
				firstFramePath := attachment.LocalPath + ".jpg"
				if err := extractFirstFrame(attachment.LocalPath, firstFramePath); err == nil {
					attachment.LocalPath = firstFramePath
					attachment.MimeType = "image/jpeg"
				}
			}
		} else if payload.Message.Animation != nil {
			messageType = "animation"
			text = payload.Message.Caption
			attachment, err = downloadTelegramFile(c.Request.Context(), userID.String(), payload.Message.Animation.FileID, "animation.mp4", "video/mp4", payload.Message.Animation.FileSize)
			if err != nil {
				handleDownloadError(db, chatIDStr, err)
				c.JSON(http.StatusOK, gin.H{"status": "download_failed"})
				return
			}
			attachment.MediaType = "animation"
			// Extract first frame for GIF/Animation
			firstFramePath := attachment.LocalPath + ".jpg"
			if err := extractFirstFrame(attachment.LocalPath, firstFramePath); err == nil {
				attachment.LocalPath = firstFramePath
				attachment.MimeType = "image/jpeg"
			}
		} else if payload.Message.Video != nil {
			messageType = "video"
			text = payload.Message.Caption
			attachment, err = downloadTelegramFile(c.Request.Context(), userID.String(), payload.Message.Video.FileID, "video.mp4", "video/mp4", payload.Message.Video.FileSize)
			if err != nil {
				handleDownloadError(db, chatIDStr, err)
				c.JSON(http.StatusOK, gin.H{"status": "download_failed"})
				return
			}
			attachment.MediaType = "video"
			attachment.DurationMs = payload.Message.Video.Duration * 1000
		} else if payload.Message.Document != nil {
			messageType = "file"
			text = payload.Message.Caption
			attachment, err = downloadTelegramFile(c.Request.Context(), userID.String(), payload.Message.Document.FileID, payload.Message.Document.FileName, payload.Message.Document.MimeType, payload.Message.Document.FileSize)
			if err != nil {
				handleDownloadError(db, chatIDStr, err)
				c.JSON(http.StatusOK, gin.H{"status": "download_failed"})
				return
			}
			// Handle HEIF/HEIC Conversion
			ext := filepath.Ext(attachment.FileName)
			if ext == ".heic" || ext == ".heif" {
				jpgPath := attachment.LocalPath + ".jpg"
				if err := convertHeifToJpg(attachment.LocalPath, jpgPath); err == nil {
					os.Remove(attachment.LocalPath)
					attachment.LocalPath = jpgPath
					attachment.MimeType = "image/jpeg"
					attachment.MediaType = "image"
					messageType = "image"
				}
			}
		} else {
			c.JSON(http.StatusOK, gin.H{"status": "ignored"})
			return
		}

		// 3. Queue Message
		msgId := uuid.New().String()
		stdMsg := model.StandardMessage{
			ID:              msgId,
			SourceMessageID: strconv.Itoa(payload.Message.MessageID),
			Platform:        "telegram",
			UserID:          userID.String(),
			MessageType:     messageType,
			Text:            text,
			Attachment:      attachment,
		}
		cc.apply(&stdMsg)

		payloadJSON, marshalErr := json.Marshal(stdMsg)
		if marshalErr != nil {
			log.Printf("Marshal error for telegram message: %v", marshalErr)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "marshal error"})
			return
		}

		if err = enqueueMessage(c.Request.Context(), db, msgId, payloadJSON, cc); err != nil {
			log.Printf("DB write error for telegram updates: %v", err)
			c.JSON(http.StatusOK, gin.H{"error": "db error"})
			return
		}

		// 輸入中刷新迴圈：至 forwarder 投遞完成（StopTyping）或 90 秒上限
		messenger.StartTelegramTyping(msgId, chatIDStr)

		// 4. Workspace Logging
		if attachment != nil {
			_, err = db.Exec(c.Request.Context(),
				"INSERT INTO file_workspace_log (local_path, user_id) VALUES ($1, $2) ON CONFLICT (local_path) DO UPDATE SET last_accessed_at = NOW()",
				attachment.LocalPath, userID)
			if err != nil {
				log.Printf("Workspace log error: %v", err)
			}
		}

		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	}
}

func handleDownloadError(db *pgxpool.Pool, chatID string, err error) {
	log.Printf("Download failed: %v", err)
	errMsg := "下載失敗"
	if err.Error() == "檔案大小超過 10MB 限制" {
		errMsg = "檔案大小超過 10MB 限制，我現在還吞不下這麼大的東西..."
	}
	messenger.SendReply(db, "telegram", chatID, errMsg)
}

func extractFirstFrame(inputPath, outputPath string) error {
	cmd := exec.Command("ffmpeg", "-i", inputPath, "-frames:v", "1", "-update", "1", outputPath, "-y")
	return cmd.Run()
}

func convertHeifToJpg(inputPath, outputPath string) error {
	cmd := exec.Command("vips", "copy", inputPath, outputPath)
	return cmd.Run()
}

func isGzipped(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	buf := make([]byte, 2)
	_, err = f.Read(buf)
	if err != nil {
		return false
	}
	// Magic bytes for GZIP: 1F 8B
	return buf[0] == 0x1f && buf[1] == 0x8b
}

func downloadTelegramFile(ctx context.Context, userID, fileID, fileName, mimeType string, fileSize int64) (*model.Attachment, error) {
	// Size limit check (10MB)
	if fileSize > 10*1024*1024 {
		return nil, fmt.Errorf("檔案大小超過 10MB 限制")
	}

	botToken := os.Getenv("TELEGRAM_BOT_TOKEN")
	if botToken == "" {
		return nil, fmt.Errorf("TELEGRAM_BOT_TOKEN not set")
	}

	// 1. Get file path from Telegram
	getFilePathURL := fmt.Sprintf("https://api.telegram.org/bot%s/getFile?file_id=%s", botToken, fileID)
	getCtx, getCancel := context.WithTimeout(ctx, 5*time.Second)
	defer getCancel()
	getReq, err := http.NewRequestWithContext(getCtx, "GET", getFilePathURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var getFileResp struct {
		OK     bool `json:"ok"`
		Result struct {
			FilePath string `json:"file_path"`
			FileSize int64  `json:"file_size"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&getFileResp); err != nil {
		return nil, err
	}
	if !getFileResp.OK {
		return nil, fmt.Errorf("telegram getFile error")
	}

	// Re-check size if not provided initially
	if fileSize == 0 {
		fileSize = getFileResp.Result.FileSize
	}
	if fileSize > 10*1024*1024 {
		return nil, fmt.Errorf("檔案大小超過 10MB 限制")
	}

	// 2. Download the file
	downloadURL := fmt.Sprintf("https://api.telegram.org/file/bot%s/%s", botToken, getFileResp.Result.FilePath)

	// Create context with 4s timeout as per NF-01
	downloadCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(downloadCtx, "GET", downloadURL, nil)
	if err != nil {
		return nil, err
	}

	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download error: %s", resp.Status)
	}

	// 3. Save to workspace
	// Sanitize file name to prevent path traversal
	safeFileName := filepath.Base(fileName)
	timestamp := time.Now().Unix()
	localDir := filepath.Join("/workspace/uploads", userID)
	if err := os.MkdirAll(localDir, 0755); err != nil {
		return nil, err
	}

	localPath := filepath.Join(localDir, fmt.Sprintf("%d_%s", timestamp, safeFileName))
	out, err := os.Create(localPath)
	if err != nil {
		return nil, err
	}
	defer out.Close()

	_, err = io.Copy(out, resp.Body)
	if err != nil {
		return nil, err
	}

	return &model.Attachment{
		FileID:    fileID,
		FileName:  fileName,
		MimeType:  mimeType,
		SizeBytes: fileSize,
		LocalPath: localPath,
	}, nil
}

// ---------------------------------------------------------------------------
// Inline Keyboard 按鈕點擊（reply-quick-options）
// ---------------------------------------------------------------------------

// 同一則 bot 訊息的按鈕只認第一次點擊：移除按鈕的 API 呼叫前若連點，第二次在此被擋下。
// in-memory 即可：gateway 單一行程；重啟後按鈕早已移除，遺失 registry 無影響。
var (
	callbackClaimMu sync.Mutex
	callbackClaims  = map[string]time.Time{}
)

const callbackClaimTTL = 10 * time.Minute

func claimCallbackMessage(chatID int64, messageID int) bool {
	key := fmt.Sprintf("%d:%d", chatID, messageID)
	now := time.Now()
	callbackClaimMu.Lock()
	defer callbackClaimMu.Unlock()
	for k, t := range callbackClaims {
		if now.Sub(t) > callbackClaimTTL {
			delete(callbackClaims, k)
		}
	}
	if _, taken := callbackClaims[key]; taken {
		return false
	}
	callbackClaims[key] = now
	return true
}

// callbackToMessage 處理按鈕點擊：一律 answerCallbackQuery（否則按鈕持續轉圈）；
// 僅已知使用者、首次點擊才移除按鈕並轉成文字訊息。陌生人／未知 chat 不處理也不回覆。
func callbackToMessage(ctx context.Context, db *pgxpool.Pool, cq *telegramCallbackQuery) (*telegramMessage, bool) {
	go messenger.AnswerTelegramCallback(cq.ID)

	if cq.Message == nil || cq.Data == "" {
		return nil, false
	}
	chatID := cq.Message.Chat.ID
	var role string
	err := db.QueryRow(ctx,
		"SELECT u.role FROM users u JOIN telegram_accounts ta ON u.id = ta.user_id WHERE ta.chat_id = $1",
		strconv.FormatInt(chatID, 10)).Scan(&role)
	if err != nil || role == "stranger" {
		log.Printf("Telegram: callback from unknown chat %d ignored", chatID)
		return nil, false
	}
	if !claimCallbackMessage(chatID, cq.Message.MessageID) {
		log.Printf("Telegram: duplicate callback on message %d ignored", cq.Message.MessageID)
		return nil, false
	}
	go messenger.RemoveTelegramInlineKeyboard(strconv.FormatInt(chatID, 10), cq.Message.MessageID)

	msg := &telegramMessage{MessageID: cq.Message.MessageID, Text: cq.Data}
	msg.From.ID = cq.From.ID
	msg.Chat.ID = chatID
	return msg, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type telegramEntity struct {
	Type   string `json:"type"` // mention / text_mention / bot_command …
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	User   *struct {
		ID int64 `json:"id"`
	} `json:"user"`
}

// telegramAddressesBot：群組訊息是否在叫 Cindy（@bot、/cmd@bot、text_mention、回覆 Cindy、提到名字）。
func telegramAddressesBot(m *telegramMessage) bool {
	text := firstNonEmpty(m.Text, m.Caption)
	if mentionsCindyByName(text) {
		return true
	}
	botID, botUser := messenger.TelegramBotInfo()
	if m.ReplyToMessage != nil && m.ReplyToMessage.From != nil && botID != 0 && m.ReplyToMessage.From.ID == botID {
		return true
	}
	if botUser != "" && strings.Contains(strings.ToLower(text), "@"+strings.ToLower(botUser)) {
		return true
	}
	for _, e := range append(append([]telegramEntity{}, m.Entities...), m.CaptionEntities...) {
		if e.Type == "text_mention" && e.User != nil && botID != 0 && e.User.ID == botID {
			return true
		}
	}
	return false
}

// telegramBotMentionSpans：text 裡點名 bot 的 entity（@bot 的 mention、指向 bot 的 text_mention）。
func telegramBotMentionSpans(text string, ents []telegramEntity) []mentionSpan {
	botID, botUser := messenger.TelegramBotInfo()
	u := utf16.Encode([]rune(text))
	var spans []mentionSpan
	for _, e := range ents {
		switch {
		case e.Type == "text_mention" && e.User != nil && botID != 0 && e.User.ID == botID:
			spans = append(spans, mentionSpan{Offset: e.Offset, Length: e.Length})
		case e.Type == "mention" && botUser != "" && e.Offset >= 0 && e.Length > 0 && e.Offset+e.Length <= len(u) &&
			strings.EqualFold(string(utf16.Decode(u[e.Offset:e.Offset+e.Length])), "@"+botUser):
			spans = append(spans, mentionSpan{Offset: e.Offset, Length: e.Length})
		}
	}
	return spans
}

// telegramPlaceholder：非文字訊息在旁聽脈絡中的佔位描述。
func telegramPlaceholder(m *telegramMessage) string {
	switch {
	case len(m.Photo) > 0:
		return "[圖片]"
	case m.Voice != nil:
		return "[語音]"
	case m.Sticker != nil:
		return "[貼圖]"
	case m.Video != nil:
		return "[影片]"
	case m.Document != nil:
		return "[檔案]"
	}
	return ""
}
