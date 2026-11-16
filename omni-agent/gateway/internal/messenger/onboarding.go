package messenger

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// family-onboarding：admin 通知與陌生人 profile 取得所需的平台 API。

// TelegramButton 為 Inline Keyboard 單一按鈕（callback_data ≤ 64 bytes）。
type TelegramButton struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// TelegramKeyboard 以「每列一組按鈕」組成 reply_markup；nil/空 = 無按鈕。
func TelegramKeyboard(rows [][]TelegramButton) map[string]any {
	if len(rows) == 0 {
		return map[string]any{"inline_keyboard": [][]TelegramButton{}}
	}
	return map[string]any{"inline_keyboard": rows}
}

// SendTelegramRich 送一則訊息（有 photoURL 則 sendPhoto＋caption），可帶 reply_markup，
// 回傳 message_id 供後續回覆比對（改名流程）。純文字、不設 parse_mode（避免名稱含 Markdown 字元出錯）。
func SendTelegramRich(chatID, text, photoURL string, markup map[string]any) (int, error) {
	method := "sendMessage"
	payload := map[string]any{"chat_id": chatID}
	if photoURL != "" {
		method = "sendPhoto"
		payload["photo"] = photoURL
		payload["caption"] = text
	} else {
		payload["text"] = text
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	id, err := postTelegramForMessageID(method, payload)
	if err != nil && photoURL != "" {
		// 大頭貼 URL 抓不到時退回純文字，通知不能因為圖片掉。
		return SendTelegramRich(chatID, text, "", markup)
	}
	return id, err
}

// EditTelegramKeyboard 替換某則訊息的按鈕（空 rows = 移除）。best-effort。
func EditTelegramKeyboard(chatID string, messageID int, rows [][]TelegramButton) error {
	return postTelegramAPI("editMessageReplyMarkup", map[string]any{
		"chat_id":      chatID,
		"message_id":   messageID,
		"reply_markup": TelegramKeyboard(rows),
	})
}

func postTelegramForMessageID(method string, payload map[string]any) (int, error) {
	token := os.Getenv("TELEGRAM_BOT_TOKEN")
	if token == "" {
		return 0, fmt.Errorf("TELEGRAM_BOT_TOKEN not set")
	}
	body, _ := json.Marshal(payload)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Post(fmt.Sprintf("https://api.telegram.org/bot%s/%s", token, method),
		"application/json", bytes.NewBuffer(body))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s status %d: %s", method, resp.StatusCode, raw)
	}
	var out struct {
		Result struct {
			MessageID int `json:"message_id"`
		} `json:"result"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Result.MessageID, nil
}

// LineProfile 為 LINE Profile API 回應（1:1 好友）。
type LineProfile struct {
	DisplayName   string `json:"displayName"`
	PictureURL    string `json:"pictureUrl"`
	StatusMessage string `json:"statusMessage"`
	Language      string `json:"language"`
}

// FetchLineProfile 取 LINE 使用者 profile（GET /v2/bot/profile/{userId}）。
func FetchLineProfile(lineID string) (*LineProfile, error) {
	return fetchLineJSON[LineProfile]("https://api.line.me/v2/bot/profile/" + lineID)
}

func fetchLineJSON[T any](url string) (*T, error) {
	token := os.Getenv("LINE_CHANNEL_ACCESS_TOKEN")
	if token == "" {
		return nil, fmt.Errorf("LINE_CHANNEL_ACCESS_TOKEN not set")
	}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LINE GET %s status %d: %s", url, resp.StatusCode, raw)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// EditTelegramText 原地替換訊息文字與按鈕（/members 導覽用，避免洗版）。
func EditTelegramText(chatID string, messageID int, text string, rows [][]TelegramButton) error {
	return postTelegramAPI("editMessageText", map[string]any{
		"chat_id":      chatID,
		"message_id":   messageID,
		"text":         text,
		"reply_markup": TelegramKeyboard(rows),
	})
}
