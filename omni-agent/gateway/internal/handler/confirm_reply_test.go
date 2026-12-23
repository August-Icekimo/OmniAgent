package handler

import "testing"

func TestIsConfirmReply(t *testing.T) {
	yes := []string{"好", "好！", " OK ", "取消", "不用了", "Yes."}
	no := []string{"不好", "好像怪怪的", "好的我等等再看", "@OmniAgent_Cindy 自我介紹", "", "好？", "取消?", "ok?", "好❓", "好❔", "取消⁉️", "@CindyLee 好", "@❤️ 好", "@老公 可以"}
	for _, s := range yes {
		if !isConfirmReply(s) {
			t.Errorf("%q should be a confirm reply", s)
		}
	}
	for _, s := range no {
		if isConfirmReply(s) {
			t.Errorf("%q must not be a confirm reply", s)
		}
	}
}
