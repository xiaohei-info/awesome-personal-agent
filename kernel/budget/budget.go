// Package budget 是调用模型前的资料预算与裁剪（设计 §8.4、§9.3）。账本里的原文不截断：
// 裁剪只发生在组织一次模型调用时，结果只用于这一次调用，不回写任何来源事件、事项或账本字段。
// 入站流水线、判断级联与简报的来源原文文件都经这里裁剪，裁剪量用 Trace 留痕。
package budget

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// 裁剪方式（Trace.Mode）。
const (
	ModeNone          = "none"            // 未超预算，原样送出
	ModeQuote         = "quote_dropped"   // 省略正文尾部的引用回复后已在预算内
	ModeHeadTail      = "head_tail"       // 单段正文：留开头 3/4 与结尾 1/4，中间写明省略的字符数
	ModeNewest        = "newest_messages" // 聚合消息：从最新一条往前整条保留，更早的整条省略
	ProposalBodyChars = 4000              // 事项正文的字符上限（§9.3）
)

// Source 是一次调用的资料：Body 是正文，Quote 是正文尾部引用的往来邮件（超预算时最先整段省略），
// Messages 是聚合事件的消息（每条一个整体，旧在前；MessagesLabel 非空时作为它们的标题行），
// Suffix 是随资料附上的短段（如收件人、链接），不被裁剪，但计入预算。
type Source struct {
	Body          string
	Quote         string
	Messages      []string
	MessagesLabel string
	Suffix        string
}

// Trace 是一次裁剪的留痕：实际送出的字符数、裁剪前的字符数与方式。
type Trace struct {
	Sent     int    `json:"sent_chars"`
	Original int    `json:"original_chars"`
	Mode     string `json:"mode"`
}

// Result 是裁剪后要送出的资料及其留痕。
type Result struct {
	Text string
	Trace
}

func count(s string) int { return utf8.RuneCountInString(s) }

func headTailMarker(n int) string {
	return fmt.Sprintf(domain.T("\n[省略 %d 个字符]\n", "\n[%d characters omitted]\n"), n)
}

func messagesMarker(n int) string {
	return fmt.Sprintf(domain.T("[省略更早的 %d 条消息]", "[%d earlier messages omitted]"), n)
}

func quoteMarker(n int) string {
	return fmt.Sprintf(domain.T("[省略引用的往来邮件 %d 个字符]", "[%d characters of quoted earlier mail omitted]"), n)
}

// join 按送出时的顺序拼出完整资料：正文（含引用）、消息标题与各条消息各占一行、短段另起一段。
func join(body string, msgs []string, label, suffix string) string {
	parts := make([]string, 0, len(msgs)+2)
	if body != "" {
		parts = append(parts, body)
	}
	if len(msgs) > 0 && label != "" {
		parts = append(parts, label)
	}
	parts = append(parts, msgs...)
	out := strings.Join(parts, "\n")
	if suffix != "" {
		out = strings.TrimSpace(out + "\n\n" + suffix)
	}
	return strings.TrimSpace(out)
}

// withQuote 把引用接在正文后面。
func withQuote(body, quote string) string {
	if quote == "" {
		return body
	}
	return strings.TrimSpace(body + "\n" + quote)
}

// Fit 把资料裁到 max 个字符以内（max 不大于 0 表示不设预算）。先于它的外发范围裁剪由调用方完成。
// 超预算时先整段省略引用的往来邮件，仍超再按单段或聚合消息的规则裁正文。
func Fit(s Source, max int) Result {
	s.Body, s.Quote, s.Suffix = strings.TrimSpace(s.Body), strings.TrimSpace(s.Quote), strings.TrimSpace(s.Suffix)
	full := join(withQuote(s.Body, s.Quote), s.Messages, s.MessagesLabel, s.Suffix)
	orig := count(full)
	if max <= 0 || orig <= max {
		return Result{full, Trace{orig, orig, ModeNone}}
	}
	if s.Quote != "" {
		s.Body = withQuote(s.Body, quoteMarker(count(s.Quote)))
		if t := join(s.Body, s.Messages, s.MessagesLabel, s.Suffix); count(t) <= max {
			return Result{t, Trace{count(t), orig, ModeQuote}}
		}
	}
	// 短段不裁，先从预算里扣掉；留出至少四分之一给资料本身，免得短段把资料挤没。
	room := max
	if s.Suffix != "" {
		room = max - count(s.Suffix) - 2
	}
	room = max4(room, max/4)
	var text, mode string
	if len(s.Messages) > 0 {
		msgs := s.Messages
		if s.MessagesLabel != "" { // 标题行随消息一起计入，放在保留下来的消息前面
			room -= count(s.MessagesLabel) + 1
		}
		text, mode = fitMessages(s.Body, msgs, s.MessagesLabel, max4(room, 1)), ModeNewest
	} else {
		text, mode = headTail(s.Body, room), ModeHeadTail
	}
	if s.Suffix != "" {
		text = strings.TrimSpace(text + "\n\n" + s.Suffix)
	}
	return Result{text, Trace{count(text), orig, mode}}
}

func max4(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// headTail 单段裁剪：保留的字符里开头占 3/4、结尾占 1/4，省略行本身也计入预算，所以总长不超过 max。
func headTail(s string, max int) string {
	r := []rune(s)
	n := len(r)
	if n <= max {
		return s
	}
	keep := max - count(headTailMarker(n)) // 省略数不会比 n 多一位，这个上界保证总长不超
	if keep < 0 {
		keep = 0
	}
	head := keep * 3 / 4
	tail := keep - head
	return string(r[:head]) + headTailMarker(n-keep) + string(r[n-tail:])
}

// fitMessages 聚合消息：正文头部（至多占一半）照单段规则裁，消息从最新一条往前整条保留，放不下的更早的整条省略并写明条数。
// 最新一条单条就放不下时仍要送它：按单段规则裁这一条，不能一条都不送。
func fitMessages(body string, msgs []string, label string, max int) string {
	if count(body) > max/2 {
		body = headTail(body, max/2)
	}
	left := max - count(body)
	if body != "" {
		left-- // 与后面内容之间的换行
	}
	// 为省略行预留位置：条数至多 len(msgs) 位数。
	left -= count(messagesMarker(len(msgs))) + 1
	var keep []string
	for i := len(msgs) - 1; i >= 0; i-- {
		need := count(msgs[i]) + 1
		if need > left {
			if len(keep) == 0 {
				keep = append(keep, headTail(msgs[i], max4(left-1, 1)))
				return compose(body, label, msgs[:i], keep)
			}
			return compose(body, label, msgs[:i+1], keep)
		}
		left -= need
		keep = append(keep, msgs[i])
	}
	return compose(body, label, nil, keep)
}

// compose 把正文、消息标题、省略行与保留的消息（keep 是新到旧）按原顺序拼起来；dropped 是被省略的更早的消息。
func compose(body, label string, dropped, keep []string) string {
	var lines []string
	if body != "" {
		lines = append(lines, body)
	}
	if label != "" {
		lines = append(lines, label)
	}
	if len(dropped) > 0 {
		lines = append(lines, messagesMarker(len(dropped)))
	}
	for i := len(keep) - 1; i >= 0; i-- {
		lines = append(lines, keep[i])
	}
	return strings.Join(lines, "\n")
}

// ProposalBody 是建议事项的正文（§9.3）：来源原文不超过 4000 个字符时原样写入，超过时只写前 4000 个字符，
// 末尾注明"原文较长"并链到来源原文页。来源对象更新刷新事项正文时用同一条规则。账本里的原文不受影响。
func ProposalBody(detail, event string) string {
	if len(detail) <= ProposalBodyChars || count(detail) <= ProposalBodyChars {
		return detail
	}
	r := []rune(detail)
	return string(r[:ProposalBodyChars]) + fmt.Sprintf(domain.T("\n\n（原文较长，这里只写前 %d 个字符，完整原文见[来源原文页](/sources/events/%s)）", "\n\n(The original is long; only the first %d characters are here. See the full text on the [source event page](/sources/events/%s).)"), ProposalBodyChars, event)
}
