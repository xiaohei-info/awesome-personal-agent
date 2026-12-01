package executors

import (
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// EvMigrated 记一个执行者条目从一份声明转到另一份（声明接管，§6.17、附录 A.2）；对象是该执行者。
const EvMigrated = "executor.migrated"

// 声明接管的阻断类别码（整体）与逐条的阻断、警示类别码。有任一阻断时整个命令不生效。
const (
	BlockToMissing   = "to_missing"         // to 没有任何版本
	BlockToNotActive = "to_not_active"      // to 有版本但没有生效的（待确认、已停用或被拒）
	BlockFromActive  = "from_active"        // from 仍生效：先停用，迁移中途不再起新运行
	BlockNoExecutors = "no_executors"       // from 名下没有条目
	BlockNotFound    = "not_found"          // 选中的 id 不在名录里
	BlockNotFrom     = "not_from"           // 条目当前不属于 from
	BlockNotInTo     = "not_in_to"          // to 声明的 executors 里没有这个 id
	BlockKindHost    = "kind_host_mismatch" // to 声明里同 id 的 kind 或 host 与条目不一致
	BlockRunInFlight = "run_in_flight"      // 有排队或运行中的运行
	WarnOverrides    = "overrides_not_offered"
)

type migrateIn struct {
	From      string   `json:"from"`
	To        string   `json:"to"`
	Executors []string `json:"executors,omitempty"`
}

// MigrationRow 是接管里的一条：条目现状，加上挡住它的原因与警示（overrides_not_offered：本人定的默认值不在 to 声明的可选值里，
// 原样保留，拉起时跳过）。
type MigrationRow struct {
	Entry
	Blockers []string `json:"blockers,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

// Migration 是一次接管的计划（预览）或结果。
type Migration struct {
	From      string         `json:"from"`
	To        string         `json:"to"`
	Blockers  []string       `json:"blockers,omitempty"`
	Executors []MigrationRow `json:"executors"`
	Migrated  bool           `json:"migrated,omitempty"`
}

func (m Migration) blocked() []string {
	out := slices.Clone(m.Blockers)
	for _, r := range m.Executors {
		for _, b := range r.Blockers {
			out = append(out, r.ID+": "+b)
		}
	}
	return out
}

func decodeMigrate(c *command.Ctx) (migrateIn, error) {
	var in migrateIn
	if err := decode(c.Input, &in); err != nil {
		return in, err
	}
	if in.From == "" || in.To == "" {
		return in, invalid("from and to are required")
	}
	if in.From == in.To {
		return in, invalid("from and to must be different declarations")
	}
	return in, nil
}

// planMigration 按账本算出接管计划：前置条件对 from → to 与 to → from 对称，回滚就是反向再跑一次。
func planMigration(tx *store.Tx, in migrateIn) (Migration, error) {
	m := Migration{From: in.From, To: in.To, Executors: []MigrationRow{}}
	to, toOK, err := Active(tx, in.To)
	if err != nil {
		return m, err
	}
	if !toOK {
		if _, exists, err := record(tx, in.To, 0, ""); err != nil {
			return m, err
		} else if exists {
			m.Blockers = append(m.Blockers, BlockToNotActive)
		} else {
			m.Blockers = append(m.Blockers, BlockToMissing)
		}
	}
	if _, active, err := Active(tx, in.From); err != nil {
		return m, err
	} else if active {
		m.Blockers = append(m.Blockers, BlockFromActive)
	}

	ids := slices.Compact(slices.Sorted(slices.Values(in.Executors)))
	if len(ids) == 0 {
		es, err := List(tx)
		if err != nil {
			return m, err
		}
		for _, e := range es {
			if e.Harness == in.From {
				ids = append(ids, e.ID)
			}
		}
		if len(ids) == 0 {
			m.Blockers = append(m.Blockers, BlockNoExecutors)
		}
	}

	busy, legacyBusy, err := inFlight(tx, in.From)
	if err != nil {
		return m, err
	}
	if legacyBusy {
		m.Blockers = append(m.Blockers, BlockRunInFlight)
	}
	for _, id := range ids {
		e, found, err := Get(tx, id)
		if err != nil {
			return m, err
		}
		row := MigrationRow{Entry: e}
		switch {
		case !found:
			row.ID = id
			row.Blockers = append(row.Blockers, BlockNotFound)
		case e.Harness != in.From:
			row.Blockers = append(row.Blockers, BlockNotFrom)
		}
		if found && toOK {
			i := slices.IndexFunc(to.Declaration.Executors, func(x Executor) bool { return x.ID == id })
			switch {
			case i < 0:
				row.Blockers = append(row.Blockers, BlockNotInTo)
			case to.Declaration.Executors[i].Kind != e.Kind || to.Declaration.Executors[i].Host != e.Host:
				row.Blockers = append(row.Blockers, BlockKindHost)
			}
			if to.Declaration.CheckOverrides(e.Overrides) != nil {
				row.Warnings = append(row.Warnings, WarnOverrides)
			}
		}
		if busy[id] {
			row.Blockers = append(row.Blockers, BlockRunInFlight)
		}
		m.Executors = append(m.Executors, row)
	}
	return m, nil
}

// inFlight 给出有排队或运行中运行的执行者；没有运行快照的旧运行认不出执行者，属于 from 时整体算在途。
func inFlight(tx *store.Tx, from string) (busy map[string]bool, legacy bool, err error) {
	recs, err := proc.Unfinished(tx)
	if err != nil {
		return nil, false, err
	}
	busy = map[string]bool{}
	for _, r := range recs {
		switch s := r.Run.AgentSnapshot; {
		case s != nil && s.Executor != "":
			busy[s.Executor] = true
		case r.Run.Harness == from:
			legacy = true
		}
	}
	return busy, legacy, nil
}

// migratePreview 只读：列出将迁移的条目与阻断原因（--dry-run）。
func migratePreview(c *command.Ctx) (any, error) {
	in, err := decodeMigrate(c)
	if err != nil {
		return nil, err
	}
	return planMigration(c.Tx, in)
}

// migrate 把选中条目的 harness 从 from 改成 to，条目的其余字段（id、kind、host、label、handle、overrides、scenarios、
// created_at）与项目名单、规则和策略里对 id 的引用都不动；每条记一个 executor.migrated。有任一阻断时整体拒绝。
func migrate(c *command.Ctx) (any, error) {
	in, err := decodeMigrate(c)
	if err != nil {
		return nil, err
	}
	m, err := planMigration(c.Tx, in)
	if err != nil {
		return nil, err
	}
	if b := m.blocked(); len(b) > 0 {
		return nil, domain.NewError(domain.CodeConflict, "migration from "+in.From+" to "+in.To+" is blocked: "+strings.Join(b, "; "),
			"run the same command with --dry-run to see each executor, fix the blockers and retry")
	}
	for i, r := range m.Executors {
		if _, err := c.Tx.Exec("UPDATE executors_entry SET harness = ? WHERE id = ? AND harness = ?", in.To, r.ID, in.From); err != nil {
			return nil, err
		}
		m.Executors[i].Harness = in.To
		if _, err := c.Emit(domain.Event{Type: EvMigrated, Object: "executors:" + r.ID,
			Payload: payload(map[string]any{"id": r.ID, "from": in.From, "to": in.To})}); err != nil {
			return nil, err
		}
	}
	m.Migrated = true
	return m, nil
}
