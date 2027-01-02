package flow

import (
	"errors"
	"slices"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Risk buckets of a flow summary (sorted stuck -> needs_you -> normal in the Web overview).
const (
	RiskStuck    = "stuck"
	RiskNeedsYou = "needs_you"
	RiskNormal   = "normal"
)

// RunBrief is the live run metadata of a turn in flight, for the flow detail panel and liveness probing.
type RunBrief struct {
	ID        string          `json:"id"`
	State     domain.RunState `json:"state"`
	StartedAt *time.Time      `json:"started_at,omitempty"`
	Model     string          `json:"model,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Steerable bool            `json:"steerable,omitempty"`
}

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
	// Assumptions, Rollback and Verification are the delivery note the turn reported (for acceptance).
	Assumptions  []string  `json:"assumptions,omitempty"`
	Rollback     string    `json:"rollback,omitempty"`
	Verification string    `json:"verification,omitempty"`
	Blockers     []Finding `json:"blockers,omitempty"`
	Supplement   bool      `json:"supplement,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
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
	CreatedAt  time.Time             `json:"created_at"`
	UpdatedAt  time.Time             `json:"updated_at"`
	Flow       Spec                  `json:"flow"`
	Subjects   []string              `json:"subjects"`
	NextPeriod *time.Time            `json:"next_period,omitempty"`
	Turns      []TurnView            `json:"turns"`
	Permits    []decisions.PermitRow `json:"permits"`
	Ask        *domain.Ask           `json:"ask,omitempty"`
	Guaranteed bool                  `json:"guaranteed"`
	// CurrentRun is the live run of the turn in flight, when one exists.
	CurrentRun *RunBrief `json:"current_run,omitempty"`
	// Blockers are the open blocking findings from the latest review turn, when any are open.
	Blockers []Finding `json:"blockers,omitempty"`
	// Units are the units of the expand or subflow step in progress (playbook flows), with inline progress of each subflow.
	Units []UnitView `json:"units"`
	// Failover is who flow.failover would run the turn in flight on now; absent when it cannot switch.
	Failover *FailoverView `json:"failover,omitempty"`
	// Roles are who plays each role now, with its model and thinking level (playbook flows).
	Roles []RoleView `json:"roles,omitempty"`
}

// FailoverView is the executor a switch of the turn in flight goes to, with the turn's role and runner.
type FailoverView struct {
	To     string `json:"to"`
	Role   string `json:"role"`
	Runner string `json:"runner"`
}

// UnitRow is one unit as the flow views list it: its dependencies, its item and its state (pending, running, done,
// dropped or skipped).
type UnitRow struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Deps  []string `json:"deps,omitempty"`
	Item  string   `json:"item,omitempty"`
	State string   `json:"state"`
}

// UnitView is one unit in the flow view: its dependencies, state, subflow phase and inline progress.
type UnitView struct {
	UnitRow
	Phase        domain.Phase    `json:"phase,omitempty"`
	Step         string          `json:"step,omitempty"`
	Steps        []string        `json:"steps,omitempty"`
	Turns        int             `json:"turns,omitempty"`
	MaxTurns     int             `json:"max_turns,omitempty"`
	Rework       int             `json:"rework,omitempty"`
	MaxRework    int             `json:"max_rework,omitempty"`
	Idle         int             `json:"idle,omitempty"`
	MaxIdle      int             `json:"max_idle,omitempty"`
	OpenBlockers int             `json:"open_blockers,omitempty"`
	Blockers     []Finding       `json:"blockers,omitempty"`
	Wait         string          `json:"wait,omitempty"`
	Ask          *domain.Ask     `json:"ask,omitempty"`
	AskClass     domain.AskClass `json:"ask_class,omitempty"`
	Executor     string          `json:"executor,omitempty"`
	TurnID       string          `json:"turn_id,omitempty"`
	TurnNo       int             `json:"turn_no,omitempty"`
	Run          *RunBrief       `json:"run,omitempty"`
	Failover     *FailoverView   `json:"failover,omitempty"`
	Commit       string          `json:"commit,omitempty"`
	UpdatedAt    *time.Time      `json:"updated_at,omitempty"`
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
	v := View{
		ID: it.ID, Title: it.Title, Project: it.Project, Phase: it.Phase,
		CreatedAt: it.CreatedAt, UpdatedAt: it.UpdatedAt,
		Flow: sp, Subjects: []string{}, Turns: []TurnView{}, Ask: it.Ask, Units: []UnitView{},
	}
	if v.Roles, err = s.roleViews(tx, it, sp); err != nil {
		return v, err
	}
	rows, err := unitRows(tx, it.ID, sp)
	if err != nil {
		return v, err
	}
	for _, u := range rows {
		uv, err := s.unitView(tx, u)
		if err != nil {
			return v, err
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
	var reviewedTurnID string
	if sp.State.Review != nil && sp.State.Review.Gen == sp.State.Gen && sp.State.Review.Open > 0 {
		reviewedTurnID = sp.State.Review.ReviewedTurn
	}
	for _, k := range kids {
		switch k.Kind {
		case domain.KindFlowTurn:
			ts, res, _ := turnOf(k)
			tv := TurnView{
				ID: k.ID, No: ts.No, Gen: ts.Gen, Step: ts.Step, Executor: ts.Executor, Phase: k.Phase, Supplement: ts.Supplement,
				CreatedAt: k.CreatedAt, UpdatedAt: k.UpdatedAt, Older: ts.Gen < sp.State.Gen,
			}
			if res != nil {
				tv.Conclusion, tv.Summary, tv.Evidence = res.Conclusion, firstLine(res.Summary), res.Evidence
				tv.Assumptions, tv.Rollback, tv.Verification = res.Assumptions, res.Rollback, firstLine(res.Verification)
				tv.Blockers = blockingFindings(res.Findings)
				if reviewedTurnID != "" && k.ID == reviewedTurnID {
					v.Blockers = sp.State.blockers(ts.Step, res.Findings)
				}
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
	if sp.State.Turn != nil && sp.State.Turn.Run != "" {
		if v.CurrentRun, err = runBrief(tx, sp.State.Turn.Run); err != nil {
			return v, err
		}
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

// unitRows are the units of a flow's plan, in submission order, or the child of the subflow step it waits on.
func unitRows(tx *store.Tx, flow string, sp Spec) ([]UnitRow, error) {
	if w := sp.State.Wait; w != nil && w.Kind == WaitUnits && len(w.Children) > 0 {
		state := UnitRunning
		if c, err := items.Get(tx, w.Children[0]); err == nil && c.Phase.Terminal() {
			state = map[bool]string{true: UnitDone, false: UnitDropped}[c.Phase == domain.PhaseDone]
		} else if err != nil && !notFound(err) {
			return nil, err
		}
		return []UnitRow{{ID: w.Ref, Title: w.Ref, Item: w.Children[0], State: state}}, nil
	}
	if p := sp.State.Plan; p == nil || p.Rev == 0 {
		return nil, nil
	}
	fs, err := unitFacts(tx, flow)
	if err != nil {
		return nil, err
	}
	out := make([]UnitRow, len(fs))
	for i, u := range fs {
		out[i] = UnitRow{ID: u.ID, Title: u.Title, Deps: u.Deps, Item: u.Item, State: u.State}
	}
	return out, nil
}

func (s *Service) unitView(tx *store.Tx, u UnitRow) (UnitView, error) {
	uv := UnitView{UnitRow: u}
	if u.State == UnitPending || u.Item == "" {
		return uv, nil
	}
	ui, err := items.Get(tx, u.Item)
	if err != nil {
		if notFound(err) {
			return uv, nil
		}
		return uv, err
	}
	uv.Phase = ui.Phase
	updated := ui.UpdatedAt
	uv.UpdatedAt = &updated
	usp, ok := specOf(ui)
	if !ok {
		return uv, nil
	}
	uv.Step = usp.State.Step
	if usp.Graph != nil {
		uv.Steps = make([]string, len(usp.Graph.Steps))
		for i, st := range usp.Graph.Steps {
			uv.Steps[i] = st.ID
		}
	}
	uv.Turns = usp.State.Turns
	uv.MaxTurns = usp.Budget.MaxTurns + usp.State.GrantedTurns
	uv.Rework = maxAgain(usp.State.Again, usp.State.Step)
	uv.MaxRework = usp.Budget.MaxAgain
	uv.Idle = usp.State.Idle
	uv.MaxIdle = usp.Budget.MaxIdle
	if usp.State.Wait != nil {
		uv.Wait = usp.State.Wait.Kind
	}
	if usp.State.Handoff != nil {
		uv.Commit = usp.State.Handoff.Commit
	}
	if ui.Phase == domain.PhaseNeedsInput && ui.Ask != nil && ui.Ask.Resolution == nil {
		uv.Ask = ui.Ask
		if usp.State.Asked != nil {
			uv.AskClass = usp.State.Asked.Class
		}
	}
	if usp.State.Review != nil && usp.State.Review.Gen == usp.State.Gen && usp.State.Review.Open > 0 {
		uv.OpenBlockers = usp.State.Review.Open
		if usp.State.Review.ReviewedTurn != "" {
			if rt, err := items.Get(tx, usp.State.Review.ReviewedTurn); err == nil {
				if ts, res, ok := turnOf(rt); ok && res != nil {
					uv.Blockers = usp.State.blockers(ts.Step, res.Findings)
				}
			} else if !notFound(err) {
				return uv, err
			}
		}
	}
	if t := usp.State.Turn; t != nil {
		uv.Executor = t.Executor
		uv.TurnID = t.ID
		uv.TurnNo = t.No
		if t.Run != "" {
			rb, err := runBrief(tx, t.Run)
			if err != nil {
				return uv, err
			}
			uv.Run = rb
		}
	}
	if failoverRefusal(ui, usp, "") == nil {
		to, err := s.failoverTo(tx, ui, usp)
		if err != nil {
			return uv, err
		}
		if to != "" {
			uv.Failover = &FailoverView{To: to, Role: usp.State.Turn.Role, Runner: usp.State.Turn.Runner}
		}
	}
	return uv, nil
}

func runBrief(tx *store.Tx, runID string) (*RunBrief, error) {
	rec, err := proc.Get(tx, runID)
	if err != nil {
		if errors.Is(err, proc.ErrNoSuchRun) {
			return nil, nil
		}
		return nil, err
	}
	return briefFromRun(rec.Run), nil
}

func briefFromRun(r domain.Run) *RunBrief {
	rb := &RunBrief{
		ID:        r.ID,
		State:     r.State,
		StartedAt: r.StartedAt,
		Steerable: r.Steerable,
	}
	if r.AgentSnapshot != nil {
		if r.ReportedModel != "" {
			rb.Model = r.ReportedModel
		} else {
			rb.Model = r.ConfiguredModel
		}
		if r.ReportedThinking != "" {
			rb.Thinking = r.ReportedThinking
		} else {
			rb.Thinking = r.ConfiguredThinking
		}
	}
	return rb
}

func blockingFindings(fs []Finding) []Finding {
	var out []Finding
	for _, f := range fs {
		if isBlockingFinding(f) {
			out = append(out, f)
		}
	}
	return out
}

func maxAgain(again map[string]int, step string) int {
	if len(again) == 0 {
		return 0
	}
	if n := again[step]; n > 0 {
		return n
	}
	best := 0
	for _, n := range again {
		if n > best {
			best = n
		}
	}
	return best
}

// UnitsSummary counts the units of an expand step in a flow list summary.
type UnitsSummary struct {
	Total      int `json:"total"`
	Done       int `json:"done"`
	Running    int `json:"running"`
	NeedsOwner int `json:"needs_owner,omitempty"`
	Pending    int `json:"pending,omitempty"`
	Dropped    int `json:"dropped,omitempty"`
}

// ActiveRunRef identifies an active run owned by a flow (or one of its running unit subflows) for liveness probing.
type ActiveRunRef struct {
	Run       string     `json:"run"`
	Turn      string     `json:"turn,omitempty"`
	Unit      string     `json:"unit,omitempty"`
	UnitTitle string     `json:"unit_title,omitempty"`
	Step      string     `json:"step,omitempty"`
	Executor  string     `json:"executor,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
}

// Summary is one row of GET /flows.
type Summary struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Project     string          `json:"project,omitempty"`
	Phase       domain.Phase    `json:"phase"`
	Driver      Driver          `json:"driver"`
	Coordinator string          `json:"coordinator,omitempty"`
	Playbook    string          `json:"playbook,omitempty"`
	Step        string          `json:"step,omitempty"`
	StepIndex   int             `json:"step_index,omitempty"`
	StepTotal   int             `json:"step_total,omitempty"`
	Gen         int             `json:"gen"`
	Turns       int             `json:"turns"`
	MaxTurns    int             `json:"max_turns,omitempty"`
	Wait        string          `json:"wait,omitempty"`
	ParentFlow  string          `json:"parent_flow,omitempty"`
	Origin      string          `json:"origin,omitempty"`
	Subjects    []string        `json:"subjects,omitempty"`
	TrainReason string          `json:"train_reason,omitempty"`
	AskCode     domain.AskCode  `json:"ask_code,omitempty"`
	AskClass    domain.AskClass `json:"ask_class,omitempty"`
	AskSummary  string          `json:"ask_summary,omitempty"`
	Units       *UnitsSummary   `json:"units,omitempty"`
	ActiveRuns  []ActiveRunRef  `json:"active_runs,omitempty"`
	Risk        string          `json:"risk,omitempty"`
	Guaranteed  bool            `json:"guaranteed"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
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
	byID := make(map[string]domain.Item, len(fs))
	ids := make([]string, 0, len(fs))
	for _, it := range fs {
		byID[it.ID] = it
		if phase == "" || it.Phase == phase {
			ids = append(ids, it.ID)
		}
	}
	subjectsByID, err := items.CorrelationsMany(tx, ids)
	if err != nil {
		return nil, err
	}
	unfinished, err := proc.Unfinished(tx)
	if err != nil {
		return nil, err
	}
	// Only running runs are exposed in active_runs for liveness probing: queued runs return unsupported
	// and must not be prematurely cached as unsupported by clients.
	runByID := make(map[string]domain.Run, len(unfinished))
	for _, rec := range unfinished {
		if rec.Run.State == domain.RunRunning {
			runByID[rec.Run.ID] = rec.Run
		}
	}
	out := []Summary{}
	for _, it := range fs {
		if phase != "" && it.Phase != phase {
			continue
		}
		sp, _ := specOf(it)
		guaranteed, err := Guarantee(tx, it)
		if err != nil {
			return nil, err
		}
		s := Summary{
			ID: it.ID, Title: it.Title, Project: it.Project, Phase: it.Phase,
			Driver: sp.Driver, Coordinator: sp.Coordinator, Playbook: sp.Playbook,
			Gen: sp.State.Gen, Turns: sp.State.Turns, MaxTurns: sp.Budget.MaxTurns + sp.State.GrantedTurns,
			ParentFlow: sp.ParentFlow, Origin: sp.Origin,
			Subjects:   subjectsByID[it.ID],
			Guaranteed: guaranteed,
			CreatedAt:  it.CreatedAt, UpdatedAt: it.UpdatedAt,
		}
		if sp.Driver == DriverPlaybook {
			s.Step = sp.State.Step
			if sp.Graph != nil && len(sp.Graph.Steps) > 0 {
				s.StepTotal = len(sp.Graph.Steps)
				for i, st := range sp.Graph.Steps {
					if st.ID == sp.State.Step {
						s.StepIndex = i + 1
						break
					}
				}
			}
		}
		if sp.State.Wait != nil {
			s.Wait = sp.State.Wait.Kind
		}
		if sp.Train != nil {
			s.TrainReason = sp.Train.Reason
		}
		if it.Phase == domain.PhaseNeedsInput && it.Ask != nil && it.Ask.Resolution == nil {
			s.AskCode = it.Ask.Code
			s.AskSummary = firstLine(it.Ask.Question)
			if sp.State.Asked != nil {
				s.AskClass = sp.State.Asked.Class
			}
		}
		if t := sp.State.Turn; t != nil && t.Run != "" {
			if r, ok := runByID[t.Run]; ok {
				s.ActiveRuns = append(s.ActiveRuns, ActiveRunRef{
					Run: r.ID, Turn: t.ID, Step: t.Step, Executor: t.Executor, StartedAt: r.StartedAt,
				})
			}
		}
		unitStuck := false
		if p := sp.State.Plan; p != nil && p.Rev > 0 {
			units, err := items.UnitsOf(tx, it.ID)
			if err != nil {
				return nil, err
			}
			us := &UnitsSummary{}
			for _, ui := range units {
				spec, ok := unitSpecOf(ui)
				if !ok {
					continue
				}
				us.Total++
				switch state, _ := unitState(ui, spec); state {
				case UnitDone:
					us.Done++
				case UnitPending:
					us.Pending++
				case UnitDropped, UnitSkipped:
					us.Dropped++
				case UnitRunning:
					if ui.Phase == domain.PhaseNeedsInput || ui.Phase == domain.PhaseReview {
						us.NeedsOwner++
					} else {
						us.Running++
					}
					if ug, err := Guarantee(tx, ui); err == nil && !ug {
						unitStuck = true
					}
					if ui.Phase == domain.PhaseNeedsInput && isStuckAsk(ui.Ask) {
						unitStuck = true
					}
					if usp, has := specOf(ui); has && usp.State.Turn != nil && usp.State.Turn.Run != "" {
						if r, live := runByID[usp.State.Turn.Run]; live {
							s.ActiveRuns = append(s.ActiveRuns, ActiveRunRef{
								Run: r.ID, Turn: usp.State.Turn.ID, Unit: spec.ID, UnitTitle: ui.Title,
								Step: usp.State.Turn.Step, Executor: usp.State.Turn.Executor, StartedAt: r.StartedAt,
							})
						}
					}
				}
			}
			s.Units = us
		}
		s.Risk = classifyRisk(it, guaranteed, unitStuck, s.Units)
		out = append(out, s)
	}
	return out, nil
}

func isStuckAsk(ask *domain.Ask) bool {
	if ask == nil || ask.Resolution != nil {
		return false
	}
	switch ask.Code {
	case domain.AskFlowBudgetExhausted, domain.AskFlowIdle, domain.AskFlowNotConverging,
		domain.AskFlowWaitTimeout, domain.AskFlowNoReport, domain.AskFlowRunFailed,
		domain.AskFlowViolation, domain.AskFlowStepFailed:
		return true
	}
	return false
}

func classifyRisk(it domain.Item, guaranteed, unitStuck bool, units *UnitsSummary) string {
	if !guaranteed || unitStuck || (it.Phase == domain.PhaseNeedsInput && isStuckAsk(it.Ask)) {
		return RiskStuck
	}
	if it.Phase == domain.PhaseNeedsInput || it.Phase == domain.PhaseReview || (units != nil && units.NeedsOwner > 0) {
		return RiskNeedsYou
	}
	return RiskNormal
}
