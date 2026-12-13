package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"omni-agent/gateway/internal/model"
)

// ConfirmOnly 要從 chatCtx 帶進 payload（brain 靠它判斷能否靜默收尾）；一般訊息不出現這個欄位。
func TestApplyConfirmOnly(t *testing.T) {
	var m model.StandardMessage
	(&chatCtx{Kind: "group", ConfirmOnly: true}).apply(&m)
	b, _ := json.Marshal(m)
	if !strings.Contains(string(b), `"confirm_only":true`) {
		t.Errorf("confirm-only message payload missing flag: %s", b)
	}

	var n model.StandardMessage
	(&chatCtx{Kind: "group"}).apply(&n)
	b, _ = json.Marshal(n)
	if strings.Contains(string(b), "confirm_only") {
		t.Errorf("ordinary message payload must omit confirm_only: %s", b)
	}
}
