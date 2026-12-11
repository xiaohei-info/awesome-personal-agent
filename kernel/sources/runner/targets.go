package runner

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Source targets (§9.2, W29): a program that reads several sub-targets (groups, pages, subscriptions) reports each one's
// outcome beside its cursor. The runner keeps one row per target in source_target: gone or denied quarantines at once,
// transient TargetTransientLimit times in a row quarantines, ok resets and restores. A quarantined target is left out
// of the program's reads (skip_targets) and tried once every TargetProbeEvery (probe_targets). Rows change only when
// the state or the count changes.

// States of a source target row.
const (
	TargetStateOK          = "ok"
	TargetStateFailing     = "failing"
	TargetStateQuarantined = "quarantined"
)

const (
	// TargetTransientLimit is how many transient reports in a row quarantine a target.
	TargetTransientLimit = 3
	// TargetProbeEvery is how often a quarantined target is tried again.
	TargetProbeEvery = 24 * time.Hour
	// TargetOKRetention: an ok row untouched this long is purged (the program reports it again if it still reads it).
	TargetOKRetention = 30 * 24 * time.Hour
)

// Commands on source targets (Web, the owner).
const (
	CmdTargetRestore = "source.target_restore"
	CmdTargetExclude = "source.target_exclude"
)

// Ways a quarantined target came back (payload by of source.target_restored).
const (
	RestoredByProbe = "probe"
	RestoredByOwner = "owner"
)

// targetsMigration is sources_runner v11 (ledger structure version 26, W29): the subject version of a source event,
// the source targets, and the partial index of events held by an item (Held, read when every item ends to record its
// closure fingerprints, §9.3).
var targetsMigration = store.Migration{
	Version: 11, Ledger: 26, Name: "ledger-v26-event-version-source-target",
	SQL: `ALTER TABLE sources_runner_event ADD COLUMN version TEXT NOT NULL DEFAULT '';
CREATE TABLE source_target (
	source      TEXT NOT NULL,
	target      TEXT NOT NULL,
	state       TEXT NOT NULL,
	status      TEXT NOT NULL DEFAULT '',
	code        TEXT NOT NULL DEFAULT '',
	fails       INTEGER NOT NULL DEFAULT 0,
	since       TEXT NOT NULL DEFAULT '',
	probe_after TEXT NOT NULL DEFAULT '',
	updated_at  TEXT NOT NULL,
	PRIMARY KEY (source, target)
) WITHOUT ROWID;
CREATE INDEX source_target_probe ON source_target(probe_after) WHERE state = 'quarantined';
CREATE INDEX sources_runner_event_item ON sources_runner_event(item, seq) WHERE item <> '';`,
}

// TargetRow is one row of source_target.
type TargetRow struct {
	Source     string     `json:"source"`
	Target     string     `json:"target"`
	State      string     `json:"state"`
	Status     string     `json:"status,omitempty"`
	Code       string     `json:"code,omitempty"`
	Fails      int        `json:"fails,omitempty"`
	Since      *time.Time `json:"since,omitempty"`
	ProbeAfter *time.Time `json:"probe_after,omitempty"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// stampLayout keeps the stored times sortable as text (nine fraction digits, UTC).
const stampLayout = "2006-01-02T15:04:05.000000000Z"

func stamp(t time.Time) string { return t.UTC().Format(stampLayout) }

func unstamp(s string) *time.Time {
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	return &t
}

const selectTargets = `SELECT source, target, state, status, code, fails, since, probe_after, updated_at FROM source_target `

func queryTargets(tx *store.Tx, where string, args ...any) ([]TargetRow, error) {
	r, err := tx.Query(selectTargets+where, args...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []TargetRow
	for r.Next() {
		var t TargetRow
		var fails int64
		var since, probe, updated string
		if err := r.Scan(&t.Source, &t.Target, &t.State, &t.Status, &t.Code, &fails, &since, &probe, &updated); err != nil {
			return nil, err
		}
		t.Fails, t.Since, t.ProbeAfter = int(fails), unstamp(since), unstamp(probe)
		if u := unstamp(updated); u != nil {
			t.UpdatedAt = *u
		}
		out = append(out, t)
	}
	return out, r.Err()
}

// Targets returns the targets of a source by id (the source page).
func Targets(tx *store.Tx, source string) ([]TargetRow, error) {
	return queryTargets(tx, `WHERE source = ? ORDER BY target`, source)
}

// Quarantined returns every quarantined target, oldest first (the health view), through source_target_probe.
func Quarantined(tx *store.Tx) ([]TargetRow, error) {
	return queryTargets(tx, `INDEXED BY source_target_probe WHERE state = 'quarantined' ORDER BY since, source, target`)
}

func putTarget(tx *store.Tx, t TargetRow) error {
	since, probe := "", ""
	if t.Since != nil {
		since = stamp(*t.Since)
	}
	if t.ProbeAfter != nil {
		probe = stamp(*t.ProbeAfter)
	}
	_, err := tx.Exec(`INSERT INTO source_target (source, target, state, status, code, fails, since, probe_after, updated_at) VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT (source, target) DO UPDATE SET state = excluded.state, status = excluded.status, code = excluded.code, fails = excluded.fails,
		since = excluded.since, probe_after = excluded.probe_after, updated_at = excluded.updated_at`,
		t.Source, t.Target, t.State, t.Status, t.Code, t.Fails, since, probe, stamp(t.UpdatedAt))
	return err
}

// skipAndProbe is what stdin tells the program at now (§9.2): the quarantined targets to leave out, and of them the ones
// due for their probe.
func skipAndProbe(tx *store.Tx, source string, now time.Time) (skip, probe []string, err error) {
	rows, err := queryTargets(tx, `WHERE source = ? AND state = 'quarantined' ORDER BY target`, source)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range rows {
		skip = append(skip, t.Target)
		if t.ProbeAfter == nil || !now.Before(*t.ProbeAfter) {
			probe = append(probe, t.Target)
		}
	}
	return skip, probe, nil
}

// settleTargets applies the targets a successful run reported (§9.2). Only rows whose state or count changes are
// written; quarantine and restore record their events on the source.
func settleTargets(c *command.Ctx, source string, reported []Target, at time.Time) error {
	if len(reported) == 0 {
		return nil
	}
	cur, err := queryTargets(c.Tx, `WHERE source = ?`, source)
	if err != nil {
		return err
	}
	have := map[string]TargetRow{}
	for _, t := range cur {
		have[t.Target] = t
	}
	for _, r := range reported {
		old, known := have[r.ID]
		next := old
		if !known {
			next = TargetRow{Source: source, Target: r.ID, State: TargetStateOK}
		}
		next.Status, next.Code = r.Status, r.Code
		switch r.Status {
		case TargetOK:
			next.State, next.Fails, next.Since, next.ProbeAfter = TargetStateOK, 0, nil, nil
		case TargetTransient:
			if old.State != TargetStateQuarantined {
				next.Fails++
				next.State = TargetStateFailing
				if next.Fails >= TargetTransientLimit {
					next.State = TargetStateQuarantined
				}
			}
		default: // gone, denied: quarantined at once
			next.State = TargetStateQuarantined
		}
		if next.State == TargetStateQuarantined {
			if old.State != TargetStateQuarantined {
				next.Since = &at
			}
			p := at.Add(TargetProbeEvery)
			next.ProbeAfter = &p
		}
		changed := !known || next.State != old.State || next.Fails != old.Fails || next.Status != old.Status || next.Code != old.Code
		if next.State == TargetStateQuarantined && old.State == TargetStateQuarantined {
			changed = changed || old.ProbeAfter == nil || !old.ProbeAfter.Equal(*next.ProbeAfter) // a failed probe moves the next one
		}
		if !changed {
			continue
		}
		next.UpdatedAt = at
		if err := putTarget(c.Tx, next); err != nil {
			return err
		}
		switch {
		case next.State == TargetStateQuarantined && old.State != TargetStateQuarantined:
			if err := targetEvent(c, domain.EvSourceTargetQuarantined, next, map[string]any{"status": next.Status, "code": next.Code, "fails": next.Fails}); err != nil {
				return err
			}
		case next.State == TargetStateOK && old.State == TargetStateQuarantined:
			if err := targetEvent(c, domain.EvSourceTargetRestored, next, map[string]any{"by": RestoredByProbe}); err != nil {
				return err
			}
		}
	}
	return nil
}

func targetEvent(c *command.Ctx, typ string, t TargetRow, extra map[string]any) error {
	p := map[string]any{"target": t.Target}
	for k, v := range extra {
		p[k] = v
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = c.Emit(domain.Event{Type: typ, Object: t.Source, Reason: typ + " " + t.Target, Payload: b})
	return err
}

// ExpireTargets deletes ok rows untouched since before (retention, §6.15); a target still read is reported again.
func ExpireTargets(tx *store.Tx, before time.Time) (int64, error) {
	return tx.Exec(`DELETE FROM source_target WHERE state = 'ok' AND updated_at < ?`, stamp(before))
}

type targetRef struct {
	ID     string `json:"id"`
	Target string `json:"target"`
}

func parseTargetRef(in json.RawMessage) (targetRef, error) {
	var v targetRef
	if err := json.Unmarshal(in, &v); err != nil {
		return v, domain.NewError(domain.CodeInvalidRequest, "bad input: "+err.Error(), "fix the request and retry")
	}
	if v.ID == "" || v.Target == "" {
		return v, domain.NewError(domain.CodeInvalidRequest, "id and target are required", "name the source and its target")
	}
	return v, nil
}

func targetOf(tx *store.Tx, in json.RawMessage) (TargetRow, error) {
	v, err := parseTargetRef(in)
	if err != nil {
		return TargetRow{}, err
	}
	rows, err := queryTargets(tx, `WHERE source = ? AND target = ?`, v.ID, v.Target)
	if err != nil {
		return TargetRow{}, err
	}
	if len(rows) == 0 {
		return TargetRow{}, domain.NewError(domain.CodeNotFound, "source "+v.ID+" has no target "+v.Target, "read the source's targets")
	}
	return rows[0], nil
}

func targetObject(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
	v, err := parseTargetRef(in)
	return authz.Object{ID: v.ID}, err
}

// ExcludeField names the config field of a source that holds the targets its program never reads (from the source's
// access declaration); empty when the program declares none.
type ExcludeField func(domain.Source) string

// targetSpecs are source.target_restore (lift a quarantine: the row goes back to ok, "Change everyday rules and
// reminders" like enabling a source) and source.target_exclude (write the target into the source's own exclusion
// field through the source configuration and drop the row, "Connect sources" like changing a source's configuration).
func targetSpecs(field ExcludeField) []command.Spec {
	restore := command.Spec{Name: CmdTargetRestore, Action: authz.ActionManageSource, Group: authz.GroupRules, Page: "/sources", Object: targetObject,
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			t, err := targetOf(tx, in)
			if err == nil && t.State != TargetStateQuarantined {
				err = domain.NewError(domain.CodeConflict, "target "+t.Target+" is not quarantined", "read the source's targets")
			}
			return err
		},
		Apply: func(c *command.Ctx) (any, error) {
			t, err := targetOf(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			t.State, t.Fails, t.Since, t.ProbeAfter, t.UpdatedAt = TargetStateOK, 0, nil, nil, c.Now()
			if err := putTarget(c.Tx, t); err != nil {
				return nil, err
			}
			return t, targetEvent(c, domain.EvSourceTargetRestored, t, map[string]any{"by": RestoredByOwner})
		}}
	exclude := command.Spec{Name: CmdTargetExclude, Action: authz.ActionManageSource, Group: authz.GroupConnect, Page: "/sources", Object: targetObject,
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			t, err := targetOf(tx, in)
			if err != nil {
				return err
			}
			src, err := registry.Get(tx, t.Source)
			if err != nil {
				return err
			}
			_, err = excluded(src, field, t.Target)
			return err
		},
		Apply: func(c *command.Ctx) (any, error) {
			t, err := targetOf(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			src, err := registry.Get(c.Tx, t.Source)
			if err != nil {
				return nil, err
			}
			cfg, err := excluded(src, field, t.Target)
			if err != nil {
				return nil, err
			}
			if _, err := registry.SetConfig(c, src.ID, cfg); err != nil {
				return nil, err
			}
			if _, err := c.Tx.Exec(`DELETE FROM source_target WHERE source = ? AND target = ?`, t.Source, t.Target); err != nil {
				return nil, err
			}
			return map[string]any{"source": t.Source, "target": t.Target, "excluded": true}, nil
		}}
	return []command.Spec{restore, exclude}
}

// excluded is the source's config with target added to its exclusion field (kept when already there).
func excluded(src domain.Source, field ExcludeField, target string) (json.RawMessage, error) {
	name := ""
	if field != nil {
		name = field(src)
	}
	if name == "" {
		return nil, domain.NewError(domain.CodeInvalidRequest, "source "+src.ID+" declares no exclusion configuration for its targets",
			"lift the quarantine instead, or change the source's configuration")
	}
	cfg := map[string]json.RawMessage{}
	if len(src.Config) > 0 {
		if err := json.Unmarshal(src.Config, &cfg); err != nil {
			return nil, domain.NewError(domain.CodeInvalidRequest, "source "+src.ID+" config is not a JSON object", "fix the source's configuration")
		}
	}
	var list []string
	if raw, ok := cfg[name]; ok && json.Unmarshal(raw, &list) != nil {
		return nil, domain.NewError(domain.CodeInvalidRequest, "config field "+name+" is not a list of ids", "fix the source's configuration")
	}
	if !slices.Contains(list, target) {
		list = append(list, target)
	}
	b, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	cfg[name] = b
	return json.Marshal(cfg)
}

// SubjectVersions gives the correlation keys of the source events an item holds (built from or attached to it) with
// the subject version of the latest such event on each key; keys whose events carry no version are left out. Items
// records them as closure fingerprints when the item ends (§9.3).
func SubjectVersions(tx *store.Tx, item string) ([]items.SubjectKey, error) {
	evs, err := Held(tx, item, nil)
	if err != nil {
		return nil, err
	}
	latest := map[string]items.SubjectKey{}
	var order []string
	for _, ev := range evs { // oldest first: a later event's version replaces an earlier one's
		if ev.Version == "" {
			continue
		}
		for _, k := range ev.CorrelationKeys {
			if _, ok := latest[k]; !ok {
				order = append(order, k)
			}
			latest[k] = items.SubjectKey{Domain: ev.DedupeKey.Domain, Key: k, Version: ev.Version}
		}
	}
	out := make([]items.SubjectKey, 0, len(order))
	for _, k := range order {
		out = append(out, latest[k])
	}
	return out, nil
}
