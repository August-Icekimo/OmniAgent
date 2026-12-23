package messenger

// Telegram 回覆格式（telegram-markdown-rendering）：模型輸出的 Markdown → Telegram HTML（parse_mode=HTML）。
//
// sendMessage 只支援行內格式、程式碼與引用，沒有標題／清單／表格：標題轉粗體、清單轉「•」、
// 表格每列一行以「｜」分欄。只轉看得準的語法，其餘原樣保留（寧可露出星號，也不要改到內容）。

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
)

// telegramTextMax：Telegram 單則上限（UTF-16 code units，以解析後的文字計）。
const telegramTextMax = 4096

// tgMaxSteps：單段轉換的掃描量上限。正常回覆遠低於此；符號大量堆疊時找配對會變成多次方成本，
// 超過就放棄格式改送純文字，不能卡住投遞迴圈。
const tgMaxSteps = 2_000_000

// tgRenderer 帶著掃描量計數；用完後所有配對都視為找不到，讓轉換立刻收尾。
type tgRenderer struct{ steps int }

func (t *tgRenderer) spend(n int) bool {
	t.steps += n
	return t.steps <= tgMaxSteps
}

var (
	tgFenceRe   = regexp.MustCompile("^\\s*(`{3,})\\s*([A-Za-z0-9_+#.-]*)[^`]*$")
	tgHeadingRe = regexp.MustCompile(`^ {0,3}#{1,6}\s+(.+?)\s*#*\s*$`)
	tgRuleRe    = regexp.MustCompile(`^ {0,3}(?:-{3,}|\*{3,}|_{3,})\s*$`)
	tgBulletRe  = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	tgTaskRe    = regexp.MustCompile(`^\[([ xX])\]\s+(.*)$`)
	tgQuoteRe   = regexp.MustCompile(`^ {0,3}>(?:\s+(.*))?$`)
	tgTableRe   = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)+\|?\s*$`)
	tgURLRe     = regexp.MustCompile("^https?://[^\\s<>\"'`*|\\\\^{}\u0080-\U0010FFFF]+")
	tgLangRe    = regexp.MustCompile(`^[A-Za-z0-9_+#.-]+$`)

	tgEscaper   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	tgAttrEsc   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	tgUnescaper = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&amp;", "&")
	tgTagRe     = regexp.MustCompile(`<[^>]*>`)
)

// telegramChunk 是一段訊息：Plain 為原文（退回純文字時用），HTML 為空表示沒有格式可套、直接送純文字。
type telegramChunk struct{ Plain, HTML string }

// telegramChunks 先依行切段再逐段轉換，標籤不會被切成兩半；跨段的程式碼區塊各段自行開合。
func telegramChunks(text string, size int) []telegramChunk {
	var out []telegramChunk
	openFence := "" // 前一段結束時還沒關的 ``` 開頭行
	for _, plain := range splitTelegramText(text, size) {
		src := plain
		if openFence != "" {
			src = openFence + "\n" + plain
		}
		html := markdownToTelegramHTML(src)
		openFence = unclosedFence(src)
		visible := tgUnescaper.Replace(tgTagRe.ReplaceAllString(html, ""))
		if html == "" || html == tgEscaper.Replace(plain) || strings.TrimSpace(visible) == "" || utf16Len(visible) > telegramTextMax {
			html = ""
		}
		out = append(out, telegramChunk{Plain: plain, HTML: html})
	}
	return out
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

// splitTelegramText 盡量在換行處切段；單行就超過上限才硬切。各段相接等於原文（切點的換行除外）。
func splitTelegramText(text string, size int) []string {
	if utf16Len(text) <= size {
		return []string{text}
	}
	var out []string
	var buf []string
	count := 0
	flush := func() {
		if s := strings.Join(buf, "\n"); strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
		buf, count = nil, 0
	}
	for _, line := range strings.Split(text, "\n") {
		n := utf16Len(line) + 1
		if len(buf) > 0 && count+n > size {
			flush()
		}
		if n > size {
			parts := chunkTextUTF16(line, size)
			out = append(out, parts[:len(parts)-1]...)
			line = parts[len(parts)-1]
			n = utf16Len(line) + 1
		}
		buf = append(buf, line)
		count += n
	}
	flush()
	if len(out) == 0 {
		return []string{text}
	}
	return out
}

func fenceCloses(line, marker string) bool {
	t := strings.TrimSpace(line)
	return len(t) >= len(marker) && strings.Trim(t, "`") == ""
}

func unclosedFence(text string) string {
	open, marker := "", ""
	for _, line := range strings.Split(text, "\n") {
		if marker != "" {
			if fenceCloses(line, marker) {
				open, marker = "", ""
			}
		} else if m := tgFenceRe.FindStringSubmatch(line); m != nil {
			open, marker = line, m[1]
		}
	}
	return open
}

// markdownToTelegramHTML 回傳空字串表示太複雜、放棄轉換。
func markdownToTelegramHTML(text string) string {
	t := &tgRenderer{}
	html := t.blocks(text)
	if t.steps > tgMaxSteps {
		return ""
	}
	return html
}

func (t *tgRenderer) blocks(text string) string {
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if m := tgFenceRe.FindStringSubmatch(line); m != nil {
			var code []string
			for i++; i < len(lines) && !fenceCloses(lines[i], m[1]); i++ {
				code = append(code, lines[i])
			}
			body := tgEscaper.Replace(strings.Join(code, "\n"))
			if strings.TrimSpace(body) == "" {
				continue
			}
			if tgLangRe.MatchString(m[2]) {
				out = append(out, `<pre><code class="language-`+m[2]+`">`+body+"</code></pre>")
			} else {
				out = append(out, "<pre>"+body+"</pre>")
			}
			continue
		}
		if strings.Contains(line, "|") && i+1 < len(lines) && tgTableRe.MatchString(lines[i+1]) {
			out = append(out, t.tableRow(line, []string{"b"}))
			for i += 2; i < len(lines) && strings.Contains(lines[i], "|"); i++ {
				out = append(out, t.tableRow(lines[i], nil))
			}
			i--
			continue
		}
		if tgQuoteRe.MatchString(line) {
			var quote []string
			for ; i < len(lines); i++ {
				m := tgQuoteRe.FindStringSubmatch(lines[i])
				if m == nil {
					break
				}
				quote = append(quote, t.blockLine(m[1]))
			}
			i--
			if body := strings.Join(quote, "\n"); strings.TrimSpace(body) != "" {
				out = append(out, "<blockquote>"+body+"</blockquote>")
			}
			continue
		}
		out = append(out, t.blockLine(line))
	}
	return strings.Join(out, "\n")
}

// blockLine 處理單行區塊語法（標題、分隔線、清單）與行內格式。
func (t *tgRenderer) blockLine(line string) string {
	if m := tgHeadingRe.FindStringSubmatch(line); m != nil {
		return "<b>" + t.renderInline([]rune(m[1]), []string{"b"}) + "</b>"
	}
	if tgRuleRe.MatchString(line) {
		return "———"
	}
	if m := tgBulletRe.FindStringSubmatch(line); m != nil {
		mark, body := "•", m[2]
		if tk := tgTaskRe.FindStringSubmatch(body); tk != nil {
			mark, body = "☐", tk[2]
			if tk[1] != " " {
				mark = "☑"
			}
		}
		return m[1] + mark + " " + t.renderInline([]rune(body), nil)
	}
	return t.renderInline([]rune(line), nil)
}

// tableCells 切出一列的儲存格（\| 是內文的直線），各自套行內格式。
func (t *tgRenderer) tableCells(line string, stack []string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimSuffix(strings.TrimPrefix(line, "|"), "|")
	cells := strings.Split(strings.ReplaceAll(line, `\|`, "\x00"), "|")
	for i, c := range cells {
		cells[i] = t.renderInline([]rune(strings.TrimSpace(strings.ReplaceAll(c, "\x00", "|"))), stack)
	}
	return cells
}

func (t *tgRenderer) tableRow(line string, stack []string) string {
	row := strings.Join(t.tableCells(line, stack), " ｜ ")
	if len(stack) > 0 && strings.TrimSpace(row) != "" {
		return openTags(stack) + row + closeTags(stack)
	}
	return row
}

func openTags(stack []string) string {
	var b strings.Builder
	for _, t := range stack {
		b.WriteString("<" + t + ">")
	}
	return b.String()
}

func closeTags(stack []string) string {
	var b strings.Builder
	for i := len(stack) - 1; i >= 0; i-- {
		b.WriteString("</" + stack[i] + ">")
	}
	return b.String()
}

func inStack(stack []string, tag string) bool {
	for _, t := range stack {
		if t == tag {
			return true
		}
	}
	return false
}

// inlineMarks：由長到短比對，*** 先於 **。
var inlineMarks = []struct {
	mark string
	tags []string
}{
	{"***", []string{"b", "i"}}, {"**", []string{"b"}}, {"~~", []string{"s"}}, {"*", []string{"i"}}, {"_", []string{"i"}},
}

// renderInline 轉換行內格式。stack 為目前已開的樣式標籤：code 不能放在其他樣式裡，遇到時先關再開。
func (t *tgRenderer) renderInline(r []rune, stack []string) string {
	var b strings.Builder
next:
	for i := 0; i < len(r); {
		c := r[i]
		switch {
		case c == '\\' && i+1 < len(r) && strings.ContainsRune("\\`*_~[]#|", r[i+1]):
			b.WriteString(tgEscaper.Replace(string(r[i+1])))
			i += 2
			continue
		case c == '`':
			n := runLen(r, i)
			if end := t.findRun(r, i+n, '`', n); end > 0 {
				if code := strings.TrimSpace(string(r[i+n : end])); code != "" {
					b.WriteString(closeTags(stack) + "<code>" + tgEscaper.Replace(code) + "</code>" + openTags(stack))
					i = end + n
					continue
				}
			}
			b.WriteString(string(r[i : i+n]))
			i += n
			continue
		case c == 'h' && (i == 0 || !isASCIIAlnum(r[i-1])):
			// 裸網址整段照抄，裡面的底線不是斜體
			if u := t.urlAt(r, i); u != "" {
				b.WriteString(tgEscaper.Replace(u))
				i += len([]rune(u))
				continue
			}
		case c == '[' || (c == '!' && i+1 < len(r) && r[i+1] == '['):
			start := i
			if c == '!' {
				start++
			}
			if label, url, end, ok := t.parseLink(r, start); ok && !inStack(stack, "a") {
				b.WriteString(`<a href="` + tgAttrEsc.Replace(url) + `">` + tgEscaper.Replace(t.stripMarks(label)) + "</a>")
				i = end
				continue
			}
		case c == '*' || c == '_' || c == '~':
			for _, m := range inlineMarks {
				mk := []rune(m.mark)
				if !hasPrefixAt(r, i, mk) || !canOpen(r, i, len(mk)) {
					continue
				}
				end := t.findClose(r, i+len(mk), mk)
				if end < 0 {
					continue
				}
				var add []string
				for _, tag := range m.tags {
					if !inStack(stack, tag) {
						add = append(add, tag)
					}
				}
				inner := append(append([]string(nil), stack...), add...)
				b.WriteString(openTags(add) + t.renderInline(r[i+len(mk):end], inner) + closeTags(add))
				i = end + len(mk)
				continue next
			}
			n := runLen(r, i)
			b.WriteString(string(r[i : i+n]))
			i += n
			continue
		}
		b.WriteString(tgEscaper.Replace(string(c)))
		i++
	}
	return b.String()
}

// urlAt：r[i] 起的裸網址，沒有則回空字串。先比對前綴，避免每個 h 都把剩下整行轉成字串。
func (t *tgRenderer) urlAt(r []rune, i int) string {
	if !hasPrefixAt(r, i, []rune("http")) || !t.spend(len(r)-i) {
		return ""
	}
	return tgURLRe.FindString(string(r[i:]))
}

func isASCIIAlnum(c rune) bool {
	return c < 0x80 && (unicode.IsLetter(c) || unicode.IsDigit(c))
}

func runLen(r []rune, i int) int {
	n := 1
	for i+n < len(r) && r[i+n] == r[i] {
		n++
	}
	return n
}

func hasPrefixAt(r []rune, i int, p []rune) bool {
	return i+len(p) <= len(r) && string(r[i:i+len(p)]) == string(p)
}

// canOpen：標記前後不能同時是英數（2*3*4、a_b_c、x**2），後面要緊接內容；
// 單一 * 與 _ 後面須是文字，避免把 *.go 之類當成斜體。
func canOpen(r []rune, i, n int) bool {
	if runLen(r, i) != n || i+n >= len(r) || unicode.IsSpace(r[i+n]) {
		return false
	}
	after := r[i+n]
	if i > 0 && isASCIIAlnum(r[i-1]) && isASCIIAlnum(after) {
		return false
	}
	if n == 1 {
		if i > 0 && (isASCIIAlnum(r[i-1]) || r[i-1] == '/' || r[i-1] == '.') {
			return false
		}
		return unicode.IsLetter(after) || unicode.IsDigit(after) || strings.ContainsRune("「『（(`*~\"“", after)
	}
	return true
}

// findClose 找對應的結尾標記；略過行內程式碼、跳脫字元與連結網址。
func (t *tgRenderer) findClose(r []rune, from int, mk []rune) int {
	for j := from; j < len(r) && t.spend(1); {
		switch {
		case r[j] == '\\':
			j += 2
			continue
		case r[j] == '`':
			n := runLen(r, j)
			if end := t.findRun(r, j+n, '`', n); end > 0 {
				j = end + n
			} else {
				j += n
			}
			continue
		case r[j] == '[':
			if _, _, end, ok := t.parseLink(r, j); ok {
				j = end
				continue
			}
		case r[j] == 'h':
			if u := t.urlAt(r, j); u != "" {
				j += len([]rune(u))
				continue
			}
		case r[j] == mk[0]:
			n := runLen(r, j)
			end := j + n
			fits := n == len(mk) || (n == 3 && len(mk) < 3) // 「***」可同時收掉內外兩層
			if j > from && fits && !unicode.IsSpace(r[j-1]) &&
				!(end < len(r) && isASCIIAlnum(r[end]) && (len(mk) == 1 || isASCIIAlnum(r[j-1]))) {
				return end - len(mk)
			}
			j = end
			continue
		}
		j++
	}
	return -1
}

func (t *tgRenderer) findRun(r []rune, from int, c rune, n int) int {
	for j := from; j < len(r) && t.spend(1); {
		if r[j] != c {
			j++
			continue
		}
		k := runLen(r, j)
		if k == n {
			return j
		}
		j += k
	}
	return -1
}

// parseLink 解析 [文字](http…)；r[i] 必須是 '['。網址內允許成對括號，其他協定不轉。
func (t *tgRenderer) parseLink(r []rune, i int) (label, url string, end int, ok bool) {
	depth, j := 0, i
	for ; j < len(r) && t.spend(1); j++ {
		if r[j] == '\\' {
			j++
			continue
		}
		if r[j] == '[' {
			depth++
		} else if r[j] == ']' {
			if depth--; depth == 0 {
				break
			}
		}
	}
	if j+1 >= len(r) || r[j] != ']' || r[j+1] != '(' {
		return
	}
	label = strings.TrimSpace(string(r[i+1 : j]))
	start := j + 2
	depth = 1
	for j = start; j < len(r) && t.spend(1); j++ {
		if r[j] == '(' {
			depth++
		} else if r[j] == ')' {
			if depth--; depth == 0 {
				break
			}
		}
	}
	if j >= len(r) || r[j] != ')' {
		return
	}
	fields := strings.Fields(string(r[start:j])) // 去掉 [x](url "title") 的 title
	if len(fields) == 0 {
		return
	}
	url = strings.Trim(fields[0], "<>")
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return
	}
	if label == "" {
		label = url
	}
	return label, url, j + 1, true
}

// stripMarks：連結文字裡的粗體／程式碼標記去掉，不再巢狀。
func (t *tgRenderer) stripMarks(s string) string {
	return tgUnescaper.Replace(tgTagRe.ReplaceAllString(t.renderInline([]rune(s), []string{"a"}), ""))
}

// --- 含表格的回覆：sendRichMessage（Bot API 10.1）---

// 官方上限：32768 字元、500 區塊（表格每列算一個）、表格 20 欄。這裡取保守值，超過就走一般訊息。
const (
	tgRichMaxText   = 16000
	tgRichMaxBlocks = 400
	tgRichMaxCols   = 20
)

// telegramRichHTML 把含表格的回覆轉成 rich message 的 HTML；沒有表格或不適合時回空字串。
// 刻意不用它的 markdown 欄位：那個格式允許夾帶 HTML 按鈕、外部媒體與公式，模型輸出不可信，這裡一律先跳脫。
func telegramRichHTML(text string) string {
	if utf16Len(text) > tgRichMaxText {
		return ""
	}
	t := &tgRenderer{}
	html, ok := t.richBlocks(text)
	if !ok || t.steps > tgMaxSteps {
		return ""
	}
	return html
}

func (t *tgRenderer) richBlocks(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	var out, para []string
	blocks, tables := 0, 0
	add := func(s string) {
		out = append(out, s)
		blocks++
	}
	flush := func() {
		if len(para) > 0 {
			add("<p>" + strings.Join(para, "<br>") + "</p>")
			para = nil
		}
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if m := tgFenceRe.FindStringSubmatch(line); m != nil {
			start := i
			for i++; i < len(lines) && !fenceCloses(lines[i], m[1]); i++ {
			}
			flush()
			if code := t.blocks(strings.Join(lines[start:min(i+1, len(lines))], "\n")); code != "" {
				add(code)
			}
			continue
		}
		if strings.Contains(line, "|") && i+1 < len(lines) && tgTableRe.MatchString(lines[i+1]) {
			flush()
			align := tableAlign(lines[i+1])
			if len(align) > tgRichMaxCols {
				return "", false
			}
			table := "<table bordered striped>" + richRow("th", t.tableCells(line, nil), align)
			for i += 2; i < len(lines) && strings.Contains(lines[i], "|"); i++ {
				table += richRow("td", t.tableCells(lines[i], nil), align)
				blocks++
			}
			i--
			tables++
			add(table + "</table>")
			continue
		}
		if tgQuoteRe.MatchString(line) {
			flush()
			var quote []string
			for ; i < len(lines); i++ {
				m := tgQuoteRe.FindStringSubmatch(lines[i])
				if m == nil {
					break
				}
				quote = append(quote, t.blockLine(m[1]))
			}
			i--
			if body := strings.Join(quote, "<br>"); strings.Trim(body, "<br> ") != "" {
				add("<blockquote>" + body + "</blockquote>")
			}
			continue
		}
		if m := tgHeadingRe.FindStringSubmatch(line); m != nil {
			flush()
			add("<h3>" + t.renderInline([]rune(m[1]), nil) + "</h3>")
			continue
		}
		if tgRuleRe.MatchString(line) {
			flush()
			add("<hr/>")
			continue
		}
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		// 清單維持「•」文字行，和一般訊息一致；行首縮排在 HTML 會被吃掉，改用 &nbsp;
		body := strings.TrimLeft(line, " \t")
		para = append(para, strings.Repeat("&nbsp;", len(line)-len(body))+t.blockLine(body))
	}
	flush()
	return strings.Join(out, ""), tables > 0 && blocks <= tgRichMaxBlocks
}

func tableAlign(sep string) []string {
	sep = strings.TrimSpace(sep)
	cols := strings.Split(strings.TrimSuffix(strings.TrimPrefix(sep, "|"), "|"), "|")
	for i, c := range cols {
		c = strings.TrimSpace(c)
		switch l, r := strings.HasPrefix(c, ":"), strings.HasSuffix(c, ":"); {
		case l && r:
			cols[i] = "center"
		case r:
			cols[i] = "right"
		default:
			cols[i] = "left"
		}
	}
	return cols
}

// richRow：欄數以分隔線那列為準；少的補空格，多的併進最後一欄，內容不丟。
func richRow(tag string, cells, align []string) string {
	if n := len(align); len(cells) > n {
		cells = append(cells[:n-1:n-1], strings.Join(cells[n-1:], " | "))
	}
	var b strings.Builder
	b.WriteString("<tr>")
	for i, a := range align {
		c := ""
		if i < len(cells) {
			c = cells[i]
		}
		b.WriteString("<" + tag + ` align="` + a + `">` + c + "</" + tag + ">")
	}
	return b.String() + "</tr>"
}
