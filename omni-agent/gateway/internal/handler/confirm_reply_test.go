package handler

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// 案例與 brain 共用（repo 根目錄 test_confirm_cases.py 讀同一份），避免兩邊的規則各改各的。
func TestIsConfirmReply(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/confirm_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Text    string `json:"text"`
		Gateway *bool  `json:"gateway"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var all strings.Builder
	for _, c := range cases {
		if c.Gateway == nil {
			t.Fatalf("%q: missing gateway field", c.Text)
		}
		seen[c.Text] = true
		all.WriteString(c.Text)
		if got := isConfirmReply(c.Text); got != *c.Gateway {
			t.Errorf("isConfirmReply(%q) = %v, want %v", c.Text, got, *c.Gateway)
		}
	}
	// 新增確認詞或問號時，案例檔也要補，brain 那邊沒跟上才會被測出來
	for w := range confirmWords {
		if !seen[w] {
			t.Errorf("confirm word %q missing from confirm_cases.json", w)
		}
	}
	for _, q := range questionMarks {
		if !strings.ContainsRune(all.String(), q) {
			t.Errorf("question mark %q missing from confirm_cases.json", q)
		}
	}
}
