// Package flow is the flow engine of Proactive (design §7.3, W29, Decision 138): it moves flows forward one turn at a
// time. A flow is an item with spec.flow. This package holds the pure state machine (Decide), the internal command
// flow.step that applies one decision in one write transaction, the signal intake (a cursor over the live event log,
// woken after each commit), its timers, the maintenance scan with the wake-guarantee check (Guarantee), the
// deterministic turn brief and the one-time migration of goals.
//
// It does not judge whether to ask (Decisions does, through the effective autonomy values it is handed), starts no
// process (turns are queued through the one launch path of background runs and started by the outcall invoker after
// commit), and writes other modules' data only through their in-transaction functions (items.Revise, items.Create,
// decisions.Permit…). No kernel package imports it except the assembly and its own API and CLI entries.
package flow

import (
	"bytes"
	"encoding/json"
	"slices"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// Driver is how a flow decides its next step.
type Driver string

const (
	DriverCoordinator Driver = "coordinator" // one coordinator executor decides each next step itself
	DriverPlaybook    Driver = "playbook"    // a closed graph of steps declared by a pack (S5, Appendix C.6a)
)

// StepTurn is the only step of a coordinator flow.
const StepTurn = "turn"

// Conclusion is the verdict of a turn result.
type Conclusion string

const (
	ResAdvance Conclusion = "advance"
	ResAgain   Conclusion = "again"
	ResDone    Conclusion = "done"
	ResWait    Conclusion = "wait"
	ResDecide  Conclusion = "decide"
	ResFail    Conclusion = "fail"
)

// Kernel bounds and defaults (§7.3, Appendix C.6a).
const (
	DefaultMaxTurns    = 20
	DefaultMaxAgain    = 3
	DefaultMaxIdle     = 2
	DefaultMaxParallel = 3
	MaxTurnsCap        = 100
	MaxAgainCap        = 10
	MaxParallelCap     = 8
	// MaxTransientRetries is how many times a turn whose run failed transiently is started again.
	MaxTransientRetries = 2
	// MoreTurns is what answering "more turns" on a budget hand-back grants.
	MoreTurns = 5
	// Capacity wait bounds (G5, §7.3): margin added to the earliest retry_after, exponential backoff when no executor
	// reports a reset time (300s -> 600s -> 1200s -> 1800s), and the 12-hour cumulative breaker from capacity_since.
	CapacityWaitMargin  = 60 * time.Second
	CapacityBackoffInit = 300 * time.Second
	CapacityBackoffMax  = 1800 * time.Second
	CapacityMaxWait     = 12 * time.Hour
)

// Wait limits of waits the kernel does not govern (§6.14 item 24, §7.3).
const (
	ChildrenWait = 24 * time.Hour
	FactWait     = 7 * 24 * time.Hour
	TimeWaitMax  = 30 * 24 * time.Hour
	CoalesceWait = 30 * time.Second
)

// Size limits (§3.2, §3.3 of the W29 design).
const (
	MaxSpecBytes   = 16 << 10
	MaxResultBytes = 64 << 10
	MaxSummary     = 4000
	// Delivery note (Result.Assumptions, Result.Rollback) and what of it the state and the briefs keep.
	MaxAssumptions     = 20
	MaxAssumptionRunes = 500
	MaxRollbackRunes   = 1000
	HandoffRunes       = 800
	// MaxArtifacts caps the structured artifacts submitted in one turn result (G3, §7.3).
	MaxArtifacts = 8
	// Obligation bounds (N3, §3.6, §7.3).
	MaxObligations              = 2000
	BriefObligationGroupAbove   = 200
	MaxDerivedObligationIDBytes = 200
	MaxLocatorRunes             = 300
	MinNANoteRunes              = 8
	MaxVerdictExamples          = 20
)

// Obligation answer statuses (N3, §7.3).
const (
	ObligationPass = "pass"
	ObligationFail = "fail"
	ObligationNA   = "na"
)

// Defect feedback bounds (G2, §7.3): the fix budgets (default and kernel cap), the anchors of an upstream defect, and
// the parked reports one increment turn names (handles).
const (
	DefaultMinFixes        = 5
	MaxFixesCap            = 100
	DefaultMaxFixesPerUnit = 2
	MaxFixesPerUnitCap     = 5
	MaxAnchors             = 10
	MaxAnchorRunes         = 200
	MaxHandles             = 50
)

// Stub debt bounds (§7.3): the stub debts one flow keeps (a report past it is refused, so none goes unrecorded) and
// the bytes of a stub debt's id.
const (
	MaxStubs       = 32
	MaxStubIDBytes = 64
)

// FixOfStubPrefix marks a fix unit's fix_of entry that wires an open stub debt (stub:<id>) instead of a blocking
// finding or a parked upstream defect.
const FixOfStubPrefix = "stub:"

// StubDebt is the latest report of one stub debt in a flow (§7.3): a temporary placeholder or unwired implementation
// on a production path, reported as a finding with stub: true. It stays open until a turn reports it fixed; At (unix
// milliseconds) orders the reports of the flow and its units.
type StubDebt struct {
	Open bool  `json:"open,omitempty"`
	At   int64 `json:"at"`
}

// Budget is spec.flow.budget. Zero MaxIdle never hands back on idle turns (coordinator flows with a cadence only).
type Budget struct {
	MaxTurns       int        `json:"max_turns"`
	MaxAgain       int        `json:"max_again"`
	MaxIdle        int        `json:"max_idle"`
	MaxParallel    int        `json:"max_parallel"`
	Deadline       *time.Time `json:"deadline,omitempty"`
	TurnTimeoutSec int        `json:"turn_timeout_sec,omitempty"`
	// MaxFixes and MaxFixesPerUnit bound the fix units of a plan (G2): in all (fix_of set) and per suspected unit
	// (fix_for). 0 takes the default (fixesMax, fixesPerUnitMax).
	MaxFixes        int `json:"max_fixes,omitempty"`
	MaxFixesPerUnit int `json:"max_fixes_per_unit,omitempty"`
}

// fixesMax is the plan-wide fix budget: max_fixes, else max(5, ceil(15% of the live units that are not fixes)), at
// most MaxFixesCap.
func (b Budget) fixesMax(live int) int {
	if b.MaxFixes > 0 {
		return min(b.MaxFixes, MaxFixesCap)
	}
	return min(max(DefaultMinFixes, (15*live+99)/100), MaxFixesCap)
}

// fixesPerUnitMax is the fix budget of one suspected unit: max_fixes_per_unit, else 2, at most MaxFixesPerUnitCap.
func (b Budget) fixesPerUnitMax() int {
	if b.MaxFixesPerUnit > 0 {
		return min(b.MaxFixesPerUnit, MaxFixesPerUnitCap)
	}
	return DefaultMaxFixesPerUnit
}

// Launch holds the coordinator turn options.
type Launch struct {
	ReuseSession bool   `json:"reuse_session,omitempty"`
	CwdMode      string `json:"cwd_mode,omitempty"`
	Session      string `json:"session,omitempty"` // a session a migrated goal left, offered to the first turn
}

// Spec is spec.flow.
type Spec struct {
	V           int               `json:"v"`
	Driver      Driver            `json:"driver"`
	Playbook    string            `json:"playbook,omitempty"`
	Pack        string            `json:"pack,omitempty"`
	Coordinator string            `json:"coordinator,omitempty"`
	Until       string            `json:"until,omitempty"`
	Cadence     string            `json:"cadence,omitempty"`
	Requires    []string          `json:"requires,omitempty"`
	Budget      Budget            `json:"budget"`
	Autonomy    map[string]string `json:"autonomy,omitempty"`
	Launch      Launch            `json:"launch,omitzero"`
	// Integration is the branch the units of a flow with an expand step are delivered through (§7.3): fixed when the flow
	// starts, named after the flow item (IntegrationBranch). A unit subflow carries its flow's: its turns start from it
	// ({base_branch}) and its integrate step merges into it. Empty for flows started before it existed and for flows
	// without units.
	Integration string `json:"integration,omitempty"`
	// Base is the flow's base branch (§7.3), fixed when the flow starts and carried by its subflows: work starts from it,
	// the integration branch is created from it and the final merge goes into it. Empty is the repository's default branch
	// (ResolveBases stores the default branch as empty too). It is the value of a project with one repository; Bases is
	// that of a project with several, by registered remote, without those on their default branch. Read both with BaseOf.
	Base  string            `json:"base,omitempty"`
	Bases map[string]string `json:"bases,omitempty"`
	// Origin is rule when a rule started the flow, unit for a unit subflow and train for a release the train started:
	// reaching done does not wait for the owner's acceptance.
	Origin     string `json:"origin,omitempty"`
	ParentFlow string `json:"parent_flow,omitempty"`
	Unit       string `json:"unit,omitempty"`
	// Graph is the playbook as it was when the flow started (driver playbook): the pack version is pinned, so upgrading
	// the pack does not change a flow in progress (Appendix C.6a).
	Graph *packs.Playbook `json:"graph,omitempty"`
	// RoleExecutor is the flow's own role mapping: the owner's "change the executor" answer on a playbook flow writes the
	// step's role here; it takes precedence over the project and global mappings.
	RoleExecutor map[string]domain.ExecutorPool `json:"role_executor,omitempty"`
	// RoleOverride is the model and thinking level of the roles' turns. Its keys, and RoleExecutor's, are a role or
	// <role>@<complexity>; Complexity is that of the unit a unit flow delivers (roles.go).
	RoleOverride map[string]RoleOverride `json:"role_override,omitempty"`
	Complexity   string                  `json:"complexity,omitempty"`
	// StrictRoles is set on every playbook flow started since Decision 163 and carried by its subflows: a role mapped
	// nowhere hands the flow back (ReasonRoleUnbound). A flow started before has it false and keeps falling back to the
	// role's default runner.
	StrictRoles bool `json:"strict_roles,omitempty"`
	// Train lists the members of a release the release train started (§7.3).
	Train *TrainSpec `json:"train,omitempty"`
	// Depth is the chain depth the flow started at (§14.9): every turn runs at Depth+1 whatever its reports wrote on the
	// flow item, so a long flow does not use up the chain depth turn by turn.
	Depth int   `json:"depth,omitempty"`
	State State `json:"state"`
}

// TrainSpec is spec.flow.train of a release flow: the project, its member flows and why it departed.
type TrainSpec struct {
	Project string   `json:"project"`
	Members []string `json:"members"`
	Reason  string   `json:"reason"` // quiet | max_wait | runtime
}

// Departure reasons of a release.
const (
	DepartQuiet   = "quiet"
	DepartMaxWait = "max_wait"
	DepartRuntime = "runtime"
)

// Origins of a flow (Spec.Origin).
const (
	OriginRule  = "rule"
	OriginUnit  = "unit"
	OriginTrain = "train"
)

// State is spec.flow.state, written by the flow engine only.
type State struct {
	Step    string `json:"step"`
	Gen     int    `json:"gen"`
	Seq     int    `json:"seq"`
	Subject string `json:"subject_version,omitempty"` // the subject's current version (source fact version)
	Turn    *Turn  `json:"turn,omitempty"`
	// Counters
	Turns        int            `json:"turns"`
	Idle         int            `json:"idle"`
	Again        map[string]int `json:"again,omitempty"`
	GrantedTurns int            `json:"granted_turns,omitempty"`
	Wait         *WaitState     `json:"wait,omitempty"`
	// Asked is the question on the flow item now; Pending are the ones waiting for it to be answered (one at a time).
	Asked        *Pending               `json:"asked,omitempty"`
	Pending      []Pending              `json:"pending,omitempty"`
	Fingerprints map[string]Fingerprint `json:"fingerprints,omitempty"`
	Delivered    []string               `json:"delivered,omitempty"`
	Permits      []string               `json:"permits,omitempty"`
	// Decided are decisions taken since the last turn started (routed or answered); the next brief carries them.
	Decided []Decided `json:"decided,omitempty"`
	Last    *Last     `json:"last,omitempty"`
	// Playbook flows: the latest change a turn reported (gate small_change, the release train), the change the source
	// reports for the subject's current version (its metrics; gate small_change), the latest review count
	// of open blockers (gate findings_clear), the source fact types attached in this generation (gate fact_seen), the
	// gates that failed for the current work (carried into the next brief) and the flow's plan (its units are ledger
	// items, kind flow_unit, read with items.UnitsOf).
	Change *Change      `json:"change,omitempty"`
	Source *Change      `json:"source_change,omitempty"`
	Review *ReviewState `json:"review,omitempty"`
	// Handoff is what the latest delivering turn reported for the review that follows: its commit, assumptions and
	// rollback plan (clipped), carried into the review and verify briefs.
	Handoff *Handoff   `json:"handoff,omitempty"`
	Seen    []string   `json:"seen,omitempty"`
	Gates   []string   `json:"gates,omitempty"`
	Plan    *PlanState `json:"plan,omitempty"`
	// CapacitySince records when the current consecutive capacity outage started (G5, §7.3); cleared on any non-capacity
	// turn ending, turn report, new generation, or stop. CapacityWaits counts backoff waits without retry_after.
	CapacitySince *time.Time `json:"capacity_since,omitempty"`
	CapacityWaits int        `json:"capacity_waits,omitempty"`
	// Actors are the executors that started a turn of each role in this flow (G4, §7.3), each listed once, at most
	// MaxActors per role: a role's distinct_from excludes them across the flow tree.
	Actors map[string][]string `json:"actors,omitempty"`
	// Artifacts are the validated artifacts submitted in the current generation, keyed by material kind (G3, §7.3).
	// A new generation keeps the confirmed (current) ones only; artifact_valid:<kind> requires an entry here in state
	// current.
	Artifacts map[string]ArtifactState `json:"artifacts,omitempty"`
	// Obligations is the latest obligation verdict of the current generation (N3, §7.3), used when obligations_met
	// is evaluated on a gate step; a new generation keeps a met verdict (restamped) and drops an unmet one.
	Obligations *ObligationsState `json:"obligations,omitempty"`
	// Stubs are the stub debts this flow's turns reported, by finding id (§7.3): the gate stubs_clear reads them with
	// those of the flow's done units. A new generation keeps them: the code they mark is still there.
	Stubs map[string]StubDebt `json:"stubs,omitempty"`
	// Held is what the latest step that sent the work back holds it with, and Waivers the blockers the owner accepted
	// (waive.go). A new subject version or criterion drops Held; waivers stay for the whole flow.
	Held    *HeldState `json:"held,omitempty"`
	Waivers []Waiver   `json:"waivers,omitempty"`
}

// HeldState is what holds the work back at a step (§7.3): the keys of its open blockers (<step>/<finding id>) and failed
// obligations (<step>/obligation:<id>) not waived, More counting those past heldBytes.
type HeldState struct {
	Step string   `json:"step"`
	Turn string   `json:"turn"`
	Keys []string `json:"keys,omitempty"`
	More int      `json:"more,omitempty"`
	Rev  int      `json:"rev,omitempty"` // the plan revision it judged
	// Unchanged: the step held the same plan revision back before. Verified: the turn reported a verification. Answered:
	// every obligation has a valid answer (failed ones included).
	Unchanged bool `json:"unchanged,omitempty"`
	Verified  bool `json:"verified,omitempty"`
	Answered  bool `json:"answered,omitempty"`
	// Gen is the generation in which waivers let the flow go on with this turn's result.
	Gen int `json:"gen,omitempty"`
}

// Waiver is one answer that accepted blockers: their keys, the option chosen, the decision.resolved event (who answered,
// the question and the note) and the turn that reported them.
type Waiver struct {
	Keys   []string `json:"keys"`
	Choice string   `json:"choice"`
	Event  int64    `json:"event"`
	Turn   string   `json:"turn,omitempty"`
}

// ObligationsState records the latest turn with obligations in the current generation (N3, §7.3).
type ObligationsState struct {
	Gen  int    `json:"gen"`
	Turn string `json:"turn"`
	Met  bool   `json:"met"`
}

// ArtifactState records one validated artifact submitted in the current generation (G3, §7.3).
type ArtifactState struct {
	Material string `json:"material"`
	Revision string `json:"revision"`
	State    string `json:"state"` // current | proposed
}

// MaxActors caps the executors State.Actors keeps per role.
const MaxActors = 50

// addActor records that executor started a turn of role (G4): once per role, the first MaxActors kept.
func (st *State) addActor(role, executor string) {
	if role == "" || executor == "" || slices.Contains(st.Actors[role], executor) || len(st.Actors[role]) >= MaxActors {
		return
	}
	if st.Actors == nil {
		st.Actors = map[string][]string{}
	}
	st.Actors[role] = append(st.Actors[role], executor)
}

// ReasonSeparationUnavailable is the flow_step_failed reason when every executor that could play a role played one of
// the roles it is distinct from in the flow tree (G4, §7.3).
const ReasonSeparationUnavailable = "separation_unavailable"

// ReasonRoleUnbound refuses flow.start, and is the flow_step_failed reason later in the flow, when no mapping (the
// flow's, the project's, the global one) names an executor for a role (Decision 163, §7.3).
const ReasonRoleUnbound = "role_unbound"

// ReviewState is the latest review of a playbook flow: the count of open blockers with evidence of a generation, and
// the baseline a second round starts from. Round counts the reviews across generations; ReviewedCommit is the commit
// the latest review looked at (empty when unknown) and ReviewedTurn the turn that reviewed it.
type ReviewState struct {
	Gen            int    `json:"gen"`
	Open           int    `json:"open"`
	Round          int    `json:"round,omitempty"`
	ReviewedCommit string `json:"reviewed_commit,omitempty"`
	ReviewedTurn   string `json:"reviewed_turn,omitempty"`
}

// Handoff is the delivery note the kernel carries from a delivering turn to the reviews after it. Assumptions and
// Rollback are clipped to HandoffRunes so spec.flow stays small; the turn's result keeps them whole.
type Handoff struct {
	Commit      string   `json:"commit,omitempty"`
	Assumptions []string `json:"assumptions,omitempty"`
	Rollback    string   `json:"rollback,omitempty"`
}

// PlanState is spec.flow.state.plan (§7.3): the plan's revision (0 until it is materialized), the draft a planning
// turn reported, kept in a blob until the expand step materializes it, and a revision that changes the flow's scope
// waiting for the owner (flow_plan_change).
type PlanState struct {
	Rev    int         `json:"rev"`
	Draft  *PlanDraft  `json:"draft,omitempty"`
	Change *PlanChange `json:"change,omitempty"`
	// Handled are the parked reports a revision named (G2): report turn id -> the revision that handled it. An entry
	// goes once its unit is no longer parked on that report.
	Handled map[string]int `json:"handled,omitempty"`
}

// Handle is one parked report an increment turn names (spec.turn.handles, G2): the parked unit and its report turn.
type Handle struct {
	Unit   string `json:"unit"`
	Report string `json:"report"`
}

// PlanChange is a plan revision that changes the flow's scope, submitted by someone other than the owner: its ops in a
// blob, the revision it was made against, who submitted it, a summary of its ops and the open blocking findings its
// fix units fix as they were when it was checked (§7.3, Q2 = B).
type PlanChange struct {
	Blob    string   `json:"blob"`
	BaseRev int      `json:"base_rev"`
	By      string   `json:"by,omitempty"`
	Ops     string   `json:"ops"`
	Open    []string `json:"open,omitempty"`
	// Reason and Handles are the revision's reason and the parked reports of the turn that submitted it (G2): applied,
	// the revision handles them.
	Reason  string   `json:"reason,omitempty"`
	Handles []Handle `json:"handles,omitempty"`
}

// PlanDraft is a reported plan not yet materialized: its blob, digest and unit count, and the turn and step that
// reported it (a plan that no longer holds when the expand step checks it again sends that step back).
type PlanDraft struct {
	Blob   string `json:"blob"`
	Digest string `json:"digest"`
	Turn   string `json:"turn"`
	Step   string `json:"step"`
	Units  int    `json:"units"`
}

// Unit states of an expand or subflow step, derived from the unit items (UnitFact.State).
const (
	UnitPending = "pending"
	UnitRunning = "running"
	UnitDone    = "done"
	UnitDropped = "dropped"
	UnitSkipped = "skipped" // a unit it depends on did not get done
)

// Why a unit was dropped by the flow engine (spec.unit.dropped).
const (
	DroppedUpstream  = "upstream_not_done"
	DroppedFlowEnded = "flow_ended"
	DroppedAbandoned = "abandoned" // a plan revision abandoned it (abandon_unit)
)

// UnitSpec is spec.unit of a plan unit (kind flow_unit), written by the flow engine only (§7.3). Its title is the
// item's title and its brief the item's body. The kernel reads only the generic top-level fields; contract is kept as
// the planning turn wrote it and never read by field name.
type UnitSpec struct {
	Flow     string          `json:"flow"`
	ID       string          `json:"id"`
	Repo     string          `json:"repo,omitempty"`
	Inputs   []string        `json:"inputs,omitempty"`
	Outputs  []string        `json:"outputs,omitempty"`
	Scope    []string        `json:"scope,omitempty"`
	Claims   []Claim         `json:"claims,omitempty"`
	Contract json.RawMessage `json:"contract,omitempty"`
	Held     bool            `json:"held,omitempty"`
	Seq      int             `json:"seq"`
	Rev      int             `json:"rev"`
	Weight   int             `json:"weight"`
	Depth    int             `json:"depth"`
	Dropped  string          `json:"dropped,omitempty"`
	// FixOf are the blocking findings a fix unit fixes; Satisfies, on an abandoned unit, lets the units that depend on it
	// start as if it were done.
	FixOf     []string `json:"fix_of,omitempty"`
	Satisfies bool     `json:"satisfies,omitempty"`
	// FixFor is the suspected unit whose upstream defects a fix unit fixes (G2): the per-unit fix budget counts it.
	FixFor string `json:"fix_for,omitempty"`
	// Complexity (Complexities, empty: none given) picks the role settings of the unit's turns (Spec.RoleExecutor).
	Complexity string `json:"complexity,omitempty"`
}

// Claim is one acceptance item a unit claims (kind flow, action, requirement or registry).
type Claim struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// TriedEntry records one executor a turn already tried and failed on (§7.3). RetryAfter is populated when it failed
// with a capacity fault and declared a reset time (G5). JSON accepts both legacy string entries ("exec") and objects
// ({"executor":"exec","retry_after":"..."}); entries without RetryAfter marshal as strings for backward compatibility.
type TriedEntry struct {
	Executor   string     `json:"executor"`
	RetryAfter *time.Time `json:"retry_after,omitempty"`
}

func (e TriedEntry) MarshalJSON() ([]byte, error) {
	if e.RetryAfter == nil {
		return json.Marshal(e.Executor)
	}
	u := e.RetryAfter.UTC()
	return json.Marshal(struct {
		Executor   string     `json:"executor"`
		RetryAfter *time.Time `json:"retry_after,omitempty"`
	}{Executor: e.Executor, RetryAfter: &u})
}

func (e *TriedEntry) UnmarshalJSON(data []byte) error {
	b := bytes.TrimSpace(data)
	if len(b) > 0 && b[0] == '"' {
		var id string
		if err := json.Unmarshal(b, &id); err != nil {
			return err
		}
		*e = TriedEntry{Executor: id}
		return nil
	}
	var obj struct {
		Executor   string     `json:"executor"`
		RetryAfter *time.Time `json:"retry_after,omitempty"`
	}
	if err := json.Unmarshal(b, &obj); err != nil {
		return err
	}
	if obj.RetryAfter != nil {
		u := obj.RetryAfter.UTC()
		obj.RetryAfter = &u
	}
	*e = TriedEntry{Executor: obj.Executor, RetryAfter: obj.RetryAfter}
	return nil
}

// triedIDs extracts executor ids from a turn's Tried slice.
func triedIDs(tried []TriedEntry) []string {
	out := make([]string, len(tried))
	for i, tr := range tried {
		out[i] = tr.Executor
	}
	return out
}

// Turn is the current turn.
type Turn struct {
	ID               string `json:"id"`
	No               int    `json:"no"`
	Gen              int    `json:"gen"`
	Step             string `json:"step"`
	Executor         string `json:"executor"`
	Retries          int    `json:"retries,omitempty"`
	Supplement       bool   `json:"supplement,omitempty"`
	SupplementReason string `json:"supplement_reason,omitempty"`
	// Tried are the executors earlier runs of this turn failed on (failover skips them, §7.3), with optional capacity retry_after (G5).
	Tried []TriedEntry `json:"tried,omitempty"`
	Run   string       `json:"run,omitempty"`
	// Role and Runner are the playbook role of the turn's step and how it runs (task or main_session); a coordinator's
	// turn runs main_session.
	Role   string `json:"role,omitempty"`
	Runner string `json:"runner,omitempty"`
	// Cause is why the turn was started again on another executor by hand (CauseSwitched); empty otherwise.
	Cause string `json:"cause,omitempty"`
	// Handles are the parked reports the turn names (G2), kept on the turn item (spec.turn.handles), not in the state.
	Handles []Handle `json:"-"`
}

// CauseSwitched is Turn.Cause of a turn flow.failover started again on another executor.
const CauseSwitched = "owner_failover"

// Wait kinds.
const (
	WaitChildren = "children"
	WaitFact     = "fact"
	WaitTime     = "time"
	WaitCadence  = "cadence"
	WaitCoalesce = "coalesce"
	WaitHold     = "hold"
	WaitTrain    = "train" // at the release train's station (ref empty) or riding a release (ref is the release flow)
	WaitUnits    = "units" // the units of an expand step, or the child of a subflow step (ref is the step; children the child)
	// WaitUpstream is a unit parked on a defect it reported in an upstream unit (ref is the parent flow): it does not
	// count against the parallel limit of its flow's expand step.
	WaitUpstream = "upstream"
	// WaitMaterial waits for proposed artifact revisions committed by a turn to be confirmed or rejected by the owner
	// (G3, §7.3); governed by the kernel, with no timeout.
	WaitMaterial = "material"
)

// MaterialWait is one proposed artifact revision a WaitMaterial wait is waiting on (G3, §7.3).
type MaterialWait struct {
	Kind     string `json:"kind"`
	Material string `json:"material"`
	Revision string `json:"revision"`
}

// WaitState is spec.flow.state.wait.
type WaitState struct {
	Kind      string         `json:"kind"`
	Since     time.Time      `json:"since"`
	Until     *time.Time     `json:"until,omitempty"`
	Children  []string       `json:"children,omitempty"` // snapshot of the child tasks unfinished when the wait began
	Mode      string         `json:"mode,omitempty"`     // all | any
	Fact      *FactKey       `json:"fact,omitempty"`
	Ref       string         `json:"ref,omitempty"`
	Materials []MaterialWait `json:"materials,omitempty"` // WaitMaterial: proposed artifact revisions awaited
	Turn      string         `json:"turn,omitempty"`      // WaitMaterial: the turn whose conclusion resumes on confirm
	Report    string         `json:"report,omitempty"`    // WaitUpstream: the turn whose report parked the unit
	Defects   []UnitDefect   `json:"defects,omitempty"`   // WaitUpstream: the upstream defects it reported
}

// UnitDefect is one upstream defect a parked unit reported (G2): its fingerprint key <step>/dfx-<hash> and the suspected
// unit.
type UnitDefect struct {
	Key      string `json:"key"`
	Upstream string `json:"upstream"`
}

// FactKey names an awaited source fact: its event type and, optionally, a correlation key.
type FactKey struct {
	Type string `json:"type"`
	Key  string `json:"key,omitempty"`
}

// Origins of a pending question.
const (
	FromDecision = "decision"  // a turn concluded decide and the class asks the owner
	FromPermit   = "permit"    // flow permit returned asked
	FromHandBack = "hand_back" // the kernel hands the flow back
	FromPlan     = "plan"      // a plan revision that changes the flow's scope waits for the owner (flow_plan_change)
)

// Pending is a question for the owner on the flow item.
type Pending struct {
	Origin    string             `json:"origin"`
	Code      domain.AskCode     `json:"code"`
	Class     domain.AskClass    `json:"class,omitempty"`
	Question  string             `json:"question"`
	Options   []domain.AskOption `json:"options,omitempty"`
	Recommend string             `json:"recommend,omitempty"`
	FreeText  bool               `json:"free_text,omitempty"`
	Params    map[string]string  `json:"params,omitempty"`
	Permit    string             `json:"permit,omitempty"`
	Waives    []Waive            `json:"waives,omitempty"`
}

// Fingerprint is the state of one blocker fingerprint <step>/<finding id>.
type Fingerprint struct {
	Open   bool `json:"open,omitempty"`
	Closed bool `json:"closed,omitempty"` // it was closed once
}

// Decided is one decision taken for the flow without a turn (routed automatically or answered by the owner).
type Decided struct {
	Class    domain.AskClass `json:"class,omitempty"`
	Code     domain.AskCode  `json:"code,omitempty"`
	Question string          `json:"question,omitempty"`
	Choice   string          `json:"choice,omitempty"`
	Text     string          `json:"text,omitempty"`
	Via      string          `json:"via"`
	Permit   string          `json:"permit,omitempty"`
}

// Last is the latest turn conclusion.
type Last struct {
	Conclusion Conclusion `json:"conclusion"`
	Turn       string     `json:"turn"`
	At         time.Time  `json:"at"`
	Gen        int        `json:"gen,omitempty"`
	Verified   bool       `json:"verified,omitempty"` // the turn reported a verification (gate has_verification)
	// HasAssumptions and HasRollback: the turn reported usable assumptions and a rollback plan (gates has_assumptions,
	// has_rollback).
	HasAssumptions bool `json:"has_assumptions,omitempty"`
	HasRollback    bool `json:"has_rollback,omitempty"`
}

// ---- turn result (flow.report) ----

// Result is the turn result contract (§7.3): spec.result of a turn.
type Result struct {
	Conclusion   Conclusion  `json:"conclusion"`
	Summary      string      `json:"summary"`
	Findings     []Finding   `json:"findings,omitempty"`
	Change       *Change     `json:"change,omitempty"`
	Wait         *ResultWait `json:"wait,omitempty"`
	Decision     *Decision   `json:"decision,omitempty"`
	Progress     Progress    `json:"progress"`
	Verification string      `json:"verification,omitempty"`
	// Plan is the plan a planning turn reports (§7.3): the units as reported, kept in a blob by flow.report, the result
	// holding its reference, digest and size.
	Plan *Plan `json:"plan,omitempty"`
	// Artifacts are structured artifacts submitted by a turn (G3, §7.3): up to MaxArtifacts items, each carrying kind
	// and either content or revision on input; flow.report validates and commits them, keeping metadata and blob ref.
	Artifacts []Artifact `json:"artifacts,omitempty"`
	// PlanDelta is a revision of the flow's plan (§7.3): its ops kept in a blob by flow.report.
	PlanDelta *PlanDelta `json:"plan_delta,omitempty"`
	// Obligations are per-obligation answers submitted by a turn (N3, §7.3): counted against MaxAttachBytes;
	// flow.report validates unknown ids, stores raw answers in a blob (ObligationsBlob), clears Obligations, and
	// writes the deterministic ObligationsVerdict.
	Obligations        []ObligationAnswer  `json:"obligations,omitempty"`
	ObligationsBlob    *ObligationsBlobRef `json:"obligations_blob,omitempty"`
	ObligationsVerdict *ObligationsVerdict `json:"obligations_verdict,omitempty"`
	Evidence           []string            `json:"evidence,omitempty"`
	// ReviewedCommit is the commit a review looked at (7 to 40 hex characters); the next review round starts from it.
	ReviewedCommit string `json:"reviewed_commit,omitempty"`
	// Assumptions and Rollback are the delivery note of a turn that changes something (gates has_assumptions,
	// has_rollback): the assumptions the work rests on and how to take the change back.
	Assumptions []string `json:"assumptions,omitempty"`
	Rollback    string   `json:"rollback,omitempty"`
}

// Finding is one review finding.
type Finding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"` // blocker | important | nit | design_gap
	Evidence string `json:"evidence,omitempty"`
	Status   string `json:"status"` // open | fixed | wontfix
	// PreExisting marks a defect that was already on the base branch: it is recorded but never blocks this change.
	PreExisting bool `json:"pre_existing,omitempty"`
	// Upstream names a done upstream unit of the reporting unit the defect is in (G2), and requires 1 to 10 Anchors:
	// its fingerprint is dfx-<hash of both> instead of the finding id. A plain finding (empty Upstream) may also carry
	// 1 to 10 Anchors as location references while keeping its finding id.
	Upstream string   `json:"upstream,omitempty"`
	Anchors  []string `json:"anchors,omitempty"`
	// Stub marks a stub debt (§7.3): a temporary placeholder or unwired implementation left on a production path, with
	// 1 to 10 Anchors. Open until a turn of the flow or of a unit that gets done reports the same id fixed; the gate
	// stubs_clear refuses the final acceptance and the merge while one is open.
	Stub bool `json:"stub,omitempty"`
}

// Change is what a turn changed.
type Change struct {
	Files          int      `json:"files"`
	Additions      int      `json:"additions"`
	Deletions      int      `json:"deletions"`
	Paths          []string `json:"paths,omitempty"`
	AffectsRuntime bool     `json:"affects_runtime,omitempty"`
}

// ResultWait is what a turn waits for: child tasks (all or any), a source fact, or a time.
type ResultWait struct {
	Children string     `json:"children,omitempty"`
	Fact     *FactKey   `json:"fact,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
}

// Decision is a pending decision of a turn; it is routed by its class (§7.2).
type Decision struct {
	Class     domain.AskClass    `json:"class"`
	Question  string             `json:"question"`
	Options   []domain.AskOption `json:"options,omitempty"`
	Recommend string             `json:"recommend,omitempty"`
	FreeText  bool               `json:"free_text,omitempty"`
	// Waives are the blockers an option accepts (class owner.accept.result only); such a question always asks the owner.
	Waives []Waive `json:"waives,omitempty"`
}

// Waive names the blockers (keys of state.held) the owner waives by choosing an option.
type Waive struct {
	Option   string   `json:"option"`
	Blockers []string `json:"blockers"`
}

// Progress says whether the turn moved the work and what it did.
type Progress struct {
	Progressed bool     `json:"progressed"`
	Actions    []string `json:"actions,omitempty"`
}

// Plan is the plan of a turn result: Units as reported; once recorded, Blob (apa://blob/<hash>), Digest and Bytes in
// their place.
type Plan struct {
	Units  []PlanUnit `json:"units,omitempty"`
	Blob   string     `json:"blob,omitempty"`
	Digest string     `json:"digest,omitempty"`
	Bytes  int        `json:"bytes,omitempty"`
}

// PlanUnit is one unit as a planning turn reports it. Deps are units it depends on (blocks relations from them).
type PlanUnit struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Brief    string          `json:"brief,omitempty"`
	Repo     string          `json:"repo,omitempty"`
	Deps     []string        `json:"deps,omitempty"`
	Inputs   []string        `json:"inputs,omitempty"`
	Outputs  []string        `json:"outputs,omitempty"`
	Scope    []string        `json:"scope,omitempty"`
	Claims   []Claim         `json:"claims,omitempty"`
	Contract json.RawMessage `json:"contract,omitempty"`
	Held     bool            `json:"held,omitempty"`
	// Complexity is light, standard or heavy, empty when not given.
	Complexity string `json:"complexity,omitempty"`
}

// Artifact is one structured artifact in Result.Artifacts (G3, §7.3). On input, a turn gives Kind and either Content
// or Revision; flow.report validates (parse -> schema -> checks), commits Content as a revision of the flow's output
// material of that kind, strips Content (keeping Blob/Digest/Bytes), and fills Material, Revision, State, Valid, Error.
type Artifact struct {
	Kind     string `json:"kind"`
	Content  string `json:"content,omitempty"`
	Revision string `json:"revision,omitempty"`
	Material string `json:"material,omitempty"`
	State    string `json:"state,omitempty"`
	Valid    bool   `json:"valid,omitempty"`
	Error    string `json:"error,omitempty"`
	Blob     string `json:"blob,omitempty"`
	Digest   string `json:"digest,omitempty"`
	Bytes    int    `json:"bytes,omitempty"`
}

// DerivedObligation is one obligation derived when a turn starts and stored in the turn's obligations blob (N3, §7.3).
type DerivedObligation struct {
	ID       string `json:"id"`
	Text     string `json:"text,omitempty"`
	Category string `json:"category"`
	Source   string `json:"source,omitempty"`
}

// ObligationsRef is spec.turn.obligations: reference to the content-addressed blob holding []DerivedObligation,
// plus derivation metadata (truncation count, unresolved sources/paths, and invalid derived ids).
type ObligationsRef struct {
	Blob       string   `json:"blob"`
	Count      int      `json:"count"`
	Digest     string   `json:"digest"`
	Truncated  int      `json:"truncated,omitempty"`
	Unresolved []string `json:"unresolved,omitempty"`
	Invalid    []string `json:"invalid,omitempty"`
}

// ObligationAnswer is one obligation answer submitted in Result.Obligations (N3, §7.3).
type ObligationAnswer struct {
	ID      string `json:"id"`
	Status  string `json:"status"` // pass | fail | na
	Locator string `json:"locator,omitempty"`
	Note    string `json:"note,omitempty"`
}

// ObligationsBlobRef is spec.result.obligations_blob: blob reference holding the raw submitted []ObligationAnswer.
type ObligationsBlobRef struct {
	Blob   string `json:"blob"`
	Digest string `json:"digest"`
	Bytes  int    `json:"bytes"`
}

// ObligationsVerdict is spec.result.obligations_verdict: deterministic verdict computed by flow.report (N3, §7.3).
// Gate obligations_met reads Met from this verdict.
type ObligationsVerdict struct {
	Met      bool     `json:"met"`
	Missing  int      `json:"missing"`
	Failed   int      `json:"failed"`
	Invalid  int      `json:"invalid"`
	Examples []string `json:"examples,omitempty"`
	// FailedIDs are the obligations answered fail (the first maxFailedIDs): Met counts them, the gate passes over waived ones.
	FailedIDs []string `json:"failed_ids,omitempty"`
}

// PlanDelta is a plan revision: the revision it is made against, its ops (at most MaxDeltaOps) and why. In a turn result,
// once recorded, the ops are in a blob (Blob, Digest, Bytes in their place).
type PlanDelta struct {
	BaseRev int      `json:"base_rev"`
	Ops     []PlanOp `json:"ops,omitempty"`
	Reason  string   `json:"reason,omitempty"`
	Blob    string   `json:"blob,omitempty"`
	Digest  string   `json:"digest,omitempty"`
	Bytes   int      `json:"bytes,omitempty"`
}

// PlanOp is one op of a plan revision (§7.3), a closed set: add_unit (the unit's fields, purpose fix or scope, fix_of
// for a fix), add_dep (from, to), abandon_unit (unit, satisfies_dependents), hold_unit (unit, held) and set_complexity
// (unit, complexity).
type PlanOp struct {
	Op string `json:"op"`
	PlanUnit
	Purpose   string   `json:"purpose,omitempty"`
	FixOf     []string `json:"fix_of,omitempty"`
	From      string   `json:"from,omitempty"`
	To        string   `json:"to,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	Satisfies bool     `json:"satisfies_dependents,omitempty"`
}

// ---- signals ----

// SignalKind is what happened to a flow.
type SignalKind string

const (
	SigStart     SignalKind = "start"      // flow.start was recorded
	SigReported  SignalKind = "reported"   // a turn wrote its result
	SigTurnEnded SignalKind = "turn_ended" // the harness says a wake turn ended
	SigRunEnded  SignalKind = "run_ended"  // a turn's run settled; Detail outcome
	SigChild     SignalKind = "child"      // a child task ended
	SigAnswered  SignalKind = "answered"   // the flow's question was answered; Detail choice, text
	SigTimer     SignalKind = "timer"      // the flow's timer fired; Detail until
	SigFact      SignalKind = "fact"       // a source event attached to the flow; Detail type, key, subject_version, owner_merge, permit, event
	SigSubflow   SignalKind = "subflow"    // a unit or subflow child ended (playbooks, S5)
	SigTrain     SignalKind = "train"      // the release the flow rode ended (playbooks, S5)
	SigMaterial  SignalKind = "material"   // a proposed artifact revision was confirmed, rebased or rejected (G3)
	SigUpstream  SignalKind = "upstream"   // a revision handled the parked unit's report, or one of its upstream units ended (G2)
	SigOwnerEdit SignalKind = "owner_edit" // the owner changed until, the budget or overrides; Detail field
	SigControl   SignalKind = "control"    // Detail op: pause | resume | stop
	SigScan      SignalKind = "scan"       // the maintenance scan found no wake guarantee
)

// Run outcomes of SigRunEnded (Detail outcome).
const (
	OutcomeExited    = "exited"
	OutcomeTransient = "failed_transient"
	OutcomeFailed    = "failed"
	OutcomeTimeout   = "timeout"
	OutcomeStopped   = "stopped"
	OutcomeCapacity  = "capacity"
)

// Signal is one signal for one flow. Field names avoid the kernel-maintained input keys (it travels in flow.step's input).
type Signal struct {
	Kind   SignalKind        `json:"kind"`
	Ref    string            `json:"ref,omitempty"`
	Ev     int64             `json:"ev,omitempty"`
	Detail map[string]string `json:"detail,omitempty"`
}

// ---- actions ----

// ActionKind is what one step does.
type ActionKind string

const (
	ActStartTurn    ActionKind = "start_turn"    // create the turn item and queue its run
	ActCloseTurn    ActionKind = "close_turn"    // move a turn item to dropped (its run, if any, is stopped by the item ending)
	ActWait         ActionKind = "wait"          // move to waiting; arm the flow timer when the wait has a limit
	ActRoute        ActionKind = "route"         // record a decision the class or the autonomy policy settles
	ActAsk          ActionKind = "ask"           // put a question (decision, permit, hand-back) on the flow item
	ActHandBack     ActionKind = "hand_back"     // the flow is handed back (an ask with a kernel code); recorded as flow.handed_back
	ActPause        ActionKind = "pause"         // hold the flow (owner pause, or a violation)
	ActResume       ActionKind = "resume"        // the owner resumed
	ActFinish       ActionKind = "finish"        // to review or done; flow.finished
	ActDrop         ActionKind = "drop"          // to dropped; flow.stopped
	ActPermitUse    ActionKind = "permit_use"    // a source fact used a granted permit
	ActPermitSet    ActionKind = "permit_set"    // the owner answered a permit question
	ActViolation    ActionKind = "violation"     // an owner effect happened without a permit
	ActNewGen       ActionKind = "new_gen"       // the generation advanced; Reason says why
	ActPermitReq    ActionKind = "permit_req"    // a playbook step needs a decision on one declared effect before its turn
	ActPermitRevoke ActionKind = "permit_revoke" // an automatic grant does not hold for the executor a turn goes to
	ActMaterialize  ActionKind = "materialize"   // create the plan's units and their dependencies (flow.plan_set)
	ActExpand       ActionKind = "expand"        // start one unit (its subflow), or the child of a subflow step
	ActSkip         ActionKind = "skip"          // drop a unit that will not run: a unit it depends on did not get done
	ActAmend        ActionKind = "amend"         // apply a plan revision (flow.plan_amended)
)

// Action is one thing a step does. Key is <flow>:<gen>:<seq>:<kind>[:<i>], recorded on the event it writes.
type Action struct {
	Kind     ActionKind        `json:"kind"`
	Key      string            `json:"key"`
	Turn     *Turn             `json:"turn,omitempty"`
	Close    string            `json:"close,omitempty"`  // the turn to close
	Reason   string            `json:"reason,omitempty"` // close reason, finish target, drop reason, new_gen cause
	Ask      *Pending          `json:"ask,omitempty"`
	Route    *Decided          `json:"route,omitempty"`
	RouteOn  string            `json:"route_on,omitempty"` // the turn whose decision was routed
	Decision *Decision         `json:"decision,omitempty"`
	Permit   string            `json:"permit,omitempty"`
	Granted  bool              `json:"granted,omitempty"`
	Event    int64             `json:"event,omitempty"`
	Params   map[string]string `json:"params,omitempty"`
	Effect   domain.AskClass   `json:"effect,omitempty"`   // permit_req: the declared effect
	Executor string            `json:"executor,omitempty"` // permit_req: the step's executor, whose permission card counts
	Unit     string            `json:"unit,omitempty"`     // expand, skip: the unit id
	// Step is the expand or subflow step an expand starts from: the same decision may move the flow on (to again) after it.
	Step string `json:"step,omitempty"`
	// Units are what materialize creates (laid out: seq, weight, depth); not kept anywhere, the blob holds the plan.
	Units []LaidUnit `json:"-"`
	// Ops and After are what amend applies: the revision's ops and the plan's units once applied.
	Ops   []PlanOp   `json:"-"`
	After []UnitFact `json:"-"`
}

// ---- decision input and output ----

// RoleRun is a playbook role played under a runner (how its step's turn runs, runnerOf). Which executors of a role's pool
// can take a turn depends on the runner (an executor on another host takes task turns only), and a step may run its
// role with another runner than the role's default, so the choice is made per role and runner, as StartTurn checks it.
type RoleRun struct{ Role, Runner string }

// Facts are what one step reads from the ledger for one flow (in flow.step's transaction).
type Facts struct {
	// Turn is the current turn item (state.turn.id), nil when there is none.
	Turn *TurnFact
	// Children are the child tasks of the flow and of its turns.
	Children []Child
	// AskedPermits are permits of this flow asked during a turn whose question is not on the flow yet.
	AskedPermits []PermitFact
	// TimerAt is when the flow's wait timer is set, nil when there is none.
	TimerAt *time.Time
	// ChainOver is true when a new turn would exceed the chain depth limit.
	ChainOver bool

	// Playbook flows.
	// Roles maps each role of the playbook, under each runner its turn steps run with (RoleRun), to the executor chosen
	// for it now: from the project's pool, else the global pool, else the role's default runner (RolePool), the
	// available executor of the highest priority tier that has one, within it the one with the fewest runs in flight,
	// the earlier one on a tie; the pool's first executor when none is available (its start is then refused).
	Roles map[RoleRun]string
	// Pools are, for roles whose pool has more than one executor, the available executors under each runner in the
	// order they are chosen (tier by tier, each tier by runs in flight): a turn that failed is started again on the first of them it has not failed on (failover).
	Pools map[RoleRun][]string
	// Excluded are, for roles with distinct_from, the executors that played one of those roles in the flow tree (the root
	// flow and its unit flows), sorted: Roles and Pools leave them out, and a turn of the role never goes to one (G4).
	Excluded map[string][]string
	// Emptied are the roles with a pool that Excluded left without an executor: a turn of theirs with no executor is
	// handed back as separation_unavailable, while a role with no pool at all fails as an unmapped role does.
	Emptied map[string]bool
	// Closed are the executors of Pools whose permission card does not open "Decide for me" for the flow's project now:
	// an automatic grant does not hold for a turn of theirs (§7.2).
	Closed map[string]bool
	// Small is the project's small-change rule with its defaults.
	Small domain.SmallChange
	// Permits are all permits of the flow; Declined are effects an earlier owner answer declines (no row is written).
	Permits  []PermitFact
	Declined []domain.AskClass
	// Subject is the flow's first subject key: the subject of the effects its steps declare.
	Subject string
	// Units are the plan's units (items.UnitsOf) with their dependencies; Repos the repositories of the flow's project
	// (a unit's repo is one of them); Draft the plan not yet materialized (read from its blob while the plan's revision
	// is 0). Subflow is the phase of the child of the subflow step in progress; Release the phase of the release a train
	// member rides. Materials are the current ledger states of proposed artifact revisions awaited by WaitMaterial (keyed
	// by revision id), and WaitTurn is the result of the turn that entered WaitMaterial.
	Units     []UnitFact
	Repos     []string
	Draft     []PlanUnit
	Subflow   *domain.Phase
	Release   *domain.Phase
	Materials map[string]MaterialFact
	WaitTurn  *Result
	// Rules are what a plan is checked against besides its structure (read when a plan or a revision is to be checked);
	// Change the ops of the revision waiting for the owner (state.plan.change).
	Rules  PlanRules
	Change []PlanOp
	// Parent is what a unit reads of its flow while it reports or is parked on an upstream defect (G2).
	Parent *ParentFact
}

// ParentFact is what a unit reads of its flow (G2): the flow's plan units, the parked reports its revisions handled,
// and, when the revision that handled this unit's report added no fix for it, that revision's reason.
type ParentFact struct {
	Units   []UnitFact
	Handled map[string]int
	Note    string
}

// MaterialFact is the current ledger state of an awaited artifact revision (WaitMaterial, G3).
type MaterialFact struct {
	Revision  string
	State     string // current | proposed | rebased | rejected | missing
	RebasedTo string // when State == "rebased": the new proposed revision id
}

// UnitFact is one plan unit as a step reads it: its state derived from the unit item (pending: not started; running:
// started and not ended, Parked when it waits on an upstream defect), its layout and the units it depends on.
type UnitFact struct {
	ID     string
	Item   string
	Title  string
	State  string
	Phase  domain.Phase
	Parked bool
	Held   bool
	Seq    int
	Weight int
	Deps   []string
	// The generic fields the integrity checks read (§7.3); Satisfies on an abandoned unit.
	Repo                   string
	Inputs, Outputs, Scope []string
	Claims                 []Claim
	FixOf                  []string
	Satisfies              bool
	FixFor                 string
	Complexity             string
	// Report and Defects: the report a parked unit is parked on and the defects it named (G2).
	Report  string
	Defects []UnitDefect
	// Stubs are the stub debts the unit's subflow recorded (its state.stubs).
	Stubs map[string]StubDebt
}

// TurnFact is the current turn item.
type TurnFact struct {
	ID     string
	Phase  domain.Phase
	Result *Result
	// Live is true while the turn item is open and its run is queued or running: a turn in flight that is not live has
	// lost the signal that would settle it.
	Live bool
	// Plan is the result's plan read from its blob (nil when the result has none; empty when the blob is missing);
	// Delta the ops of its plan revision, read the same way; Handles the parked reports the turn names (G2).
	Plan    []PlanUnit
	Delta   []PlanOp
	Handles []Handle
}

// Child is one child task: a delegated item under the flow or one of its turns.
type Child struct {
	ID      string
	Ended   bool
	Outcome string // done | blocked | dropped
	Key     string // <child>:<report seq>, what Delivered records
}

// PermitFact is a permit asked during a turn.
type PermitFact struct {
	ID      string
	Effect  domain.AskClass
	Subject string
	Version string
	Gen     int
	State   string
	Live    bool // granted and not expired
	Auto    bool // granted by the autonomy policy (not by the owner)
}

// Input is everything Decide reads.
type Input struct {
	Flow     string // the flow item id (action keys)
	Now      time.Time
	Spec     Spec
	Phase    domain.Phase
	Signals  []Signal
	Facts    Facts
	Autonomy map[domain.AskClass]bool // effective autonomy rows, true = automatic (decisions.EffectiveAll)
}

// Output is the new state and the actions.
type Output struct {
	Spec    Spec
	Phase   domain.Phase
	Actions []Action
	Changed bool
}

func clone(s Spec) Spec {
	b, _ := json.Marshal(s)
	var out Spec
	_ = json.Unmarshal(b, &out)
	return out
}
