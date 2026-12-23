package messenger

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestMarkdownToTelegramHTML(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"粗體", "**明天** 3.5 度 (偏冷)!", "<b>明天</b> 3.5 度 (偏冷)!"},
		{"粗體緊貼中文", "請看**重點：**這裡", "請看<b>重點：</b>這裡"},
		{"斜體與刪除線", "*斜體* _也是_ ~~刪掉~~", "<i>斜體</i> <i>也是</i> <s>刪掉</s>"},
		{"粗斜體", "***重要***", "<b><i>重要</i></b>"},
		{"巢狀", "**a *b* c**", "<b>a <i>b</i> c</b>"},
		{"巢狀同時結尾", "**a *b***", "<b>a <i>b</i></b>"},
		{"跳脫 HTML", "a<b & c>d", "a&lt;b &amp; c&gt;d"},
		{"底線與乘號不動", "a_b_c 2*3*4 x**2 + y**2 __init__", "a_b_c 2*3*4 x**2 + y**2 __init__"},
		{"萬用字元不動", "*.go,*.py 和 src/*/x*", "*.go,*.py 和 src/*/x*"},
		{"沒閉合", "**沒關 `也沒關", "**沒關 `也沒關"},
		{"行內程式碼不解析", "`a**b**<c>`", "<code>a**b**&lt;c&gt;</code>"},
		{"粗體裡的程式碼要拆開", "**用 `ls` 看**", "<b>用 </b><code>ls</code><b> 看</b>"},
		{"連結", "[標題 **粗**](https://x.com/a_b?c=1&d=2)", `<a href="https://x.com/a_b?c=1&amp;d=2">標題 粗</a>`},
		{"連結網址含括號", "[w](https://x.com/A_(b))。", `<a href="https://x.com/A_(b)">w</a>。`},
		{"非 http 連結不轉", "[x](javascript:alert)", "[x](javascript:alert)"},
		{"網址引號跳脫", `[x](https://x.com/"onclick)`, `<a href="https://x.com/&quot;onclick">x</a>`},
		{"裸網址底線", "看 https://x.com/_a_b_/c_d_ 喔", "看 https://x.com/_a_b_/c_d_ 喔"},
		{"粗體包裸網址", "**https://x.com/a_b**", "<b>https://x.com/a_b</b>"},
		{"標題", "## 今天 **重點**", "<b>今天 重點</b>"},
		{"hashtag 不是標題", "#晚餐", "#晚餐"},
		{"清單", "- 一\n  * **二**\n1. 三\n- [ ] 待辦\n- [x] 完成", "• 一\n  • <b>二</b>\n1. 三\n☐ 待辦\n☑ 完成"},
		{"分隔線", "a\n---\nb", "a\n———\nb"},
		{"引用", "> 第一行\n> **二**\n後面", "<blockquote>第一行\n<b>二</b></blockquote>\n後面"},
		{"大於不是引用", ">5 度", "&gt;5 度"},
		{"程式碼區塊", "```go\nif a < b { **x** }\n```\n完", "<pre><code class=\"language-go\">if a &lt; b { **x** }</code></pre>\n完"},
		{"沒關的程式碼區塊", "```\nabc", "<pre>abc</pre>"},
		{"表格", "| 日 | 溫 |\n|---|:-:|\n| 一 | **20** |\n後", "<b>日 ｜ 溫</b>\n一 ｜ <b>20</b>\n後"},
		{"跳脫字元", `\*不是斜體\*`, "*不是斜體*"},
		{"頁尾不動", "好\n\n— gpt-6.2-sol · 3%", "好\n\n— gpt-6.2-sol · 3%"},
	}
	for _, c := range cases {
		if got := markdownToTelegramHTML(c.in); got != c.want {
			t.Errorf("%s\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

var anyTagRe = regexp.MustCompile(`<(/?)([a-z0-9]+)[^>]*>`)

func assertBalanced(t *testing.T, html string) {
	t.Helper()
	var st []string
	for _, m := range anyTagRe.FindAllStringSubmatch(html, -1) {
		if m[1] == "" {
			st = append(st, m[2])
		} else if len(st) == 0 || st[len(st)-1] != m[2] {
			t.Fatalf("unbalanced tags: %.200q", html)
		} else {
			st = st[:len(st)-1]
		}
	}
	if len(st) > 0 {
		t.Fatalf("unclosed %v: %.200q", st, html)
	}
}

func TestTelegramChunks(t *testing.T) {
	// 純文字不帶 parse_mode（含需要跳脫的符號）
	if c := telegramChunks("a<b & 你好", 4000); len(c) != 1 || c[0].HTML != "" || c[0].Plain != "a<b & 你好" {
		t.Fatalf("plain text should stay plain: %+v", c)
	}
	// 程式碼區塊跨段：每段都是完整的 <pre>
	long := "**開頭**\n```py\n" + strings.Repeat("print('你好 😀')\n", 600) + "```\n**結尾**"
	cs := telegramChunks(long, 4000)
	if len(cs) < 3 {
		t.Fatalf("want ≥3 chunks, got %d", len(cs))
	}
	for i, c := range cs {
		assertBalanced(t, c.HTML)
		if utf16Len(c.Plain) > 4000 || !strings.Contains(c.HTML, `<pre><code class="language-py">`) {
			t.Fatalf("chunk %d bad: %.80q", i, c.HTML)
		}
	}
	if !strings.HasSuffix(cs[len(cs)-1].HTML, "<b>結尾</b>") {
		t.Fatal("text after the code block should be formatted again")
	}
	// 單行超長照樣硬切、內容不掉
	one := strings.Repeat("字", 9000)
	joined := ""
	for _, c := range telegramChunks(one, 4000) {
		joined += c.Plain
	}
	if joined != one {
		t.Fatal("long single line lost content")
	}
}

// 符號大量堆疊不能卡住投遞迴圈：超過掃描量上限就改送純文字。
func TestTelegramFormatBounded(t *testing.T) {
	toks := []string{"*a", "**a ", "_h", "[", "[a](", "`", "~~x ", "***a *b ", "http://a_ ", "*a[[", "**a[a](", "*a **b ~~c _d "}
	for _, x := range toks {
		for _, y := range toks {
			for _, in := range []string{
				strings.Repeat(x+y, telegramChunkSize/len(x+y)),
				strings.Repeat(x, telegramChunkSize/2/len(x)) + strings.Repeat(y, telegramChunkSize/2/len(y)),
			} {
				st := time.Now()
				assertBalanced(t, markdownToTelegramHTML(in))
				if d := time.Since(st); d > time.Second {
					t.Fatalf("too slow (%v): %q %q", d, x, y)
				}
			}
		}
	}
}

func FuzzTelegramHTML(f *testing.F) {
	for _, s := range []string{"**a `b` *c***", "> - **x\n```\n|a|b|\n|---|---|", "[a](https://x.com/\"<>)_b_", "~~*a~~*", "\\"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > telegramChunkSize { // 實際上一段最多就這麼長
			return
		}
		s = strings.ToValidUTF8(s, "")
		assertBalanced(t, markdownToTelegramHTML(s))
		assertBalanced(t, strings.NewReplacer("<br>", "", "<hr/>", "").Replace(telegramRichHTML(s)))
	})
}

func TestTelegramFallbackToPlain(t *testing.T) {
	var got []map[string]any
	status := http.StatusBadRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		got = append(got, p)
		if p["parse_mode"] != nil {
			w.WriteHeader(status)
		}
	}))
	defer srv.Close()

	opts := &SendOptions{QuickReplies: confirmOpts}
	if err := postTelegramPayloads(srv.URL, buildTelegramPayloads("1", "**好**", opts)); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0]["text"] != "<b>好</b>" || got[1]["text"] != "**好**" || got[1]["parse_mode"] != nil || got[1]["reply_markup"] == nil {
		t.Fatalf("fallback wrong: %v", got)
	}
	if _, leaked := got[0][plainTextKey]; leaked {
		t.Fatal("internal key leaked to Telegram")
	}
	// 非 400（例如 429）不重送，交給 forwarder 的重試
	got, status = nil, http.StatusTooManyRequests
	if err := postTelegramPayloads(srv.URL, buildTelegramPayloads("1", "**好**", nil)); err == nil || len(got) != 1 {
		t.Fatalf("429 must not trigger plain resend: err=%v n=%d", err, len(got))
	}
}

func TestTelegramRichHTML(t *testing.T) {
	if telegramRichHTML("**沒有** 表格 a|b") != "" {
		t.Fatal("only replies with tables use rich messages")
	}
	in := "# 標題\n\n看 **這個**\n- 一\n  - 二\n\n| 日 | 溫 | 註 |\n|---|:-:|--:|\n| <一> | **20** |\n| a \\| b | `x` | y | z |\n\n```py\na < b\n```\n> 引\n> 用\n\n— 頁尾"
	want := "<h3>標題</h3><p>看 <b>這個</b><br>• 一<br>&nbsp;&nbsp;• 二</p>" +
		`<table bordered striped><tr><th align="left">日</th><th align="center">溫</th><th align="right">註</th></tr>` +
		`<tr><td align="left">&lt;一&gt;</td><td align="center"><b>20</b></td><td align="right"></td></tr>` +
		`<tr><td align="left">a | b</td><td align="center"><code>x</code></td><td align="right">y | z</td></tr></table>` +
		`<pre><code class="language-py">a &lt; b</code></pre><blockquote>引<br>用</blockquote><p>— 頁尾</p>`
	if got := telegramRichHTML(in); got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	// 模型輸出的 HTML 不能變成按鈕或媒體
	if got := telegramRichHTML("|a|b|\n|-|-|\n|<tg-button data=\"x\">|![](https://x.com/a.jpg)|"); strings.Contains(got, "<tg-") || strings.Contains(got, "<img") {
		t.Fatalf("raw HTML leaked: %s", got)
	}
	if telegramRichHTML("|a|b|\n|-|-|\n"+strings.Repeat("|1|2|\n", tgRichMaxBlocks+1)) != "" {
		t.Fatal("oversized table must fall back")
	}
}

func TestDeliverTelegramRichFallback(t *testing.T) {
	var calls []string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.URL.Path)
		if r.URL.Path == "/sendRichMessage" {
			if !strings.Contains(string(b), "reply_markup") || !strings.Contains(string(b), "reply_parameters") {
				t.Errorf("rich payload missing options: %s", b)
			}
			w.WriteHeader(status)
		}
	}))
	defer srv.Close()
	opts := &SendOptions{QuickReplies: confirmOpts, ReplyToMessageID: "7"}
	table := "|a|b|\n|-|-|\n|1|2|"
	for _, c := range []struct {
		status  int
		text    string
		want    string
		wantErr bool
	}{
		{200, table, "/sendRichMessage", false},
		{400, table, "/sendRichMessage /sendMessage", false},
		{404, table, "/sendRichMessage /sendMessage", false},
		{429, table, "/sendRichMessage", true},
		{500, table, "/sendRichMessage", true},
		{200, "**好**", "/sendMessage", false},
	} {
		calls, status = nil, c.status
		err := deliverTelegram(srv.URL+"/", "1", c.text, opts)
		if got := strings.Join(calls, " "); got != c.want || (err != nil) != c.wantErr {
			t.Errorf("status %d: calls %q err %v", c.status, got, err)
		}
	}
}
