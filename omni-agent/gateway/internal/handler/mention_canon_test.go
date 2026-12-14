package handler

import "testing"

func TestCanonicalizeMentions(t *testing.T) {
	cases := []struct {
		name, text string
		spans      []mentionSpan
		requireAt  bool
		want       string
	}{
		{"line 中文顯示名", "@辛蒂 好", []mentionSpan{{0, 3}}, true, "@Cindy 好"},
		{"顯示名含空白", "@Omni Agent 取消", []mentionSpan{{0, 11}}, true, "@Cindy 取消"},
		{"無空白", "@辛蒂好", []mentionSpan{{0, 3}}, true, "@Cindy好"},
		{"無空白接英文確認詞要補空白", "@辛蒂ok", []mentionSpan{{0, 3}}, true, "@Cindy ok"},
		{"text_mention 接英數也補空白", "辛蒂yes", []mentionSpan{{0, 2}}, false, "@Cindy yes"},
		{"前面有 emoji（UTF-16 代理對）", "😀@辛蒂 好", []mentionSpan{{2, 3}}, true, "😀@Cindy 好"},
		{"兩個點名由後往前換", "@辛蒂 @辛蒂 好", []mentionSpan{{0, 3}, {4, 3}}, true, "@Cindy @Cindy 好"},
		{"span 不是 @ 開頭則不動", "嗨 @辛蒂 好", []mentionSpan{{0, 3}}, true, "嗨 @辛蒂 好"},
		{"text_mention 不需要 @", "辛蒂 好", []mentionSpan{{0, 2}}, false, "@Cindy 好"},
		{"超出範圍略過", "@辛蒂", []mentionSpan{{0, 9}}, true, "@辛蒂"},
		{"非 @ 開頭的 span 略過、合法的照換", "@辛蒂 好", []mentionSpan{{0, 3}, {1, 3}}, true, "@Cindy 好"},
		{"重疊只換一個、不 panic", "辛蒂 好", []mentionSpan{{0, 2}, {1, 2}}, false, "辛@Cindy好"},
		{"沒有 span", "@老公 可以", nil, true, "@老公 可以"},
	}
	for _, c := range cases {
		if got := canonicalizeMentions(c.text, c.spans, c.requireAt); got != c.want {
			t.Errorf("%s: canonicalizeMentions(%q) = %q, want %q", c.name, c.text, got, c.want)
		}
	}
}
