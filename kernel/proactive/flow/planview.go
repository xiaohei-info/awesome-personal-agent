package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// The plan read model (§7.3): GET /flows/{id}/plan, /plan/units/{unit} and /plan/revisions, read by the Web plan tab
// and apa flow units. Every state, depth and weight is computed here; callers only display it.

// MaxPlanPage is the largest page of plan units or revisions (a plan has at most MaxPlanUnits units).
const MaxPlanPage = MaxPlanUnits

// PlanFilter narrows GET /flows/{id}/plan: a unit state, a repo, the previous page's next_cursor and a page size
// (0: MaxPlanPage).
type PlanFilter struct {
	State, Repo, Cursor string
	Limit               int
}

// PlanRow is one unit of the plan view. Depth and weight are those of the plan as it is now (a revision's new
// dependencies included).
type PlanRow struct {
	ID     string       `json:"id"`
	Item   string       `json:"item"`
	Title  string       `json:"title"`
	State  string       `json:"state"`
	Phase  domain.Phase `json:"phase"`
	Depth  int          `json:"depth"`
	Seq    int          `json:"seq"`
	Weight int          `json:"weight"`
	Repo   string       `json:"repo,omitempty"`
	Deps   []string     `json:"deps,omitempty"`
	FixOf  []string     `json:"fix_of,omitempty"`
	FixFor string       `json:"fix_for,omitempty"`
	Held   bool         `json:"held,omitempty"`
	Parked bool         `json:"parked,omitempty"`
	// Complexity picks the role settings of the unit's turns.
	Complexity string `json:"complexity,omitempty"`
}

// FixesUse is the fix budget use of a plan: its fix units (fix_of set, dropped ones included) and the plan-wide cap.
type FixesUse struct {
	Used int `json:"used"`
	Max  int `json:"max"`
}

// PlanView is GET /flows/{id}/plan: the plan's revision, a draft not yet materialized, a revision waiting for the owner,
// unit counts per state over the whole plan, the fix budget use, and one page of units ordered by depth, then
// submission order. Total counts the units the filter keeps.
type PlanView struct {
	Flow       string         `json:"flow"`
	Rev        int            `json:"rev"`
	Draft      *PlanDraft     `json:"draft,omitempty"`
	Change     *PlanChange    `json:"change,omitempty"`
	Counts     map[string]int `json:"counts"`
	Fixes      FixesUse       `json:"fixes"`
	Total      int            `json:"total"`
	Units      []PlanRow      `json:"units"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// PlanUnitView is GET /flows/{id}/plan/units/{unit}: the unit's row, its brief (the unit item's body), its contract as
// the planning turn wrote it, its generic fields, the units that depend on it directly, and, once started, the
// progress of its subflow (the unit item, GET /flows/{item}).
type PlanUnitView struct {
	PlanRow
	Body       string          `json:"body"`
	Contract   json.RawMessage `json:"contract,omitempty"`
	Inputs     []string        `json:"inputs,omitempty"`
	Outputs    []string        `json:"outputs,omitempty"`
	Scope      []string        `json:"scope,omitempty"`
	Claims     []Claim         `json:"claims,omitempty"`
	Rev        int             `json:"rev"`
	Satisfies  bool            `json:"satisfies,omitempty"`
	Dropped    string          `json:"dropped,omitempty"`
	Dependents []string        `json:"dependents,omitempty"`
	Progress   *UnitView       `json:"progress,omitempty"`
}

// PlanRevision is one entry of a plan's history: flow.plan_set (revision 1) or flow.plan_amended, with its payload.
type PlanRevision struct {
	Seq     int64           `json:"seq"`
	At      time.Time       `json:"at"`
	Type    string          `json:"type"`
	By      string          `json:"by"`
	Reason  string          `json:"reason,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

// planFlow reads a flow for the plan views; not_found when the item is not a flow.
func planFlow(tx *store.Tx, id string) (Spec, error) {
	it, err := items.Get(tx, id)
	if err != nil {
		return Spec{}, err
	}
	sp, ok := specOf(it)
	if !ok {
		return Spec{}, domain.NewError(domain.CodeNotFound, id+" is not a flow", "start one with apa flow start")
	}
	return sp, nil
}

// planRows reads the units of a flow's plan as rows, in submission order, with the plan's current depth and weight.
func planRows(tx *store.Tx, flow string) ([]PlanRow, error) {
	facts, err := unitFacts(tx, flow)
	if err != nil {
		return nil, err
	}
	laid := layout(planOf(facts), nil) // the plan is acyclic (invariant 30)
	out := make([]PlanRow, len(facts))
	for i, u := range facts {
		out[i] = PlanRow{ID: u.ID, Item: u.Item, Title: u.Title, State: u.State, Phase: u.Phase, Depth: laid[i].Depth, Seq: u.Seq,
			Weight: laid[i].Weight, Repo: u.Repo, Deps: u.Deps, FixOf: u.FixOf, FixFor: u.FixFor, Held: u.Held, Parked: u.Parked, Complexity: u.Complexity}
	}
	return out, nil
}

func pageSize(limit int) (int, error) {
	switch {
	case limit == 0:
		return MaxPlanPage, nil
	case limit < 1 || limit > MaxPlanPage:
		return 0, invalid(fmt.Sprintf("limit must be 1 to %d", MaxPlanPage))
	}
	return limit, nil
}

// PlanView reads one page of a flow's plan. A flow whose plan is not materialized has revision 0 and no units.
func (s *Service) PlanView(tx *store.Tx, id string, f PlanFilter) (PlanView, error) {
	limit, err := pageSize(f.Limit)
	if err != nil {
		return PlanView{}, err
	}
	if f.State != "" && !slices.Contains([]string{UnitPending, UnitRunning, UnitDone, UnitDropped, UnitSkipped}, f.State) {
		return PlanView{}, invalid("state must be pending, running, done, dropped or skipped")
	}
	var after [2]int // depth, seq of the last row of the previous page
	if f.Cursor != "" {
		if _, err := fmt.Sscanf(f.Cursor, "%d.%d", &after[0], &after[1]); err != nil || after[0] < 0 || after[1] < 0 || f.Cursor != fmt.Sprintf("%d.%d", after[0], after[1]) {
			return PlanView{}, invalid("cursor must be the next_cursor of the previous page")
		}
	}
	sp, err := planFlow(tx, id)
	if err != nil {
		return PlanView{}, err
	}
	v := PlanView{Flow: id, Counts: map[string]int{}, Fixes: FixesUse{Max: sp.Budget.fixesMax(0)}, Units: []PlanRow{}}
	if p := sp.State.Plan; p != nil {
		v.Rev, v.Draft, v.Change = p.Rev, p.Draft, p.Change
	}
	if v.Rev == 0 {
		return v, nil
	}
	rows, err := planRows(tx, id)
	if err != nil {
		return v, err
	}
	slices.SortStableFunc(rows, func(a, b PlanRow) int {
		if a.Depth != b.Depth {
			return a.Depth - b.Depth
		}
		return a.Seq - b.Seq
	})
	live := 0
	for _, r := range rows {
		v.Counts[r.State]++
		if len(r.FixOf) > 0 {
			v.Fixes.Used++
		} else if r.State != UnitDropped && r.State != UnitSkipped {
			live++
		}
		if (f.State != "" && r.State != f.State) || (f.Repo != "" && r.Repo != f.Repo) {
			continue
		}
		v.Total++
		if f.Cursor != "" && (r.Depth < after[0] || r.Depth == after[0] && r.Seq <= after[1]) {
			continue
		}
		if len(v.Units) == limit {
			last := v.Units[limit-1]
			v.NextCursor = fmt.Sprintf("%d.%d", last.Depth, last.Seq)
			continue
		}
		v.Units = append(v.Units, r)
	}
	v.Fixes.Max = sp.Budget.fixesMax(live)
	return v, nil
}

// PlanUnit reads one unit of a flow's plan, named by its plan id or its item id.
func (s *Service) PlanUnit(tx *store.Tx, id, unit string) (PlanUnitView, error) {
	if _, err := planFlow(tx, id); err != nil {
		return PlanUnitView{}, err
	}
	rows, err := planRows(tx, id)
	if err != nil {
		return PlanUnitView{}, err
	}
	i := slices.IndexFunc(rows, func(r PlanRow) bool { return r.ID == unit || r.Item == unit })
	if i < 0 {
		return PlanUnitView{}, domain.NewError(domain.CodeNotFound, "flow "+id+" has no plan unit "+unit, "list the units with apa flow units "+id)
	}
	v := PlanUnitView{PlanRow: rows[i]}
	for _, r := range rows {
		if slices.Contains(r.Deps, v.ID) {
			v.Dependents = append(v.Dependents, r.ID)
		}
	}
	it, err := items.Get(tx, v.Item)
	if err != nil {
		return v, err
	}
	us, _ := unitSpecOf(it)
	v.Body, v.Contract, v.Inputs, v.Outputs, v.Scope, v.Claims = it.Body, us.Contract, us.Inputs, us.Outputs, us.Scope, us.Claims
	v.Rev, v.Satisfies, v.Dropped = us.Rev, us.Satisfies, us.Dropped
	if _, started := specOf(it); started { // a unit dropped or skipped before it started has no flow to show
		uv, err := s.unitView(tx, UnitRow{ID: v.ID, Title: v.Title, Deps: v.Deps, Item: v.Item, State: v.State})
		if err != nil {
			return v, err
		}
		v.Progress = &uv
	}
	return v, nil
}

// PlanRevisions reads a flow's plan history from its events (flow.plan_set, flow.plan_amended), oldest first, after
// the previous page's next_cursor; limit 0 is MaxPlanPage. A revision waiting for the owner is not in it until applied
// (PlanView.Change).
func (s *Service) PlanRevisions(tx *store.Tx, id, cursor string, limit int) (revs []PlanRevision, next string, err error) {
	if limit, err = pageSize(limit); err != nil {
		return nil, "", err
	}
	var after int64
	if cursor != "" {
		if after, err = strconv.ParseInt(cursor, 10, 64); err != nil || after < 0 {
			return nil, "", invalid("cursor must be the next_cursor of the previous page")
		}
	}
	if _, err := planFlow(tx, id); err != nil {
		return nil, "", err
	}
	es, err := eventlog.Query(tx, eventlog.Filter{Object: id, Types: []string{domain.EvFlowPlanSet, domain.EvFlowPlanAmended}}, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	if len(es) > limit {
		es = es[:limit]
		next = strconv.FormatInt(es[limit-1].Event.Seq, 10)
	}
	revs = make([]PlanRevision, len(es))
	for i, e := range es {
		revs[i] = PlanRevision{Seq: e.Event.Seq, At: e.Event.At, Type: e.Event.Type, By: e.Event.Actor.Principal, Reason: e.Event.Reason, Payload: e.Event.Payload}
	}
	return revs, next, nil
}
