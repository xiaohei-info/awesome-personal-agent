package flow

import (
	"slices"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// TurnView is one turn of a flow in the flow view: summaries only; the result body is read through the item.
type TurnView struct {
	ID         string       `json:"id"`
	No         int          `json:"no"`
	Gen        int          `json:"gen"`
	Step       string       `json:"step"`
	Executor   string       `json:"executor,omitempty"`
	Phase      domain.Phase `json:"phase"`
	Conclusion Conclusion   `json:"conclusion,omitempty"`
	Summary    string       `json:"summary,omitempty"`
	Evidence   []string     `json:"evidence,omitempty"`
	// Assumptions and Rollback are the delivery note the turn reported (for acceptance).
	Assumptions []string  `json:"assumptions,omitempty"`
	Rollback    string    `json:"rollback,omitempty"`
	Supplement  bool      `json:"supplement,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Older is true for a turn of an earlier generation (for reference only); History for a migrated goal round.
	Older   bool `json:"older,omitempty"`
	History bool `json:"history,omitempty"`
}

// View is GET /flows/{id}: what the flow view shows (§9.2 of the W29 design).
type View struct {
	ID         string                `json:"id"`
	Title      string                `json:"title"`
	Project    string                `json:"project,omitempty"`
	Phase      domain.Phase          `json:"phase"`
	Flow       Spec                  `json:"flow"`
	Subjects   []string              `json:"subjects"`
	NextPeriod *time.Time            `json:"next_period,omitempty"`
	Turns      []TurnView            `json:"turns"`
	Permits    []decisions.PermitRow `json:"permits"`
	Ask        *domain.Ask           `json:"ask,omitempty"`
	Guaranteed bool                  `json:"guaranteed"`
	// Units are the units of the expand or subflow step in progress (playbook flows), with the phase of each subflow.
	Units []UnitView `json:"units"`
	// Failover is who flow.failover would run the turn in flight on now; absent when it cannot switch.
	Failover *FailoverView `json:"failover,omitempty"`
}

// FailoverView is the executor a switch of the turn in flight goes to, with the turn's role and runner.
type FailoverView struct {
	To     string `json:"to"`
	Role   string `json:"role"`
	Runner string `json:"runner"`
}

// UnitView is one unit in the flow view: its dependencies, state and subflow.
type UnitView struct {
	UnitState
	Phase domain.Phase `json:"phase,omitempty"`
}

// Show reads one flow; not_found when the item is not a flow.
func (s *Service) Show(tx *store.Tx, id string) (View, error) {
	it, err := items.Get(tx, id)
	if err != nil {
		return View{}, err
	}
	sp, ok := specOf(it)
	if !ok {
		return View{}, domain.NewError(domain.CodeNotFound, id+" is not a flow", "start one with apa flow start")
	}
	v := View{ID: it.ID, Title: it.Title, Project: it.Project, Phase: it.Phase, Flow: sp, Subjects: []string{}, Turns: []TurnView{}, Ask: it.Ask,
		Units: []UnitView{}}
	for _, u := range sp.State.Units {
		uv := UnitView{UnitState: u}
		if u.Item != "" {
			if ui, err := items.Get(tx, u.Item); err == nil {
				uv.Phase = ui.Phase
			} else if !notFound(err) {
				return v, err
			}
		}
		v.Units = append(v.Units, uv)
	}
	keys, err := items.Correlations(tx, it.ID)
	if err != nil {
		return v, err
	}
	for _, k := range keys {
		v.Subjects = append(v.Subjects, k.Key)
	}
	if w := sp.State.Wait; w != nil && w.Kind == WaitCadence {
		v.NextPeriod = w.Until
	}
	kids, err := items.Children(tx, it.ID)
	if err != nil {
		return v, err
	}
	for _, k := range kids {
		switch k.Kind {
		case domain.KindFlowTurn:
			ts, res, _ := turnOf(k)
			tv := TurnView{ID: k.ID, No: ts.No, Gen: ts.Gen, Step: ts.Step, Executor: ts.Executor, Phase: k.Phase, Supplement: ts.Supplement,
				CreatedAt: k.CreatedAt, UpdatedAt: k.UpdatedAt, Older: ts.Gen < sp.State.Gen}
			if res != nil {
				tv.Conclusion, tv.Summary, tv.Evidence = res.Conclusion, firstLine(res.Summary), res.Evidence
				tv.Assumptions, tv.Rollback = res.Assumptions, res.Rollback
			}
			v.Turns = append(v.Turns, tv)
		case domain.KindGoalRound:
			v.Turns = append(v.Turns, TurnView{ID: k.ID, Phase: k.Phase, Summary: k.Summary, CreatedAt: k.CreatedAt, UpdatedAt: k.UpdatedAt, History: true})
		}
	}
	slices.SortStableFunc(v.Turns, func(a, b TurnView) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if v.Permits, err = decisions.FlowPermits(tx, it.ID); err != nil {
		return v, err
	}
	if v.Permits == nil {
		v.Permits = []decisions.PermitRow{}
	}
	if v.Guaranteed, err = Guarantee(tx, it); err != nil {
		return v, err
	}
	if failoverRefusal(it, sp, "") == nil {
		to, err := s.failoverTo(tx, it, sp)
		if err != nil {
			return v, err
		}
		if to != "" {
			v.Failover = &FailoverView{To: to, Role: sp.State.Turn.Role, Runner: sp.State.Turn.Runner}
		}
	}
	return v, nil
}

// Summary is one row of GET /flows.
type Summary struct {
	ID          string       `json:"id"`
	Title       string       `json:"title"`
	Project     string       `json:"project,omitempty"`
	Phase       domain.Phase `json:"phase"`
	Driver      Driver       `json:"driver"`
	Coordinator string       `json:"coordinator,omitempty"`
	Playbook    string       `json:"playbook,omitempty"`
	Step        string       `json:"step,omitempty"`
	Gen         int          `json:"gen"`
	Turns       int          `json:"turns"`
	Wait        string       `json:"wait,omitempty"`
	UpdatedAt   time.Time    `json:"updated_at"`
}

// List returns the active flows as summaries, optionally of one project and in one phase (read through the
// active-flow partial index).
func List(tx *store.Tx, project string, phase domain.Phase) ([]Summary, error) {
	var fs []domain.Item
	var err error
	if project != "" {
		fs, err = items.ActiveFlowsOf(tx, project)
	} else {
		fs, err = items.ActiveFlows(tx)
	}
	if err != nil {
		return nil, err
	}
	out := []Summary{}
	for _, it := range fs {
		if phase != "" && it.Phase != phase {
			continue
		}
		sp, _ := specOf(it)
		s := Summary{ID: it.ID, Title: it.Title, Project: it.Project, Phase: it.Phase, Driver: sp.Driver, Coordinator: sp.Coordinator,
			Playbook: sp.Playbook, Gen: sp.State.Gen, Turns: sp.State.Turns, UpdatedAt: it.UpdatedAt}
		if sp.Driver == DriverPlaybook {
			s.Step = sp.State.Step
		}
		if sp.State.Wait != nil {
			s.Wait = sp.State.Wait.Kind
		}
		out = append(out, s)
	}
	return out, nil
}
