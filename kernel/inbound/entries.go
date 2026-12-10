package inbound

// 来源处理结论的条目（§9.3）：投递时由内核按这一批取走的来源事件推出条目，读取时现算每条的处理状态。
// Web 今天页与 Agent 读取走同一处判定：整卡收起与同日合并都在这里，不在前端各自猜。

import (
	"errors"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const entryTitleMax = 100

// BatchEntries 推出一次来源批处理的结论条目：这一批取走的事件里转成建议（含并入已有建议）、且建议仍待定的记"要你定"，
// 指向建议，同一条建议只记一次；口头提醒的记"知道一下"，指向事件。挂到已有事项、忽略与直接立项的不记（它们不等本人）。
func BatchEntries(tx *store.Tx, run string) ([]domain.DeliveryEntry, error) {
	evs, err := runner.InRun(tx, run)
	if err != nil {
		return nil, err
	}
	var out []domain.DeliveryEntry
	seen := map[string]bool{}
	for _, ev := range evs {
		switch {
		case ev.Disposition == domain.DispositionProposed && ev.Item != "" && !seen[ev.Item]:
			it, err := items.Get(tx, ev.Item)
			if notFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if it.Phase != domain.PhaseProposed {
				continue
			}
			seen[it.ID] = true
			out = append(out, domain.DeliveryEntry{Kind: domain.EntryDecide, Item: it.ID, Title: clip(it.Title), Project: it.Project})
		case ev.Disposition == domain.DispositionReminded:
			out = append(out, domain.DeliveryEntry{Kind: domain.EntryNotice, Event: ev.ID, Title: clip(eventTitle(ev))})
		}
	}
	return out, nil
}

func eventTitle(ev domain.SourceEvent) string {
	for _, s := range []string{ev.Subject, ev.Summary} {
		if s = strings.TrimSpace(s); s != "" {
			head, _, _ := strings.Cut(s, "\n")
			return head
		}
	}
	return ev.Type
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if rs := []rune(s); len(rs) > entryTitleMax {
		return string(rs[:entryTitleMax]) + "…"
	}
	return s
}

func notFound(err error) bool {
	var e *domain.Error
	return errors.As(err, &e) && e.Code == domain.CodeNotFound
}

// ResolveEntries 现算 ds（按创建顺序）里每条结论条目的处理状态，并把同一本地日多张卡里指向同一建议或同一来源事件的条目
// 合并成一条：只留在最新的那张里。要你定按建议的阶段：仍是建议为 pending，被忽略或并入别处为 dropped，其余为 accepted；
// 知道一下按事件的去向：已转成建议为 converted（Item 填那条建议），其余为 pending。对象已物理删除的按 dropped。
// 不带条目的投递原样返回。返回新切片，不改 ds。
func ResolveEntries(tx *store.Tx, ds []domain.Delivery) ([]domain.Delivery, error) {
	out := make([]domain.Delivery, len(ds))
	seen := map[string]bool{}
	for i := len(ds) - 1; i >= 0; i-- {
		d := ds[i]
		if len(d.Content.Entries) > 0 {
			day := d.CreatedAt.In(time.Local).Format(time.DateOnly)
			var kept []domain.DeliveryEntry
			for _, e := range d.Content.Entries {
				e, err := resolveEntry(tx, e)
				if err != nil {
					return nil, err
				}
				key := day + "|" + e.Kind + "|" + e.Item + "|" + e.Event
				if e.Kind == domain.EntryNotice {
					key = day + "|e|" + e.Event
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				kept = append(kept, e)
			}
			d.Content.Entries = kept
			if kept == nil {
				d.Content.Entries = []domain.DeliveryEntry{} // 条目都合并到更新的卡里了：仍是带条目的卡，不按旧卡显示正文
			}
		}
		out[i] = d
	}
	return out, nil
}

func resolveEntry(tx *store.Tx, e domain.DeliveryEntry) (domain.DeliveryEntry, error) {
	switch e.Kind {
	case domain.EntryDecide:
		it, err := items.Get(tx, e.Item)
		switch {
		case notFound(err):
			e.State = domain.EntryDropped
		case err != nil:
			return e, err
		case it.Phase == domain.PhaseProposed:
			e.State = domain.EntryPending
		case it.Phase == domain.PhaseDropped:
			e.State = domain.EntryDropped
		default:
			e.State = domain.EntryAccepted
		}
	case domain.EntryNotice:
		ev, err := runner.Event(tx, e.Event)
		switch {
		case notFound(err):
			e.State = domain.EntryDropped
		case err != nil:
			return e, err
		case ev.Disposition == domain.DispositionProposed && ev.Item != "":
			e.State, e.Item = domain.EntryConverted, ev.Item
		default:
			e.State = domain.EntryPending
		}
	}
	return e, nil
}

// AllHandled 报告一张已现算状态的结论卡是否整卡都已处理：带条目、且没有一条还是 pending（合并到别处的不算在内）。
// 这样的卡视同已读：Web 未读不再列出，不必本人点"知道了"。合并后一条不剩的卡不算已处理，仍按它的正文显示。
func AllHandled(d domain.Delivery) bool {
	if len(d.Content.Entries) == 0 {
		return false
	}
	for _, e := range d.Content.Entries {
		if e.State == domain.EntryPending {
			return false
		}
	}
	return true
}
