package task

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/budget"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/summaries"
)

// rawNotice 是原文文件开头的资料声明：取 injection 包的资料外壳，不在这里另写一份（§14.10）。
func rawNotice() string { return inject.Wrap(inject.TagSource, domain.T("来源原文", "source original")).Notice }

// 简报的来源原文文件（设计 §7.3"来源原文"、§14.14）：digest 与 proposals 引用的来源事件，原文各写一个只读文件。
const (
	maxRawFileChars  = 20000  // 单个文件（含文件头）的字符上限
	maxRawTotalChars = 400000 // 全部文件合计的字符上限；超出的从最旧的条目起只留摘要

	rawModeSummaryOnly = "summary_only" // 合计超限：不写文件，条目只留摘要
	rawModeNotWritten  = "not_written"  // 外发范围是 meta、none 或未选择：不写文件
)

// RawFile 是运行目录里的一个只读来源原文文件。
type RawFile struct {
	Name string
	Text string
}

// rawMaterial 是条目里记的裁剪量：scope 是该来源对外部端点的外发范围，字符数与方式取自 budget.Trace。
type rawMaterial struct {
	Scope    string `json:"scope,omitempty"`
	Mode     string `json:"mode"`
	Sent     int    `json:"sent_chars"`
	Original int    `json:"original_chars"`
}

type rawRef struct {
	Event    string      `json:"event"`
	File     string      `json:"file,omitempty"`
	Material rawMaterial `json:"material"`
}

type digestOut struct {
	summaries.DigestEntry
	OccurredAt *time.Time `json:"occurred_at,omitempty"` // 来源事件的发生时刻，按报告时区；来源没给时不写
	Raw        []rawRef   `json:"raw,omitempty"`
}

type briefProposals struct {
	Entries       []proposalEntry
	Also          []proposalBrief
	Pending       int
	New           int
	BySource      map[string]int
	MustNotListed int
	MoreURL       string
}

// material 先给总数与没列出的条数，再给条目：读者不读完整段也知道还有多少、在哪看。
func (p briefProposals) material() Material {
	entries, also := p.Entries, p.Also
	if entries == nil {
		entries = []proposalEntry{}
	}
	if also == nil {
		also = []proposalBrief{}
	}
	body := struct {
		Pending       int             `json:"pending_total"`
		New           int             `json:"new_in_window"`
		BySource      map[string]int  `json:"new_by_source"`
		Listed        int             `json:"listed"`
		NotListed     int             `json:"not_listed"`
		MustNotListed int             `json:"must_not_listed,omitempty"`
		MoreURL       string          `json:"more_web_url,omitempty"`
		Proposals     []proposalEntry `json:"proposals"`
		Also          []proposalBrief `json:"also_needs_you"`
	}{p.Pending, p.New, p.BySource, len(entries) + len(also), p.Pending - len(entries) - len(also), p.MustNotListed, p.MoreURL, entries, also}
	pb, _ := json.Marshal(body)
	return Material{Name: "proposals", Body: string(pb)}
}

type rawItem struct {
	ev    domain.SourceEvent
	scope string
	text  string // 带文件头的完整文件内容；空表示不写文件
	m     rawMaterial
}

// briefRaw 为 digest 与 proposals 引用的来源事件各出一个原文文件，并把文件名与裁剪量写进条目。
// 只读账本，不碰来源事件；运行凭据仍不能经 API 读来源事件（§14.3）。
func (s *Service) briefRaw(ctx context.Context, digest []summaries.DigestEntry, props briefProposals, loc *time.Location) (dm Material, files []RawFile, err error) {
	ids := []string{}
	for _, d := range digest {
		ids = append(ids, d.Event)
	}
	for _, p := range props.Entries {
		ids = append(ids, p.Events...)
	}
	items := map[string]*rawItem{}
	err = s.o.Store.View(ctx, func(tx *store.Tx) error {
		for _, id := range ids {
			if items[id] != nil {
				continue
			}
			ev, err := runner.Event(tx, id)
			if err != nil {
				if isNotFoundErr(err) {
					continue
				}
				return err
			}
			it := &rawItem{ev: ev, scope: rawScope(tx, ev)}
			if err := fillRaw(tx, it); err != nil {
				return err
			}
			items[id] = it
		}
		return nil
	})
	if err != nil {
		return dm, nil, err
	}
	// 合计超限时从最旧的条目起只留摘要。
	var written []*rawItem
	total := 0
	for _, it := range items {
		if it.text != "" {
			written = append(written, it)
			total += utf8.RuneCountInString(it.text)
		}
	}
	slices.SortFunc(written, func(a, b *rawItem) int { return a.ev.OccurredAt.Compare(b.ev.OccurredAt) })
	for _, it := range written {
		if total <= maxRawTotalChars {
			break
		}
		total -= utf8.RuneCountInString(it.text)
		it.text, it.m.Mode, it.m.Sent = "", rawModeSummaryOnly, 0
	}
	names := map[string]string{}
	for _, id := range ids {
		it := items[id]
		if it == nil || names[id] != "" || it.text == "" {
			continue
		}
		names[id] = fmt.Sprintf("source-event-%03d.txt", len(files)+1)
		files = append(files, RawFile{Name: names[id], Text: it.text})
	}
	ref := func(id string) (rawRef, bool) {
		it := items[id]
		if it == nil {
			return rawRef{}, false
		}
		return rawRef{Event: id, File: names[id], Material: it.m}, true
	}
	out := make([]digestOut, 0, len(digest))
	for _, d := range digest {
		o := digestOut{DigestEntry: d}
		if !d.OccurredAt.IsZero() {
			at := d.OccurredAt.In(loc)
			o.OccurredAt = &at
		}
		if r, ok := ref(d.Event); ok {
			o.Raw = []rawRef{r}
		}
		out = append(out, o)
	}
	for i := range props.Entries {
		for _, id := range props.Entries[i].Events {
			if r, ok := ref(id); ok {
				props.Entries[i].Raw = append(props.Entries[i].Raw, r)
			}
		}
	}
	db, _ := json.Marshal(map[string]any{"digest": out})
	return Material{Name: "digest", Body: string(db)}, files, nil
}

// rawScope 是简报运行读来源原文的范围：运行属于 APA 内部，已登记的来源与对话捕获一律全文，不受来源送外部模型端点的范围限制（§14.14）。
// 其他不在来源登记里的名字读作空串，不写文件。
func rawScope(tx *store.Tx, ev domain.SourceEvent) string {
	if strings.HasPrefix(ev.SourceID, "capture:") {
		return registry.ScopeFull
	}
	if _, err := registry.Get(tx, ev.SourceID); err != nil {
		return ""
	}
	return registry.ScopeFull
}

// fillRaw 按外发范围裁出内容，再把整个文件（文件头加正文）按单文件上限裁剪；裁剪只用于这个文件，不回写来源事件。
func fillRaw(tx *store.Tx, it *rawItem) error {
	it.m = rawMaterial{Scope: it.scope, Mode: rawModeNotWritten}
	if it.scope != registry.ScopeFull && it.scope != registry.ScopeExcerpt {
		return nil
	}
	full := it.ev
	if p, err := runner.ReadPart(tx, it.ev.ID, runner.PartBody); err == nil {
		full.Detail = string(p.Content)
	} else if !isNotFoundErr(err) {
		return err
	}
	tr, _ := registry.Trim(full, it.scope)
	body := tr.Detail
	if it.scope == registry.ScopeFull { // 按会话聚合的事件，消息在单独的部分里
		if p, err := runner.ReadPart(tx, it.ev.ID, runner.PartMessages); err == nil {
			body = strings.TrimSpace(body + "\n" + string(p.Content))
		} else if !isNotFoundErr(err) {
			return err
		}
	}
	head := func(sent, orig int, mode string) string {
		lines := []string{rawNotice(), domain.T("来源事件 "+it.ev.ID+"（外发范围："+it.scope+"）", "Source event "+it.ev.ID+" (outbound scope: "+it.scope+")"),
			fmt.Sprintf(domain.T("原文 %d 个字符，写入 %d 个字符，方式 %s", "original %d characters, %d written, mode %s"), orig, sent, mode)}
		for _, kv := range [][2]string{{domain.T("类型", "type"), tr.Type}, {domain.T("标题", "subject"), tr.Subject}, {domain.T("发送者", "sender"), tr.Sender}, {domain.T("时间", "time"), tr.OccurredAt}, {domain.T("链接", "link"), tr.Link}, {domain.T("摘要", "summary"), tr.Summary}} {
			if kv[1] != "" {
				lines = append(lines, kv[0]+domain.T("：", ": ")+kv[1])
			}
		}
		return strings.Join(lines, "\n") + "\n\n"
	}
	// 文件头的数字位数不超过占位值的，按占位值留出头部空间，文件总长就不会超过上限。
	room := maxRawFileChars - utf8.RuneCountInString(head(maxRawFileChars, utf8.RuneCountInString(body)+maxRawFileChars, budget.ModeHeadTail))
	res := budget.Fit(budget.Source{Body: body}, max(room, 1))
	it.text = head(res.Sent, res.Original, res.Mode) + res.Text
	it.m.Mode, it.m.Sent, it.m.Original = res.Mode, res.Sent, res.Original
	return nil
}
