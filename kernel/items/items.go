// Package items 是事项中心的事项部分（设计 §6.3、§6.4、§7.1）：事项与关系的投影、
// item.create / update / transition / relate / revert 命令，以及 wait_until 与事项截止的到期处理。
// 所有写入经命令模型登记的命令：授权与事件由管线负责，本包只给出对象、校验与投影变更。
//
// 投影与事件的关系（§6.7）：每条命令在同一事务里更新投影并追加一条事件，事件 payload 带变更后的完整快照
// （关系变更带关系本身），因此 Fold 能只靠事件重建投影；Verify 用它做一致性校验，Rebuild 用它修复。
// 乐观版本只有一个来源（命令管线的 command_version），本包不另存。
// created_at、updated_at 是事项事件时间的投影，存于独立列，不进 data 与事件快照，折叠时取事件的 At。
package items

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Module 是本模块在存储层登记的迁移。事项整体以 JSON 存于 data，
// 其余列只为按阶段、项目、执行者、kind 过滤；关系是带类型的边，不是独立实体。
var Module = store.Module{Name: "items", Migrations: []store.Migration{{
	Version: 1, Name: "create-items",
	SQL: `CREATE TABLE items (
	id TEXT PRIMARY KEY,
	phase TEXT NOT NULL,
	kind TEXT NOT NULL,
	project TEXT NOT NULL,
	assignee TEXT NOT NULL,
	data TEXT NOT NULL
) WITHOUT ROWID;
CREATE INDEX items_phase ON items(phase);
CREATE TABLE item_relations (
	type TEXT NOT NULL,
	from_id TEXT NOT NULL,
	to_id TEXT NOT NULL,
	PRIMARY KEY (type, from_id, to_id)
) WITHOUT ROWID;
CREATE INDEX item_relations_to ON item_relations(to_id);`,
}, {
	// 回填依赖 eventlog 的表：迁移按模块名排序，eventlog 先于 items。类型清单同 itemEvents。
	Version: 2, Name: "add-item-timestamps",
	SQL: `ALTER TABLE items ADD COLUMN created_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;
UPDATE items SET
	created_at = COALESCE((SELECT at FROM eventlog_event WHERE object = items.id AND type IN ('item.created', 'item.updated', 'item.phase_changed',
		'decision.requested', 'decision.resolved', 'delegation.created', 'delegation.reported') ORDER BY seq LIMIT 1), 0),
	updated_at = COALESCE((SELECT at FROM eventlog_event WHERE object = items.id AND type IN ('item.created', 'item.updated', 'item.phase_changed',
		'decision.requested', 'decision.resolved', 'delegation.created', 'delegation.reported') ORDER BY seq DESC LIMIT 1), 0);`,
}, {
	// 账本结构版本 3（v0.2.0）：计划日期（§6.3 planned_for，只到日）、建议信息与合并键（proposal、merge_key）、
	// 进展条目（item_progress）、事项登记的关联键域（item_correlation，§9.4）。只增不改，已有行取空值。
	Version: 3, Ledger: 3, Name: "ledger-v3-items",
	SQL: `ALTER TABLE items ADD COLUMN planned_for TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN proposal TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN proposal_attach_to TEXT NOT NULL DEFAULT '';
ALTER TABLE items ADD COLUMN merge_key TEXT NOT NULL DEFAULT '';
CREATE INDEX items_planned_for ON items(planned_for) WHERE planned_for <> '';
CREATE INDEX items_merge_key ON items(merge_key) WHERE merge_key <> '';
CREATE INDEX items_proposal_attach_to ON items(proposal_attach_to) WHERE proposal_attach_to <> '';
CREATE TABLE item_progress (
	id TEXT PRIMARY KEY,
	item TEXT NOT NULL,
	text TEXT NOT NULL,
	on_date TEXT NOT NULL DEFAULT '',
	actor TEXT NOT NULL,
	at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX item_progress_item ON item_progress(item, at);
CREATE TABLE item_correlation (
	item TEXT NOT NULL,
	domain TEXT NOT NULL,
	key TEXT NOT NULL,
	PRIMARY KEY (item, domain, key)
) WITHOUT ROWID;
CREATE INDEX item_correlation_key ON item_correlation(domain, key);`,
}, {
	// 账本结构版本 8（§6.3、§7.1，变更清单 WB-04、WB-05）：事项的导入信息（JSON {batch, at}，空串即非导入写入）；
	// 按 origin.source、origin.ref 的表达式索引（不要求唯一，建在已有数据上）；导入批次表与（来源名，记录类型，外部 id）→ 账本对象 id 的对照表（幂等用，唯一）。
	Version: 4, Ledger: 8, Name: "ledger-v8-import",
	SQL: `ALTER TABLE items ADD COLUMN imported TEXT NOT NULL DEFAULT '';
CREATE INDEX items_origin ON items(json_extract(data, '$.origin.source'), json_extract(data, '$.origin.ref'));
CREATE TABLE item_import_batch (
	id TEXT PRIMARY KEY,
	source TEXT NOT NULL,
	actor TEXT NOT NULL,
	grant_id TEXT NOT NULL DEFAULT '',
	count INTEGER NOT NULL,
	at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE item_import_map (
	source TEXT NOT NULL,
	record_type TEXT NOT NULL,
	external_id TEXT NOT NULL,
	object_id TEXT NOT NULL,
	PRIMARY KEY (source, record_type, external_id)
) WITHOUT ROWID;`,
}, {
	// 导入的进展只知道日期时带 precision（§7.1）；空串即精确时刻，已有行不变。
	Version: 5, Ledger: 8, Name: "ledger-v8-progress-precision",
	SQL: `ALTER TABLE item_progress ADD COLUMN precision TEXT NOT NULL DEFAULT '';`,
}, {
	// 账本结构版本 16（讨论区，§6.3）：进展可回复同一事项的另一条进展；空串即不是回复，已有行不变。
	Version: 6, Ledger: 16, Name: "ledger-v16-progress-reply-to",
	SQL: `ALTER TABLE item_progress ADD COLUMN reply_to TEXT NOT NULL DEFAULT '';`,
}, {
	// 账本结构版本 17（讨论区的 @，§6.3）：这条发言 @ 了谁（执行者 id 或主会话，逗号分隔）；空串即没有 @，已有行不变。
	Version: 7, Ledger: 17, Name: "ledger-v17-progress-mentions",
	SQL: `ALTER TABLE item_progress ADD COLUMN mentions TEXT NOT NULL DEFAULT '';`,
}, {
	// Ledger structure version 20 (performance): indexes only, no data change. Progress by time window
	// (the Today page and the progress filter) and relations from an item (both sides of a relation are indexed).
	Version: 8, Ledger: 20, Name: "ledger-v20-items-indexes",
	SQL: `CREATE INDEX item_progress_at ON item_progress(at, id);
CREATE INDEX item_progress_on_date ON item_progress(on_date, at) WHERE on_date <> '';
CREATE INDEX item_relations_from ON item_relations(from_id);`,
}, {
	// Ledger structure version 25 (W29, flow engine §7.3): a partial index over active flows (items with spec.flow that
	// are not done or dropped). The maintenance scan, the release train and the flow list read it; queries repeat its
	// WHERE clause so the planner uses it. Index only, no data change.
	Version: 9, Ledger: 25, Name: "ledger-v25-flow-active-index",
	SQL: `CREATE INDEX items_flow_active ON items(project, phase)
	WHERE json_extract(data, '$.spec.flow.driver') IS NOT NULL AND phase NOT IN ('done', 'dropped');`,
}, closureMigration}}

func invalid(why string) error {
	return domain.NewError(domain.CodeInvalidRequest, why, "fix the request and retry")
}

func notFound(id string) error {
	return domain.NewError(domain.CodeNotFound, "item "+id+" does not exist", "list items and retry")
}

func conflict(why, next string) error {
	return domain.NewError(domain.CodeConflict, why, next)
}

func isNotFound(err error) bool {
	var de *domain.Error
	return errors.As(err, &de) && de.Code == domain.CodeNotFound
}

func newID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "itm_" + hex.EncodeToString(b), nil
}

// ---- 读 ----

func scanItem(r *store.Rows) (domain.Item, error) {
	var (
		data             string
		created, updated int64
	)
	if err := r.Scan(&data, &created, &updated); err != nil {
		return domain.Item{}, err
	}
	var it domain.Item
	if err := json.Unmarshal([]byte(data), &it); err != nil {
		return it, fmt.Errorf("items: corrupt row: %w", err)
	}
	it.CreatedAt, it.UpdatedAt = time.Unix(0, created).UTC(), time.Unix(0, updated).UTC()
	return it, nil
}

func query(tx *store.Tx, where string, args ...any) ([]domain.Item, error) {
	r, err := tx.Query("SELECT data, created_at, updated_at FROM items "+where, args...)
	if err != nil {
		return nil, err
	}
	var out []domain.Item
	for r.Next() {
		it, err := scanItem(r)
		if err != nil {
			r.Close()
			return nil, err
		}
		out = append(out, it)
	}
	if err := r.Err(); err != nil {
		r.Close()
		return nil, err
	}
	if err := r.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		v, err := command.Version(tx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Version = v
	}
	return out, nil
}

// Get 读取一个事项；不存在返回 not_found。
func Get(tx *store.Tx, id string) (domain.Item, error) {
	its, err := query(tx, "WHERE id = ?", id)
	if err != nil {
		return domain.Item{}, err
	}
	if len(its) == 0 {
		return domain.Item{}, notFound(id)
	}
	return its[0], nil
}

// GetMany reads the items with these ids in one query through the primary key; missing ids are left out.
func GetMany(tx *store.Tx, ids []string) (map[string]domain.Item, error) {
	out := make(map[string]domain.Item, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	its, err := query(tx, "WHERE id IN (?"+strings.Repeat(", ?", len(ids)-1)+")", args...)
	for _, it := range its {
		out[it.ID] = it
	}
	return out, err
}

// ByMergeKey 返回合并键为 key 的事项（§9.3），按 id 排序；key 为空时没有结果。
func ByMergeKey(tx *store.Tx, key string) ([]domain.Item, error) {
	if key == "" {
		return nil, nil
	}
	return query(tx, "WHERE merge_key = ? ORDER BY id", key)
}

// Filter 的非空字段全部满足才命中。
type Filter struct {
	Phase    domain.Phase
	Kind     domain.Kind
	Project  string
	Assignee string
	// OriginSource、OriginRef 精确匹配 origin.source 与 origin.ref；可只给前者（§7.1）。
	OriginSource string
	OriginRef    string
	// Browse is the reading of a browsing surface (item list, project page, workbench, brief, an Agent's item list):
	// plan units (flow_unit) are left out unless Kind asks for them; they are shown on their flow's page (§7.1). The
	// zero Filter reads every item: questions, reminders, counts and index rebuilds must see units.
	Browse bool
}

// browseCond leaves plan units out of a browsing read.
const browseCond = "kind <> '" + string(domain.KindFlowUnit) + "'"

// List 按 id 排序返回命中的事项。
func List(tx *store.Tx, f Filter) ([]domain.Item, error) {
	var conds []string
	var args []any
	for _, c := range []struct{ col, val string }{
		{"phase", string(f.Phase)}, {"kind", string(f.Kind)}, {"project", f.Project}, {"assignee", f.Assignee},
	} {
		if c.val != "" {
			conds = append(conds, c.col+" = ?")
			args = append(args, c.val)
		}
	}
	for _, c := range []struct{ path, val string }{{"$.origin.source", f.OriginSource}, {"$.origin.ref", f.OriginRef}} {
		if c.val != "" {
			conds = append(conds, "json_extract(data, '"+c.path+"') = ?")
			args = append(args, c.val)
		}
	}
	if f.Browse && f.Kind == "" {
		conds = append(conds, browseCond)
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ") + " "
	}
	return query(tx, where+"ORDER BY id", args...)
}

// InPhases returns the items in any of phases, ordered by id like List; it reads through items_phase, not the whole table.
// browse is Filter.Browse: a browsing surface leaves plan units out.
func InPhases(tx *store.Tx, browse bool, phases ...domain.Phase) ([]domain.Item, error) {
	if len(phases) == 0 {
		return nil, nil
	}
	args := make([]any, len(phases))
	for i, p := range phases {
		args[i] = string(p)
	}
	where := "WHERE phase IN (?" + strings.Repeat(", ?", len(phases)-1) + ") "
	if browse {
		where += "AND " + browseCond + " "
	}
	return query(tx, where+"ORDER BY id", args...)
}

// ByOriginSource 返回 origin.source 为 source 的事项，新建在前，至多 50 条（委派历史按例行任务实例取同一序列，§6.17）。
func ByOriginSource(tx *store.Tx, source string) ([]domain.Item, error) {
	return query(tx, `WHERE json_extract(data, '$.origin.source') = ? ORDER BY created_at DESC, id LIMIT 50`, source)
}

func allRelations(tx *store.Tx, where string, args ...any) ([]domain.Relation, error) {
	r, err := tx.Query("SELECT type, from_id, to_id FROM item_relations "+where+"ORDER BY type, from_id, to_id", args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []domain.Relation
	for r.Next() {
		var x domain.Relation
		if err := r.Scan(&x.Type, &x.From, &x.To); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, r.Err()
}

// Relations 返回与事项相连的全部边（它是起点或终点）。
func Relations(tx *store.Tx, id string) ([]domain.Relation, error) {
	return allRelations(tx, "WHERE from_id = ? OR to_id = ? ", id, id)
}

const relatedToSQL = "SELECT to_id FROM item_relations WHERE type = ? AND from_id = ? ORDER BY to_id"

// RelatedTo returns the target ids related from from by typ, ordered by to_id (primary-key prefix lookup).
func RelatedTo(tx *store.Tx, from, typ string) ([]string, error) {
	r, err := tx.Query(relatedToSQL, typ, from)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []string
	for r.Next() {
		var id string
		if err := r.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, r.Err()
}

// RelatedFrom returns the source ids pointing to to by typ, ordered by from_id (item_relations_to lookup).
func RelatedFrom(tx *store.Tx, to, typ string) ([]string, error) {
	r, err := tx.Query("SELECT from_id FROM item_relations INDEXED BY item_relations_to WHERE to_id = ? AND type = ? ORDER BY from_id", to, typ)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []string
	for r.Next() {
		var id string
		if err := r.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, r.Err()
}

func hasRelation(tx *store.Tx, x domain.Relation) (bool, error) {
	rs, err := allRelations(tx, "WHERE type = ? AND from_id = ? AND to_id = ? ", x.Type, x.From, x.To)
	return len(rs) > 0, err
}

// ---- 写（投影） ----

// stamped 记下一条事项事件的时刻：首条是 created_at，每条都是 updated_at。写投影与折叠共用。
// 写投影时 at 必须等于同一事务里那条事件的 At，否则 Verify 报不一致。
func stamped(it domain.Item, at time.Time) domain.Item {
	if it.CreatedAt.IsZero() {
		it.CreatedAt = at
	}
	it.UpdatedAt = at
	return it
}

// bare 去掉不进 data 与事件快照的字段：版本归命令管线，时间在独立列。
func bare(it domain.Item) domain.Item {
	it.Version, it.CreatedAt, it.UpdatedAt = 0, time.Time{}, time.Time{}
	return it
}

func save(tx *store.Tx, it domain.Item) error {
	b, err := json.Marshal(bare(it))
	if err != nil {
		return err
	}
	// proposal、proposal_attach_to、merge_key 三列是 Item.Proposal 的索引副本，随每次写入重算。
	var prop, attachTo, mergeKey string
	if p := it.Proposal; p != nil {
		pb, err := json.Marshal(p)
		if err != nil {
			return err
		}
		prop, attachTo, mergeKey = string(pb), p.AttachTo, p.MergeKey
	}
	// imported 列是 Item.Imported 的索引副本（空串即非导入写入）。
	var imported string
	if it.Imported != nil {
		ib, err := json.Marshal(it.Imported)
		if err != nil {
			return err
		}
		imported = string(ib)
	}
	_, err = tx.Exec(`INSERT OR REPLACE INTO items (id, phase, kind, project, assignee, planned_for, data, created_at, updated_at, proposal, proposal_attach_to, merge_key, imported)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		it.ID, string(it.Phase), string(it.Kind), it.Project, it.Assignee, it.PlannedFor, string(b), it.CreatedAt.UnixNano(), it.UpdatedAt.UnixNano(), prop, attachTo, mergeKey, imported)
	return err
}

func setRelation(tx *store.Tx, x domain.Relation, remove bool) error {
	var err error
	if remove {
		_, err = tx.Exec(`DELETE FROM item_relations WHERE type = ? AND from_id = ? AND to_id = ?`, x.Type, x.From, x.To)
	} else {
		_, err = tx.Exec(`INSERT OR IGNORE INTO item_relations (type, from_id, to_id) VALUES (?, ?, ?)`, x.Type, x.From, x.To)
	}
	return err
}

// Purge 物理删除事项投影及其关系边（设计 §6.15），返回事项数据里引用过的 blob 引用串（apa://blob/<hash>，已去重）；
// 事项不存在返回 not_found。事件内容的墓碑、删除事件与 blob 清理由 kernel/purge 在同一事务内完成。
func Purge(tx *store.Tx, id string) ([]string, error) {
	var data string
	if err := scanOne(tx, &data, `SELECT data FROM items WHERE id = ?`, id); err != nil {
		return nil, err
	}
	if data == "" {
		return nil, notFound(id)
	}
	if _, err := tx.Exec(`DELETE FROM items WHERE id = ?`, id); err != nil {
		return nil, err
	}
	for _, t := range []string{"item_progress", "item_correlation"} {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE item = ?`, id); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(`DELETE FROM item_relations WHERE from_id = ? OR to_id = ?`, id, id); err != nil {
		return nil, err
	}
	// 物理删除同时清掉旧的导入对照（只读的历史数据，§7.1）。
	if _, err := tx.Exec(`DELETE FROM item_import_map WHERE object_id = ?`, id); err != nil {
		return nil, err
	}
	return blobRefs(data), nil
}

// blobRef is kernel/blobs.RefPrefix; this package does not depend on blobs, the reference form is a stable convention.
const blobRef = "apa://blob/"

// blobRefs returns the distinct apa://blob/<64 lower-case hex> references in s.
func blobRefs(s string) []string {
	var refs []string
	for rest := s; ; rest = rest[len(blobRef):] {
		i := strings.Index(rest, blobRef)
		if i < 0 || len(rest)-i < len(blobRef)+64 {
			return refs
		}
		rest = rest[i:]
		if ref := rest[:len(blobRef)+64]; lowerHex(ref[len(blobRef):]) && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
}

func lowerHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// BlobReferenced reports whether some item's data still references ref (apa://blob/<hash>). It scans the items table
// and is read only when purging (§6.15).
func BlobReferenced(tx *store.Tx, ref string) (bool, error) {
	var hit string
	err := scanOne(tx, &hit, `SELECT id FROM items WHERE instr(data, ?) > 0 LIMIT 1`, ref)
	return hit != "", err
}

// DoneAt 返回已完成事项进入已完成的时刻：最近一次转入 done 的事件时刻（§7.1，"已完成"按完成那天算）。
// 工作台迁移写入的事项新建时就是已完成，没有转入那一刻：有完成日期 ext.workbench.completed 的取那天（本机当天 00:00），
// 没有的完成日期不详，进第二个返回值、不给时刻，不拿写入时刻或最后改动日期顶替。非迁移写入的事项新建即完成，取写入时刻。
func DoneAt(tx *store.Tx) (known map[string]time.Time, unknown map[string]bool, err error) {
	r, err := tx.Query(`SELECT e.object, e.type, e.at, json_extract(i.data, '$.ext.workbench') IS NOT NULL, COALESCE(json_extract(i.data, '$.ext.workbench.completed'), '')
		FROM eventlog_event e JOIN items i ON i.id = e.object
		WHERE i.phase = 'done' AND e.type IN ('item.created', 'item.phase_changed') AND json_extract(e.payload, '$.item.phase') = 'done'
		ORDER BY e.seq`)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()
	known, unknown = map[string]time.Time{}, map[string]bool{}
	for r.Next() {
		var id, typ, wb string
		var at int64
		var migrated bool
		if err := r.Scan(&id, &typ, &at, &migrated, &wb); err != nil {
			return nil, nil, err
		}
		known[id] = time.Unix(0, at).UTC()
		delete(unknown, id)
		if typ != domain.EvItemCreated || !migrated {
			continue
		}
		if d, err := time.ParseInLocation("2006-01-02", wb, time.Local); err == nil {
			known[id] = d.UTC()
		} else {
			delete(known, id)
			unknown[id] = true
		}
	}
	return known, unknown, r.Err()
}

// DoneSince is DoneAt restricted to items whose latest move into done was at or after since: the transitions
// before since are not read. Items done without a known date are left out.
func DoneSince(tx *store.Tx, since time.Time) (map[string]time.Time, error) {
	r, err := tx.Query(`SELECT e.object, e.type, e.at, json_extract(i.data, '$.ext.workbench') IS NOT NULL, COALESCE(json_extract(i.data, '$.ext.workbench.completed'), '')
		FROM eventlog_event e JOIN items i ON i.id = e.object
		WHERE e.type IN ('item.created', 'item.phase_changed') AND e.at >= ? AND i.phase = 'done' AND json_extract(e.payload, '$.item.phase') = 'done'
		ORDER BY e.seq`, since.UnixNano())
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := map[string]time.Time{}
	for r.Next() {
		var id, typ, wb string
		var at int64
		var migrated bool
		if err := r.Scan(&id, &typ, &at, &migrated, &wb); err != nil {
			return nil, err
		}
		out[id] = time.Unix(0, at).UTC()
		if typ != domain.EvItemCreated || !migrated {
			continue
		}
		delete(out, id)
		if d, err := time.ParseInLocation("2006-01-02", wb, time.Local); err == nil && !d.Before(since) {
			out[id] = d.UTC()
		}
	}
	return out, r.Err()
}

// RemapPreferred 是执行者统一切换的一步（§16.5）：把事项上旧的 preferred_agent_id 换成 preferred_executor
// （m 里没有对应执行者的清空），每条记一次 item.updated。只由切换调用；返回改过的事项 id。
func RemapPreferred(tx *store.Tx, m map[string]string, actor domain.Actor, at time.Time) ([]string, error) {
	its, err := query(tx, "WHERE json_extract(data, '$.preferred_agent_id') <> ''")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, cur := range its {
		next := cur
		next.PreferredExecutor, next.PreferredAgentID = m[cur.PreferredAgentID], ""
		next = stamped(next, at)
		if err := save(tx, next); err != nil {
			return nil, err
		}
		b, err := marshalPayload(payload{Op: "update", Before: &cur, Item: next})
		if err != nil {
			return nil, err
		}
		if _, err := eventlog.Append(tx, domain.Event{Type: domain.EvItemUpdated, Object: next.ID, Actor: actor,
			Reason: "executor switch: preferred agent card → executor", Payload: b, At: at}); err != nil {
			return nil, err
		}
		ids = append(ids, next.ID)
	}
	return ids, nil
}

// ByOriginFrom returns the items whose origin.source is source and origin.ref is at least from, in (ref, id) order: it
// reads one range of items_origin (feed editions carry their firing time as a sortable ref, W30), not every item of
// the source.
func ByOriginFrom(tx *store.Tx, source, from string) ([]domain.Item, error) {
	return query(tx, `WHERE json_extract(data, '$.origin.source') = ? AND json_extract(data, '$.origin.ref') >= ?
		ORDER BY json_extract(data, '$.origin.ref'), id`, source, from)
}

// OpenOfKind returns the open items of kind, ordered by id; it reads through items_phase.
func OpenOfKind(tx *store.Tx, kind domain.Kind) ([]domain.Item, error) {
	return query(tx, "WHERE phase = ? AND kind = ? ORDER BY id", domain.PhaseOpen, kind)
}
