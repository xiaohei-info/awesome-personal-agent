package items

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Revise 是其他模块（决策）改事项投影的唯一入口：投影只由本包写。它在调用方事务内读出事项、
// 交给 f 修改、校验阶段不变量（§6.14 第 3 条）、落投影并对齐事项的 Timer，
// 返回变更前后的事项与可直接作事件 payload 的快照（折叠按它重建投影）。
// 事件与乐观版本由调用方负责：命令内由管线追加版本，时钟处理器里用 command.Bump。at 是调用方那条事件的时间。
func Revise(tx *store.Tx, id, op string, at time.Time, f func(*domain.Item) error) (before, after domain.Item, snapshot json.RawMessage, err error) {
	if before, err = Get(tx, id); err != nil {
		return
	}
	after = before
	if err = f(&after); err != nil {
		return
	}
	after = interestNext(before, after, at)
	if err = checkAskWrite(before.Ask, after.Ask); err != nil {
		return
	}
	if after.Phase != before.Phase {
		if e := domain.CheckEntry(after, after.Phase, "revise", true); e != nil {
			err = e
			return
		}
	}
	after = stamped(after, at)
	if err = save(tx, after); err != nil {
		return
	}
	if err = syncTimer(tx, before, after); err != nil {
		return
	}
	snapshot, err = marshalPayload(payload{Op: op, Before: &before, Item: after})
	return
}

// Snapshot is the payload of an item event that moved before to after under op, written the same way as Revise's:
// without version and times, and with an unchanged body and summary left out of before (§6.7). A module whose event
// records a different before than the stored one (decision.routed records the question as it would have been put to
// the owner, §7.2) builds its payload here.
func Snapshot(op string, before, after domain.Item) (json.RawMessage, error) {
	return marshalPayload(payload{Op: op, Before: &before, Item: after})
}

// Ended reports whether e is an item event that moved its item from a live phase into done or dropped (read from the
// before and after snapshots of this package's event payload). Modules that act when an item ends read it here.
func Ended(e domain.Event) bool {
	var p struct {
		Before *struct{ Phase domain.Phase } `json:"before"`
		Item   *struct{ Phase domain.Phase } `json:"item"`
	}
	if json.Unmarshal(e.Payload, &p) != nil || p.Before == nil || p.Item == nil {
		return false
	}
	return !p.Before.Phase.Terminal() && p.Item.Phase.Terminal()
}

// ChainDepth 返回事项最近一条事件的链路深度，供命令管线之外写事件的模块沿用（§14.9）。
func ChainDepth(tx *store.Tx, id string) (int, error) { return lastDepth(tx, id) }

// CreateBlocked is Create for a plan unit (§7.3): the new item gets a blocks relation from each of upstream (existing
// items), carried in the same event payload so the fold rebuilds them.
func CreateBlocked(tx *store.Tx, it domain.Item, parent string, upstream []string, at time.Time) (domain.Item, json.RawMessage, error) {
	return create(tx, it, parent, upstream, at)
}

// Create 是其他模块（任务委派）新建事项的入口：分配 id、校验阶段进入约束与事项自身、落投影，
// parent 非空时同时建 parent 关系（子 → 父）。返回的快照可直接作事件 payload（折叠按它重建投影，含关系）。
// 事件与乐观版本由调用方负责：对新对象用 command.Bump。at 是调用方那条事件的时间。
func Create(tx *store.Tx, it domain.Item, parent string, at time.Time) (domain.Item, json.RawMessage, error) {
	return create(tx, it, parent, nil, at)
}

func create(tx *store.Tx, it domain.Item, parent string, upstream []string, at time.Time) (domain.Item, json.RawMessage, error) {
	id, err := newID()
	if err != nil {
		return it, nil, err
	}
	it.ID = id
	if e := domain.CheckEntry(it, it.Phase, "created", true); e != nil {
		return it, nil, e
	}
	if err := checkAskWrite(nil, it.Ask); err != nil {
		return it, nil, err
	}
	if err := (&svc{}).check(tx, it); err != nil {
		return it, nil, err
	}
	var rel *domain.Relation
	if parent != "" {
		if _, err := Get(tx, parent); err != nil {
			return it, nil, err
		}
		rel = &domain.Relation{Type: domain.RelParent, From: id, To: parent}
	}
	it = stamped(it, at)
	if err := save(tx, it); err != nil {
		return it, nil, err
	}
	if rel != nil {
		if err := setRelation(tx, *rel, false); err != nil {
			return it, nil, err
		}
	}
	var blocks []domain.Relation
	for _, up := range upstream {
		b := domain.Relation{Type: domain.RelBlocks, From: up, To: id}
		if err := setRelation(tx, b, false); err != nil {
			return it, nil, err
		}
		blocks = append(blocks, b)
	}
	snap, err := marshalPayload(payload{Op: "create", Item: it, Relation: rel, Relations: blocks})
	return it, snap, err
}

// Children 返回以 id 为父的事项（parent 关系的起点），按 id 排序。
func Children(tx *store.Tx, id string) ([]domain.Item, error) {
	rs, err := allRelations(tx, "WHERE type = ? AND to_id = ? ", domain.RelParent, id)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Item, 0, len(rs))
	for _, r := range rs {
		it, err := Get(tx, r.From)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, nil
}

// ParentOf 返回 id 的父事项 id；没有 parent 关系时 ok 为假。
func ParentOf(tx *store.Tx, id string) (parent string, ok bool, err error) {
	rs, err := allRelations(tx, "WHERE type = ? AND from_id = ? ", domain.RelParent, id)
	if err != nil || len(rs) == 0 {
		return "", false, err
	}
	return rs[0].To, true, nil
}

// DelegationChildren returns the ids of the delegation items whose parent is id, ordered by id, without reading them.
func DelegationChildren(tx *store.Tx, id string) ([]string, error) {
	r, err := tx.Query(`SELECT i.id FROM item_relations r JOIN items i ON i.id = r.from_id
		WHERE r.type = ? AND r.to_id = ? AND i.kind = ? ORDER BY i.id`, domain.RelParent, id, domain.KindDelegation)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []string
	for r.Next() {
		var c string
		if err := r.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, r.Err()
}

// HandedBack returns the finished (done or dropped) delegation items whose parent (as ParentOf gives it) exists and is
// not finished, ordered by id: results a parent still has to take over (§7.6). It reads only those items, not the history
// of finished delegations.
func HandedBack(tx *store.Tx) ([]domain.Item, error) {
	return query(tx, `WHERE kind = ? AND phase IN (?, ?) AND id IN (
		SELECT r.from_id FROM item_relations r JOIN items p ON p.id = r.to_id
		WHERE r.type = ? AND p.phase NOT IN (?, ?)
			AND r.to_id = (SELECT MIN(m.to_id) FROM item_relations m WHERE m.type = r.type AND m.from_id = r.from_id))
		ORDER BY id`, domain.KindDelegation, domain.PhaseDone, domain.PhaseDropped, domain.RelParent, domain.PhaseDone, domain.PhaseDropped)
}

// Relate 是其他模块在自己事务里加一条"事项 <type> 终点"关系的入口（终点可以是事项或材料，§6.3），
// 与 item.relate 同一落法：关系边、事项版本戳与折叠用的事件载荷。关系已存在时返回 (nil, false)，什么都不写。
// 事件（item.updated）由调用方在同一事务追加，并对 from 做一次 command.Bump；at 必须等于那条事件的 At。
func Relate(tx *store.Tx, from, to, typ string, at time.Time) (json.RawMessage, bool, error) {
	cur, err := Get(tx, from)
	if err != nil {
		return nil, false, err
	}
	rel := domain.Relation{Type: typ, From: from, To: to}
	if has, err := hasRelation(tx, rel); err != nil || has {
		return nil, false, err
	}
	if err := setRelation(tx, rel, false); err != nil {
		return nil, false, err
	}
	cur = stamped(cur, at)
	if err := save(tx, cur); err != nil {
		return nil, false, err
	}
	b, err := marshalPayload(payload{Op: "relate", Item: cur, Relation: &rel})
	return b, err == nil, err
}

// AppendProgress 在调用方事务内给事项追加一条进展（与 item.progress 同一落法）。调用方追加返回的事件并对 item 做一次 command.Bump。
func AppendProgress(tx *store.Tx, item, text, actor string, at time.Time) (Write, error) {
	return AppendComment(tx, item, domain.Progress{Text: text, Actor: actor}, at)
}

// AppendComment 追加一条发言 p（文字、操作者，可带所指日期、回复与 @），id 与时刻由这里定：id 随条数递增，同一时刻追加的几条
// 仍按写入先后排序。输入先经 CheckComment；所指日期不晚于 at 所在的本机日。写回的 Write 带完整的进展（含 id）。
func AppendComment(tx *store.Tx, item string, p domain.Progress, at time.Time) (Write, error) {
	if p.On != "" && p.On > Today(at) { // 时钟只在命令里，所以"不晚于今天"在这里判
		return Write{}, invalid("on cannot be later than today")
	}
	cur, err := Get(tx, item)
	if err != nil {
		return Write{}, err
	}
	prev, err := Progress(tx, item)
	if err != nil {
		return Write{}, err
	}
	p.ID, p.At = fmt.Sprintf("%s.p%06d", item, len(prev)+1), at.UTC()
	if err := insertProgress(tx, item, p); err != nil {
		return Write{}, err
	}
	cur = stamped(cur, at)
	if err := save(tx, cur); err != nil {
		return Write{}, err
	}
	return write(domain.EvItemProgressAdded, item, payload{Op: "progress", Item: cur, Progress: &p})
}
