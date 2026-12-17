package flow

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
)

// Playbook-driven flows (§7.3, Appendix C.6a): the part of Decide that walks the pinned step graph. A turn step runs one
// turn of its role's executor after its declared effects are decided; a gate step chooses a branch at once; a wait step
// waits for the release train, a fact or a time; an expand step runs one unit subflow per planned unit in dependency
// order and joins when every unit has an outcome; a subflow step runs one child flow.

// Kernel bounds of planned units (W29 design §7.3).
const (
	MaxUnits = 20
	// maxEnter bounds the steps one Decide walks through (gates chain into steps); a graph that loops through gates
	// only is handed back rather than spinning.
	maxEnter = 32
)

// Kernel findings put into the next brief when work is sent back (§7.3): a failed gate, or planned units that cannot run.
const (
	FindingGatePrefix   = "gate:"
	FindingUnitsInvalid = "units_invalid"
)

func (d *decider) playbook() bool { return d.s.Driver == DriverPlaybook && d.s.Graph != nil }

func (d *decider) step() (packs.Step, bool) {
	s, _, ok := d.s.Graph.Step(d.st().Step)
	return s, ok
}

// executor is who plays a role in a turn of runner: the flow's own mapping, then the project's and global mappings with
// the role's default runner, among those that can take a turn of runner (resolved into the facts).
func (d *decider) executor(role, runner string) string {
	if e := d.s.RoleExecutor[role]; e != "" {
		return e
	}
	return d.in.Facts.Roles[RoleRun{role, runner}]
}

// runnerOf is how a turn of step s played by role runs: the step's runner, else the role's default runner, else task.
func runnerOf(g *packs.Playbook, s packs.Step, role string) string {
	if s.Runner != "" {
		return s.Runner
	}
	if r := g.Roles[role].DefaultRunner; r != "" {
		return r
	}
	return packs.RunnerTask
}

// stepRole is the role that does a turn step now: role_if_small when the change is small.
func (d *decider) stepRole(s packs.Step) string {
	if s.RoleIfSmall != "" && d.small() {
		return s.RoleIfSmall
	}
	return s.Role
}

// move goes to a target of the graph: a step (the guarantee enters it), done (achieved), review (to the owner) or
// nothing (the step has no such way on: the flow is handed back). A step whose id is review takes precedence.
func (d *decider) move(target string) {
	if _, _, ok := d.s.Graph.Step(target); ok {
		d.st().Step = target
		return
	}
	switch target {
	case packs.TargetDone:
		d.finish()
	case packs.TargetReview, packs.TargetOwnerReview:
		d.toReview()
	default:
		d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": "no_way_on", "step": d.st().Step})
	}
}

// toReview ends the work and leaves the result to the owner's acceptance.
func (d *decider) toReview() {
	d.st().Wait = nil
	d.phase = domain.PhaseReview
	d.act(Action{Kind: ActFinish, Reason: string(domain.PhaseReview)})
}

// gate decides one gate predicate (Appendix C.6a), against res when a turn just reported, else the recorded state.
// Missing input is false.
func (d *decider) gate(g string, res *Result) bool {
	st := d.st()
	switch {
	case g == packs.GateSmallChange:
		return d.small()
	case g == packs.GateFindingsClear:
		if res != nil {
			return openBlockers(res.Findings) == 0
		}
		return st.Review != nil && st.Review.Gen == st.Gen && st.Review.Open == 0
	case g == packs.GateHasVerification:
		if res != nil {
			return strings.TrimSpace(res.Verification) != ""
		}
		return st.Last != nil && st.Last.Gen == st.Gen && st.Last.Verified
	case g == packs.GateHasAssumptions:
		if res != nil {
			return usableAssumptions(res.Assumptions)
		}
		return st.Last != nil && st.Last.Gen == st.Gen && st.Last.HasAssumptions
	case g == packs.GateHasRollback:
		if res != nil {
			return usableRollback(res.Rollback)
		}
		return st.Last != nil && st.Last.Gen == st.Gen && st.Last.HasRollback
	case strings.HasPrefix(g, packs.GateFactSeen):
		return slices.Contains(st.Seen, strings.TrimPrefix(g, packs.GateFactSeen))
	}
	return false
}

// isBlockingFinding is the one predicate of a finding that blocks the change: an open blocker with evidence that the
// base branch did not already have. The gate findings_clear and the not-converging fingerprints both use it, so a
// pre-existing defect never counts in either.
func isBlockingFinding(f Finding) bool {
	return !f.PreExisting && f.Severity == "blocker" && f.Status == "open" && strings.TrimSpace(f.Evidence) != ""
}

func openBlockers(fs []Finding) int {
	n := 0
	for _, f := range fs {
		if isBlockingFinding(f) {
			n++
		}
	}
	return n
}

// placeholders are the words that stand for "nothing" in a delivery note; the gates has_assumptions and has_rollback
// do not take them as content.
var placeholders = []string{"none", "n/a", "na", "nil", "null", "tbd", "todo", "no", "-", "无", "没有", "暂无", "略", "同上", "待定", "无需回滚", "不需要"}

func placeholder(s string) bool {
	s = strings.ToLower(strings.Trim(strings.TrimSpace(s), ".。!！ \t"))
	return slices.Contains(placeholders, s)
}

// usableAssumptions is the gate has_assumptions: at least one assumption of 4 or more characters that is not a
// placeholder.
func usableAssumptions(as []string) bool {
	return slices.ContainsFunc(as, func(a string) bool {
		return utf8.RuneCountInString(strings.TrimSpace(a)) >= 4 && !placeholder(a)
	})
}

// usableRollback is the gate has_rollback: 8 or more characters besides white space, not a placeholder.
func usableRollback(r string) bool {
	n := 0
	for _, c := range r {
		if !unicode.IsSpace(c) {
			n++
		}
	}
	return n >= 8 && !placeholder(r)
}

// commitOf is the first commit:<hex> of a result's evidence ("" when there is none).
func commitOf(evidence []string) string {
	for _, e := range evidence {
		if c, ok := strings.CutPrefix(strings.TrimSpace(e), "commit:"); ok && IsCommit(strings.TrimSpace(c)) {
			return strings.TrimSpace(c)
		}
	}
	return ""
}

// IsCommit reports whether s is 7 to 40 hexadecimal characters.
func IsCommit(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// clipNote keeps what of a delivery note fits HandoffRunes (whole assumptions only, the rollback cut).
func clipNote(as []string, rollback string) (kept []string, rb string) {
	left := HandoffRunes
	for _, a := range as {
		a = strings.TrimSpace(a)
		if n := utf8.RuneCountInString(a); a != "" && n <= left {
			kept, left = append(kept, a), left-n
		}
	}
	return kept, clip(rollback, HandoffRunes)
}

// reviewed is the review state after a review turn: the round counts on, and the commit it looked at is the turn's own
// reviewed_commit, else the subject's version when that is a commit, else a commit in the turn's evidence, else the
// commit the delivering turn reported, else the one the previous round had.
func (d *decider) reviewed(t *Turn, res *Result) *ReviewState {
	st := d.st()
	rs := ReviewState{Gen: st.Gen, Open: openBlockers(res.Findings), ReviewedTurn: t.ID, Round: 1}
	var prev, handoff string
	if p := st.Review; p != nil {
		prev, rs.Round = p.ReviewedCommit, p.Round+1
	}
	if h := st.Handoff; h != nil {
		handoff = h.Commit
	}
	for _, c := range []string{res.ReviewedCommit, subjectCommit(st.Subject), commitOf(res.Evidence), handoff, prev} {
		if c != "" {
			rs.ReviewedCommit = c
			break
		}
	}
	return &rs
}

func subjectCommit(v string) string {
	if v = strings.TrimSpace(v); IsCommit(v) {
		return v
	}
	return ""
}

// failed returns the gates of gs that do not hold.
func (d *decider) failed(gs []string, res *Result) []string {
	var out []string
	for _, g := range gs {
		if !d.gate(g, res) {
			out = append(out, g)
		}
	}
	return out
}

// small is the gate small_change on the latest change a turn reported and the project's rule: no core path, and either
// only low-risk paths or within the file and line limits. Files and lines are the larger of the executor's report and
// the source's measure of the subject's current version (State.Source); without a source measure the report alone
// counts. Paths come from the report only: when the source counts more changed files than the report lists paths, the
// low-risk shortcut does not apply. A quality gate, not a security boundary.
func (d *decider) small() bool {
	c, src, r := d.st().Change, d.st().Source, d.in.Facts.Small
	if c == nil || (c.Files == 0 && len(c.Paths) == 0 && c.Additions+c.Deletions == 0) {
		return false
	}
	files, lines := max(c.Files, len(c.Paths)), c.Additions+c.Deletions
	if src != nil {
		files, lines = max(files, src.Files), max(lines, src.Additions+src.Deletions)
	}
	match := func(pats []string, p string) bool {
		return slices.ContainsFunc(pats, func(pat string) bool { return domain.PathMatch(pat, p) })
	}
	for _, p := range c.Paths {
		if match(r.CorePaths, p) {
			return false
		}
	}
	listed := src == nil || len(c.Paths) >= src.Files
	if listed && len(c.Paths) > 0 && len(r.LowRiskPaths) > 0 && !slices.ContainsFunc(c.Paths, func(p string) bool { return !match(r.LowRiskPaths, p) }) {
		return true
	}
	return files <= r.MaxFiles && lines <= r.MaxLines
}

// Metrics of a source fact the gate small_change reads (Appendix C.6a), carried in a fact signal's detail under
// metricPrefix.
const (
	metricAdditions    = "additions"
	metricDeletions    = "deletions"
	metricChangedFiles = "changed_files"
	metricPrefix       = "metric."
)

var changeMetrics = []string{metricAdditions, metricDeletions, metricChangedFiles}

// sourceChange is the change a fact signal's metrics measure, nil when it carries none.
func sourceChange(detail map[string]string) *Change {
	var c Change
	found := false
	for _, m := range changeMetrics {
		v, ok := detail[metricPrefix+m]
		if !ok {
			continue
		}
		f, _ := strconv.ParseFloat(v, 64) // written by Sync from a float
		found = true
		switch n := int(max(f, 0)); m {
		case metricAdditions:
			c.Additions = n
		case metricDeletions:
			c.Deletions = n
		case metricChangedFiles:
			c.Files = n
		}
	}
	if !found {
		return nil
	}
	return &c
}

// pbReported applies a turn conclusion of a playbook flow (table B, playbook column).
func (d *decider) pbReported(t *Turn, res *Result) {
	st, pb := d.st(), d.s.Graph
	step, _, _ := pb.Step(t.Step)
	if res.Change != nil {
		st.Change = res.Change
	}
	switch {
	case slices.Contains(step.Pass, packs.GateFindingsClear):
		st.Review = d.reviewed(t, res)
	case len(res.Findings) > 0:
		rs := ReviewState{}
		if st.Review != nil {
			rs = *st.Review
		}
		rs.Gen, rs.Open = st.Gen, openBlockers(res.Findings)
		st.Review = &rs
	}
	if c, as, rb := commitOf(res.Evidence), res.Assumptions, res.Rollback; c != "" || len(as) > 0 || strings.TrimSpace(rb) != "" {
		h := Handoff{}
		if st.Handoff != nil {
			h = *st.Handoff
		}
		if c != "" {
			h.Commit = c
		}
		if len(as) > 0 || strings.TrimSpace(rb) != "" {
			h.Assumptions, h.Rollback = clipNote(as, rb)
		}
		st.Handoff = &h
	}
	if len(res.Units) > 0 { // units that cannot run are planned again at once: they are never kept in spec.flow
		if why := checkUnits(res.Units); why != "" {
			d.rework(t.Step, []string{FindingUnitsInvalid + ": " + why})
			return
		}
		st.Planned, st.PlannedBy, st.PlanTurn = plannedUnits(res.Units), t.Step, t.ID
	}
	conclusion := res.Conclusion
	if conclusion == ResDone && d.mergeRequired() {
		conclusion = ResAdvance // not done before the work is merged: go on along the graph
	}
	switch conclusion {
	case ResAdvance:
		if bad := d.failed(step.Pass, res); len(bad) > 0 { // a failed pass gate counts as rework, with a kernel finding
			d.rework(t.Step, gateFindings(bad))
			return
		}
		st.Gates = nil
		d.move(pb.Next(t.Step, "advance"))
	case ResAgain:
		d.rework(t.Step, nil)
	case ResDone:
		if bad := d.failed(d.s.Requires, res); len(bad) > 0 {
			d.rework(t.Step, gateFindings(bad))
			return
		}
		d.finish()
	case ResWait:
		d.wait(res.Wait)
	case ResDecide:
		d.route(t.ID, res.Decision)
	case ResFail:
		d.move(pb.Next(t.Step, "fail"))
	}
}

// mergeRequired reports whether a flow may not end early: a unit subflow of a flow with an integration branch is done
// only once merged into it, and that flow itself, once units were delivered, only once the integration branch is merged
// into the default branch (§7.3, Decision 149). A turn that reports done there goes on along the graph instead.
func (d *decider) mergeRequired() bool {
	return d.s.Integration != "" && (d.s.Origin == OriginUnit || len(d.st().Units) > 0)
}

func gateFindings(gs []string) []string {
	out := make([]string, len(gs))
	for i, g := range gs {
		out[i] = FindingGatePrefix + g
	}
	return out
}

// rework counts one more round of the step's work and goes where its again leads; past the step's rework budget the
// flow is handed back (flow_budget_exhausted, limit again, the step).
func (d *decider) rework(step string, findings []string) {
	st := d.st()
	st.Again[step]++
	st.Gates = findings
	d.move(d.s.Graph.Next(step, "again"))
	if b := d.s.Budget.MaxAgain; b > 0 && st.Again[step] > b && !d.phase.Terminal() && d.phase != domain.PhaseReview {
		d.handBack(domain.AskFlowBudgetExhausted, againParams(step, st.Again[step], b))
	}
}

// againParams are the parameters of the hand-back for a step whose rework limit is used up.
func againParams(step string, count, max int) map[string]string {
	return map[string]string{"limit": "again", "step": step, "count": strconv.Itoa(count), "max": strconv.Itoa(max)}
}

// pbWake continues a playbook flow whose wait is over: a wait step goes on to its next step; a turn that waited goes where
// its step's wait leads (by default the same step, with a new turn).
func (d *decider) pbWake() {
	step, ok := d.step()
	if !ok {
		return
	}
	if step.Kind() == packs.StepKindWait {
		d.move(d.s.Graph.Next(step.ID, "advance"))
		return
	}
	d.move(d.s.Graph.Next(step.ID, "wait"))
}

// enter runs the current step of an open playbook flow with no turn in flight (C1 for playbooks): gates choose their
// branch at once, wait, expand and subflow steps start their wait, a turn step checks the budgets (C2) and its declared
// effects (C3), then starts the turn of its role's executor.
func (d *decider) enter() {
	for range maxEnter {
		if d.phase != domain.PhaseOpen || d.inFlight() || d.needPermit {
			return
		}
		step, ok := d.step()
		if !ok {
			d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": "step_unknown", "step": d.st().Step})
			return
		}
		switch step.Kind() {
		case packs.StepKindGate:
			key := "fail"
			if d.gate(step.Gate, nil) {
				key = "pass"
			}
			d.move(d.s.Graph.Next(step.ID, key))
			continue
		case packs.StepKindWait: // a wait already met, or units sent back for planning, go on in the graph
			if len(d.st().Pending) > 0 { // a question waits to be put: the wait starts once it is answered
				return
			}
			d.waitStep(step)
			continue
		case packs.StepKindExpand, packs.StepKindSubflow:
			if len(d.st().Pending) > 0 { // a question waits to be put: the units start once it is answered
				return
			}
			d.expand(step)
			continue
		case packs.StepKindTurn:
			if !d.budgetOK() {
				return
			}
			role := d.stepRole(step)
			runner := runnerOf(d.s.Graph, step, role)
			switch d.effects(step, d.executor(role, runner)) {
			case effectsWait:
				return
			case effectsMoved:
				continue
			}
			st := d.st()
			if len(st.Pending) > 0 { // a question waits to be put: the turn starts once it is answered
				return
			}
			d.startTurn(Turn{No: st.Turns + 1, Gen: st.Gen, Step: step.ID, Role: role, Runner: runner, Executor: d.executor(role, runner)})
			return
		}
	}
	d.handBack(domain.AskFlowStepFailed, map[string]string{"reason": "step_loop", "step": d.st().Step})
}

const (
	effectsGo = iota
	effectsWait
	effectsMoved
)

// effects is C3 for a playbook step whose turn goes to executor: every effect it declares must be granted in this
// generation before the turn. Automatic ones are granted at once, the first owner one becomes the flow's question (one at
// a time), one the owner declined takes the step's declined way. An effect without a decision yet is requested from
// Decisions (ActPermitReq) under executor's permission card; the step decides it and runs Decide again with the outcome,
// so Decide stays pure. Automatic grants that do not hold for executor are revoked first (uncover).
func (d *decider) effects(step packs.Step, executor string) int {
	d.uncover(executor)
	for _, e := range step.Effects {
		switch d.permitState(domain.AskClass(e)) {
		case "granted":
			continue
		case "asked":
			return effectsWait
		case "declined":
			d.declined()
			return effectsMoved
		}
		if len(d.st().Pending) > 0 { // one question at a time: the effect is requested once the waiting one is answered
			return effectsWait
		}
		d.needPermit = true
		d.act(Action{Kind: ActPermitReq, Effect: domain.AskClass(e), Executor: executor})
		return effectsWait
	}
	return effectsGo
}

// uncover revokes the flow's live automatic grants when a turn goes to an executor whose permission card does not open
// "Decide for me" (Facts.Closed, §7.2): the autonomy policy granted them under another executor's card, and the
// effective row is intersected with the card of the executor doing the work. A declared effect is then decided again
// under executor's card before its turn (owner rows ask the owner); an effect asked during a turn is asked again.
func (d *decider) uncover(executor string) {
	if !d.in.Facts.Closed[executor] {
		return
	}
	for _, p := range d.in.Facts.Permits {
		if p.Live && p.Auto && !d.revoked[p.ID] {
			if d.revoked == nil {
				d.revoked = map[string]bool{}
			}
			d.revoked[p.ID] = true
			d.act(Action{Kind: ActPermitRevoke, Permit: p.ID})
		}
	}
}

// permitState is the state of a declared effect in this generation: granted (live, or just granted by the owner's
// answer), asked, declined, or "" (not decided yet). merge_own is matched by its tightened form merge_external too.
func (d *decider) permitState(e domain.AskClass) string {
	st := d.st()
	if slices.Contains(d.in.Facts.Declined, e) {
		return "declined"
	}
	state := ""
	for _, p := range d.in.Facts.Permits {
		if p.Effect != e && !(e == domain.ClassMergeOwn && p.Effect == domain.ClassMergeExternal) {
			continue
		}
		mine := slices.Contains(st.Permits, p.ID)
		if (p.Gen != st.Gen && !mine) || d.revoked[p.ID] {
			continue
		}
		switch {
		case p.Live || (mine && d.settled[p.ID]):
			return "granted"
		case p.State == "asked" && !d.settled[p.ID]:
			state = "asked"
		case p.State == "denied" || d.settled[p.ID]:
			if state == "" {
				state = "declined"
			}
		}
	}
	return state
}

// declares reports whether the current step declares effect e (merge_own covers its tightened form merge_external).
func (d *decider) declares(e domain.AskClass) bool {
	step, ok := d.step()
	return ok && slices.ContainsFunc(step.Effects, func(s string) bool {
		return domain.AskClass(s) == e || (domain.AskClass(s) == domain.ClassMergeOwn && e == domain.ClassMergeExternal)
	})
}

// declined takes the current step's declined way (default: to the owner for review).
func (d *decider) declined() {
	d.move(d.s.Graph.Next(d.st().Step, "declined"))
}

// waitStep starts a wait step: the release train's station, a source fact (already attached in this generation counts)
// or a time.
func (d *decider) waitStep(step packs.Step) {
	now := d.in.Now
	switch w := step.Wait; {
	case w == packs.WaitReleaseTrain:
		d.setWait(&WaitState{Kind: WaitTrain, Since: now})
	case strings.HasPrefix(w, packs.WaitFactPrefix):
		typ := strings.TrimPrefix(w, packs.WaitFactPrefix)
		if slices.Contains(d.st().Seen, typ) {
			d.move(d.s.Graph.Next(step.ID, "advance"))
			return
		}
		d.setWait(&WaitState{Kind: WaitFact, Since: now, Until: at(now.Add(FactWait)), Fact: &FactKey{Type: typ}})
	case strings.HasPrefix(w, packs.WaitTimePrefix):
		span, _ := packs.ParseWaitSpan(strings.TrimPrefix(w, packs.WaitTimePrefix)) // checked at load
		d.setWait(&WaitState{Kind: WaitTime, Since: now, Until: at(now.Add(span))})
	}
}

// expand starts the units of an expand step (the planned units) or a subflow step (one unit), then progresses them.
// Planned units that cannot run (none, more than 20, duplicate ids, unknown or cyclic dependencies) send the planning
// step back with the kernel finding units_invalid.
func (d *decider) expand(step packs.Step) {
	st := d.st()
	if w := st.Wait; w != nil && w.Kind == WaitUnits && w.Ref == step.ID {
		d.progressUnits(step)
		return
	}
	var units []Unit
	if step.Kind() == packs.StepKindSubflow {
		units = []Unit{{ID: step.ID, Title: step.ID}}
	} else {
		units = st.Planned
		if why := checkUnits(units); why != "" {
			by := st.PlannedBy
			if by == "" {
				_, i, _ := d.s.Graph.Step(step.ID)
				by = d.s.Graph.Steps[max(i-1, 0)].ID
			}
			d.rework(by, []string{FindingUnitsInvalid + ": " + why})
			return
		}
	}
	st.Units = make([]UnitState, len(units))
	for i, u := range units {
		st.Units[i] = UnitState{ID: u.ID, Title: u.Title, Deps: u.Deps, State: UnitPending}
	}
	st.Planned, st.PlannedBy = nil, ""
	d.setWait(&WaitState{Kind: WaitUnits, Since: d.in.Now, Ref: step.ID})
	d.progressUnits(step)
}

// Bounds of planned units kept in the flow's state, so spec.flow stays within MaxSpecBytes whatever a planning turn
// reports (§7.3): ids and dependencies are checked (checkUnits), each title is cut to unitTitleBytes of JSON-encoded
// text. Briefs are not kept: the planning turn's result holds them whole and each unit item gets its own (startUnit).
const (
	maxUnitIDBytes    = 64
	maxUnitGraphBytes = 2 << 10 // all unit ids and dependencies
	unitTitleBytes    = 240
)

func plannedUnits(us []Unit) []Unit {
	out := make([]Unit, len(us))
	for i, u := range us {
		out[i] = Unit{ID: u.ID, Title: clipJSON(strings.TrimSpace(u.Title), unitTitleBytes), Deps: u.Deps}
	}
	return out
}

// clipJSON cuts s at a rune boundary so that its JSON-encoded text (without quotes) takes at most n bytes; a cut text
// ends with an ellipsis within the limit.
func clipJSON(s string, n int) string {
	if jsonLen(s) <= n {
		return s
	}
	const ell = "…"
	if n < len(ell) {
		return ""
	}
	used, cut := 0, 0
	for i, r := range s {
		if used+runeJSONLen(r) > n-len(ell) {
			break
		}
		used += runeJSONLen(r)
		cut = i + utf8.RuneLen(r)
	}
	return s[:cut] + ell
}

// jsonLen is the length of s as a JSON string body, as encoding/json writes it.
func jsonLen(s string) int {
	n := 0
	for _, r := range s {
		n += runeJSONLen(r)
	}
	return n
}

func runeJSONLen(r rune) int {
	switch {
	case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t':
		return 2
	case r < 0x20 || r == '<' || r == '>' || r == '&' || r == '\u2028' || r == '\u2029' || r == utf8.RuneError:
		return 6
	}
	return utf8.RuneLen(r)
}

// checkUnits is the static check of planned units (§7.3): 1..20 units, unique ids of at most 64 bytes, dependencies on
// other units listed once, ids and dependencies within 2 KB together, no cycle.
func checkUnits(us []Unit) string {
	if len(us) == 0 || len(us) > MaxUnits {
		return "1 to 20 units are needed"
	}
	ids, size := map[string]bool{}, 0
	for _, u := range us {
		if strings.TrimSpace(u.ID) == "" || ids[u.ID] {
			return "every unit needs a unique id"
		}
		if len(u.ID) > maxUnitIDBytes {
			return "unit ids are at most 64 bytes"
		}
		ids[u.ID] = true
		size += len(u.ID)
	}
	deps := map[string][]string{}
	for _, u := range us {
		for i, dep := range u.Deps {
			if !ids[dep] || dep == u.ID {
				return "unit " + u.ID + " depends on " + strconv.Quote(dep) + ", which is not another unit"
			}
			if slices.Contains(u.Deps[:i], dep) {
				return "unit " + u.ID + " lists " + strconv.Quote(dep) + " twice"
			}
			size += len(dep)
		}
		deps[u.ID] = u.Deps
	}
	if size > maxUnitGraphBytes {
		return "the unit ids and dependencies are too long (at most 2 KB together)"
	}
	state := map[string]int{} // 1 visiting, 2 done
	var cyclic func(id string) bool
	cyclic = func(id string) bool {
		switch state[id] {
		case 1:
			return true
		case 2:
			return false
		}
		state[id] = 1
		for _, dep := range deps[id] {
			if cyclic(dep) {
				return true
			}
		}
		state[id] = 2
		return false
	}
	for _, u := range us {
		if cyclic(u.ID) {
			return "the dependencies form a cycle"
		}
	}
	return ""
}

// progressUnits reads the outcomes of running units, skips units whose dependencies did not get done, starts ready units
// up to the step's parallel limit, and joins when every unit has an outcome: an expand step goes on to its next step
// (the next brief summarizes the units), a subflow step goes on when its child is done and takes its fail way otherwise.
func (d *decider) progressUnits(step packs.Step) {
	st := d.st()
	state := map[string]string{}
	for i := range st.Units {
		u := &st.Units[i]
		if u.State == UnitRunning && u.Item != "" {
			switch ph, ok := d.in.Facts.Units[u.Item]; {
			case ok && ph == domain.PhaseDone:
				u.State = UnitDone
			case ok && ph == domain.PhaseDropped:
				u.State = UnitDropped
			}
		}
		state[u.ID] = u.State
	}
	for changed := true; changed; { // a unit whose dependency was dropped or skipped is skipped
		changed = false
		for i := range st.Units {
			u := &st.Units[i]
			if u.State == UnitPending && slices.ContainsFunc(u.Deps, func(dep string) bool { return state[dep] == UnitDropped || state[dep] == UnitSkipped }) {
				u.State, state[u.ID], changed = UnitSkipped, UnitSkipped, true
			}
		}
	}
	limit := d.s.Budget.MaxParallel
	if step.Expand != nil && step.Expand.MaxParallel > 0 {
		limit = step.Expand.MaxParallel
	}
	limit = min(max(limit, 1), MaxParallelCap)
	running := 0
	for _, u := range st.Units {
		if u.State == UnitRunning {
			running++
		}
	}
	for i := range st.Units {
		u := &st.Units[i]
		if running >= limit {
			break
		}
		if u.State == UnitPending && !slices.ContainsFunc(u.Deps, func(dep string) bool { return state[dep] != UnitDone }) {
			u.State, state[u.ID] = UnitRunning, UnitRunning
			running++
			d.act(Action{Kind: ActExpand, Unit: u.ID})
		}
	}
	if running > 0 || slices.ContainsFunc(st.Units, func(u UnitState) bool { return u.State == UnitPending }) {
		return
	}
	d.resume()
	key := "advance"
	if step.Kind() == packs.StepKindSubflow && (len(st.Units) == 0 || st.Units[0].State != UnitDone) {
		key = "fail"
	}
	d.move(d.s.Graph.Next(step.ID, key))
}

// checkTrain continues a member riding a release once the release ended: achieved, the member goes on; ended by the
// owner, the member returns to the station and waits for the next train (from now).
func (d *decider) checkTrain() {
	w := d.st().Wait
	ph := d.in.Facts.Release
	if w == nil || w.Ref == "" || ph == nil || !ph.Terminal() {
		return
	}
	if *ph == domain.PhaseDone {
		d.wake()
		return
	}
	d.setWait(&WaitState{Kind: WaitTrain, Since: d.in.Now})
}
