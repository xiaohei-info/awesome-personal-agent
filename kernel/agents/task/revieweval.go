package task

// The review-evaluation material (review_eval_data, §7.3, C.7): a zero-table aggregate of the review process since the
// previous valid review-eval brief of the instance. It reads the live event log by (type, seq) from the cursor kept in
// that brief's spec (last_seq), looks flows, turns and items up by primary key, and settles every review finding by
// (flow, finding id) across the rounds of a flow. Nothing is stored for it: the new cursor goes into the brief's spec.

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

const (
	reviewEvalMaterial = "review_eval_data"
	reviewEvalTop      = 20  // samples per list
	reviewEvalPage     = 500 // events per index page
	reviewEvalClip     = 300 // runes of a finding's evidence in a sample
	reviewEvalBody     = 4000

	// SkipNoReviewEvalData is why a review-eval firing is skipped when nothing new was reviewed or rolled back (zero tokens).
	SkipNoReviewEvalData   = "跳过：周期内无新增评审或回滚数据"
	SkipNoReviewEvalDataEn = "skipped: no review or rollback data in the period"
)

// reviewEvalSeq is what the cursor of a review-eval brief lives in: spec.last_seq next to spec.since and spec.until.
type reviewEvalSeq struct {
	Until   time.Time `json:"until"`
	LastSeq int64     `json:"last_seq"`
}

// reviewEvalCursor reads the cursor of the latest valid brief of instance (zero for the first one).
func reviewEvalCursor(tx *store.Tx, instance string, fields []string) (int64, error) {
	all, err := items.ByOriginSource(tx, domain.OriginInstancePrefix+instance)
	if err != nil {
		return 0, err
	}
	var best reviewEvalSeq
	var bestAt time.Time
	for _, it := range all {
		if it.Kind != domain.KindBrief || !validResult(it, fields) {
			continue
		}
		var sp reviewEvalSeq
		_ = json.Unmarshal(it.Spec, &sp)
		if sp.Until.After(best.Until) || sp.Until.Equal(best.Until) && it.CreatedAt.After(bestAt) {
			best, bestAt = sp, it.CreatedAt
		}
	}
	return best.LastSeq, nil
}

type reTurn struct {
	No       int    `json:"no"`
	Step     string `json:"step"`
	Executor string `json:"executor"`
}

type reFinding struct {
	ID          string `json:"id"`
	Severity    string `json:"severity"`
	Evidence    string `json:"evidence"`
	Status      string `json:"status"`
	PreExisting bool   `json:"pre_existing"`
}

// reRound is one reported review turn of a flow.
type reRound struct {
	no         int
	executor   string
	conclusion string
	findings   []reFinding
}

// reFlow collects what the window and the flow's own history say about one flow.
type reFlow struct {
	id, project string
	rounds      []reRound
	rollback    bool
	prs         []string
	backs       []string // handed_back codes: "again" (budget of again), "not_converging"
}

type reSample struct {
	Flow     string `json:"flow"`
	Finding  string `json:"finding"`
	Severity string `json:"severity"`
	Rounds   int    `json:"rounds,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

type reBucket struct {
	Project               string         `json:"project"`
	Executor              string         `json:"executor"`
	FlowsReviewed         int            `json:"flows_reviewed"`
	ReviewTurns           int            `json:"review_turns"`
	AvgReviewRounds       float64        `json:"avg_review_rounds"`
	FirstPassRate         float64        `json:"first_pass_rate"`
	MaxAgainHandbacks     int            `json:"max_again_handbacks"`
	NotConvergingHandback int            `json:"not_converging_handbacks"`
	FindingsBySeverity    map[string]int `json:"findings_by_severity"`
	FixedCount            int            `json:"fixed_count"`
	WontfixCount          int            `json:"wontfix_count"`
	UnresolvedCount       int            `json:"unresolved_count"`
	PreExistingCount      int            `json:"pre_existing_count"`
	WontfixRate           float64        `json:"wontfix_rate"`
	BlockerAcceptanceRate float64        `json:"blocker_acceptance_rate"`
	Wontfix               []reSample     `json:"top_wontfix"`
	Blockers              []reSample     `json:"top_blockers"`

	firstPass, blockers, blockersFixed int
	flows                              map[string]bool
}

type reRollback struct {
	Flow    string   `json:"flow"`
	Project string   `json:"project"`
	PRs     []string `json:"member_prs"`
}

type reIncident struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Project string   `json:"project"`
	Tags    []string `json:"tags"`
}

type reMaterial struct {
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Content string `json:"content,omitempty"`
}

// reviewEvalData is the material body and, with LastSeq, the cursor the brief records.
type reviewEvalData struct {
	Buckets   []*reBucket  `json:"buckets"`
	Rollbacks []reRollback `json:"rollbacks"`
	Incidents []reIncident `json:"incidents"`
	Materials []reMaterial `json:"project_materials"`
	LastSeq   int64        `json:"last_seq"`
}

func (d reviewEvalData) empty() bool {
	return len(d.Buckets) == 0 && len(d.Rollbacks) == 0 && len(d.Incidents) == 0
}

// reviewEvalScan aggregates everything after cursor for the projects in scope (nil: all).
func reviewEvalScan(tx *store.Tx, cursor int64, scope map[string]bool) (reviewEvalData, error) {
	out := reviewEvalData{LastSeq: cursor, Buckets: []*reBucket{}, Rollbacks: []reRollback{}, Incidents: []reIncident{}, Materials: []reMaterial{}}
	touched := map[string]bool{} // flows with a new turn, hand-back or end
	started := map[string]bool{} // flows with a rollback turn in the window
	backs := map[string][]string{}
	read := func(typ string, each func(e domain.Event)) error {
		for after := cursor; ; {
			es, err := eventlog.Query(tx, eventlog.Filter{Type: typ}, after, reviewEvalPage)
			if err != nil {
				return err
			}
			for _, e := range es {
				after, out.LastSeq = e.Event.Seq, max(out.LastSeq, e.Event.Seq)
				if !e.Tombstone && e.Event.Imported == "" {
					each(e.Event)
				}
			}
			if len(es) < reviewEvalPage {
				return nil
			}
		}
	}
	var incidentEv []domain.Event
	for _, step := range []struct {
		typ  string
		each func(e domain.Event)
	}{
		{domain.EvFlowTurnReported, func(e domain.Event) { touched[e.Object] = true }},
		{domain.EvFlowFinished, func(e domain.Event) { touched[e.Object] = true }},
		{domain.EvFlowTurnStarted, func(e domain.Event) {
			var p struct{ Step string }
			if json.Unmarshal(e.Payload, &p) == nil && strings.EqualFold(p.Step, "rollback") {
				started[e.Object], touched[e.Object] = true, true
			}
		}},
		{domain.EvFlowHandedBack, func(e domain.Event) {
			var p struct {
				Code   string
				Params struct{ Limit string }
			}
			if json.Unmarshal(e.Payload, &p) != nil {
				return
			}
			switch {
			case p.Code == string(domain.AskFlowNotConverging):
				backs[e.Object] = append(backs[e.Object], "not_converging")
			case p.Code == string(domain.AskFlowBudgetExhausted) && p.Params.Limit == "again":
				backs[e.Object] = append(backs[e.Object], "again")
			default:
				return
			}
			touched[e.Object] = true
		}},
		{domain.EvItemCreated, func(e domain.Event) { incidentEv = append(incidentEv, e) }},
	} {
		if err := read(step.typ, step.each); err != nil {
			return out, err
		}
	}
	ids := slices.Sorted(func(yield func(string) bool) {
		for id := range touched {
			if !yield(id) {
				return
			}
		}
	})
	flowItems, err := items.GetMany(tx, ids)
	if err != nil {
		return out, err
	}
	buckets := map[string]*reBucket{}
	bucket := func(project, executor string) *reBucket {
		k := project + "\x00" + executor
		if buckets[k] == nil {
			buckets[k] = &reBucket{Project: project, Executor: executor, FindingsBySeverity: map[string]int{}, Wontfix: []reSample{}, Blockers: []reSample{}, flows: map[string]bool{}}
		}
		return buckets[k]
	}
	projects := map[string]bool{}
	for _, id := range ids {
		fi, ok := flowItems[id]
		if !ok || scope != nil && !scope[fi.Project] {
			continue
		}
		f := &reFlow{id: id, project: fi.Project, backs: backs[id], rollback: started[id]}
		if err := loadFlow(tx, f); err != nil {
			return out, err
		}
		projects[f.project] = true
		if f.rollback {
			out.Rollbacks = append(out.Rollbacks, reRollback{Flow: id, Project: f.project, PRs: nonNil(f.prs)})
		}
		f.fold(bucket)
	}
	for _, e := range incidentEv {
		var p struct {
			Item struct {
				ID, Title, Project string
				Tags               []string
			}
		}
		if json.Unmarshal(e.Payload, &p) != nil || scope != nil && !scope[p.Item.Project] ||
			!slices.ContainsFunc(p.Item.Tags, func(t string) bool { return t == "incident" || t == "review-miss" }) {
			continue
		}
		projects[p.Item.Project] = true
		out.Incidents = append(out.Incidents, reIncident{ID: p.Item.ID, Title: p.Item.Title, Project: p.Item.Project, Tags: p.Item.Tags})
	}
	for _, b := range buckets {
		b.finish()
		out.Buckets = append(out.Buckets, b)
	}
	slices.SortFunc(out.Buckets, func(a, b *reBucket) int {
		return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.Executor, b.Executor))
	})
	if out.Materials, err = reviewEvalMaterials(tx, projects); err != nil {
		return out, err
	}
	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// loadFlow reads every reported turn of f from its own events (so findings reconcile across the windows) and
// the turn items by primary key.
func loadFlow(tx *store.Tx, f *reFlow) error {
	es, err := eventlog.ReadObjectLive(tx, f.id)
	if err != nil {
		return err
	}
	var turns []string
	for _, e := range es {
		if e.Tombstone {
			continue
		}
		var p struct {
			Turn string
			Step string
		}
		if json.Unmarshal(e.Event.Payload, &p) != nil {
			continue
		}
		switch e.Event.Type {
		case domain.EvFlowTurnReported:
			turns = append(turns, p.Turn)
		case domain.EvFlowTurnStarted:
			if strings.EqualFold(p.Step, "rollback") {
				f.rollback = true
			}
		}
	}
	m, err := items.GetMany(tx, turns)
	if err != nil {
		return err
	}
	for _, id := range turns {
		it, ok := m[id]
		if !ok {
			continue
		}
		var sp struct {
			Turn   *reTurn `json:"turn"`
			Result *struct {
				Conclusion string      `json:"conclusion"`
				Findings   []reFinding `json:"findings"`
				Evidence   []string    `json:"evidence"`
			} `json:"result"`
		}
		if it.Kind != domain.KindFlowTurn || json.Unmarshal(it.Spec, &sp) != nil || sp.Turn == nil || sp.Result == nil {
			continue
		}
		step := strings.ToLower(sp.Turn.Step)
		switch {
		case strings.HasPrefix(step, "review"):
			f.rounds = append(f.rounds, reRound{no: sp.Turn.No, executor: sp.Turn.Executor, conclusion: sp.Result.Conclusion, findings: sp.Result.Findings})
		case step == "rollback":
			for _, ev := range sp.Result.Evidence {
				if strings.HasPrefix(ev, "pr:") && !slices.Contains(f.prs, ev) {
					f.prs = append(f.prs, ev)
				}
			}
		}
	}
	slices.SortStableFunc(f.rounds, func(a, b reRound) int { return cmp.Compare(a.no, b.no) })
	return nil
}

// fold settles the findings of f and adds them to the bucket of the executor that reviewed last.
func (f *reFlow) fold(bucket func(project, executor string) *reBucket) {
	if len(f.rounds) == 0 {
		if len(f.backs) > 0 {
			b := bucket(f.project, "")
			for _, c := range f.backs {
				b.addBack(c)
			}
		}
		return
	}
	last := f.rounds[len(f.rounds)-1]
	b := bucket(f.project, last.executor)
	b.flows[f.id] = true
	b.ReviewTurns += len(f.rounds)
	if f.rounds[0].conclusion == "advance" {
		b.firstPass++
	}
	for _, c := range f.backs {
		b.addBack(c)
	}
	type state struct {
		reFinding
		lastRound, seen int
		pre             bool
	}
	st := map[string]*state{}
	var order []string
	for i, r := range f.rounds {
		for _, fd := range r.findings {
			s := st[fd.ID]
			if s == nil {
				s = &state{}
				st[fd.ID] = s
				order = append(order, fd.ID)
			}
			s.reFinding, s.lastRound, s.seen = fd, i, s.seen+1
			s.pre = s.pre || fd.PreExisting
		}
	}
	for _, id := range order {
		s := st[id]
		if s.pre {
			b.PreExistingCount++
			continue
		}
		b.FindingsBySeverity[s.Severity]++
		switch {
		case s.Status == "wontfix":
			b.WontfixCount++
			b.Wontfix = append(b.Wontfix, reSample{Flow: f.id, Finding: id, Severity: s.Severity, Rounds: s.seen, Evidence: clip(s.Evidence)})
		case s.Status == "fixed" || s.lastRound < len(f.rounds)-1: // open then absent from a later round: fixed after the fix turn
			b.FixedCount++
		default:
			b.UnresolvedCount++
		}
		if s.Severity == "blocker" {
			b.blockers++
			if s.Status == "fixed" || s.Status == "open" && s.lastRound < len(f.rounds)-1 {
				b.blockersFixed++
			}
			b.Blockers = append(b.Blockers, reSample{Flow: f.id, Finding: id, Severity: s.Severity, Rounds: s.seen, Evidence: clip(s.Evidence)})
		}
	}
}

func (b *reBucket) addBack(code string) {
	if code == "again" {
		b.MaxAgainHandbacks++
	} else {
		b.NotConvergingHandback++
	}
}

func clip(s string) string {
	if r := []rune(s); len(r) > reviewEvalClip {
		return string(r[:reviewEvalClip]) + "…"
	}
	return s
}

func (b *reBucket) finish() {
	b.FlowsReviewed = len(b.flows)
	if n := float64(b.FlowsReviewed); n > 0 {
		b.AvgReviewRounds, b.FirstPassRate = float64(b.ReviewTurns)/n, float64(b.firstPass)/n
	}
	if d := b.FixedCount + b.WontfixCount + b.UnresolvedCount; d > 0 {
		b.WontfixRate = float64(b.WontfixCount) / float64(d)
	}
	if b.blockers > 0 {
		b.BlockerAcceptanceRate = float64(b.blockersFixed) / float64(b.blockers)
	}
	top := func(s []reSample) []reSample {
		slices.SortStableFunc(s, func(x, y reSample) int {
			return cmp.Or(-cmp.Compare(x.Rounds, y.Rounds), cmp.Compare(x.Flow+x.Finding, y.Flow+y.Finding))
		})
		return s[:min(len(s), reviewEvalTop)]
	}
	b.Wontfix, b.Blockers = top(b.Wontfix), top(b.Blockers)
}

// reviewEvalMaterials lists the review_focus and review_eval materials of the projects in the data.
func reviewEvalMaterials(tx *store.Tx, projects map[string]bool) ([]reMaterial, error) {
	out := []reMaterial{}
	for _, p := range slices.Sorted(func(yield func(string) bool) {
		for k := range projects {
			if !yield(k) {
				return
			}
		}
	}) {
		if p == "" {
			continue
		}
		ms, err := materials.List(tx, p)
		if err != nil {
			return nil, err
		}
		for _, m := range ms {
			if m.Kind != "review_focus" && m.Kind != "review_eval" {
				continue
			}
			rm := reMaterial{Project: p, Kind: m.Kind, Title: m.Title}
			if m.CurrentRev != "" {
				if rev, err := materials.GetRevision(tx, m.CurrentRev); err == nil {
					rm.Content = rev.Content
					if r := []rune(rm.Content); len(r) > reviewEvalBody {
						rm.Content = string(r[:reviewEvalBody]) + "…"
					}
				}
			}
			out = append(out, rm)
		}
	}
	return out, nil
}

// reviewEvalScope reads params.projects of the instance.
func reviewEvalScope(params json.RawMessage) map[string]bool {
	var p struct {
		Projects []string `json:"projects"`
	}
	_ = json.Unmarshal(params, &p)
	if len(p.Projects) == 0 {
		return nil
	}
	m := map[string]bool{}
	for _, id := range p.Projects {
		m[id] = true
	}
	return m
}

// reviewEvalHasData is the zero-token skip check: whether anything reviewable happened since the instance's last valid brief.
func reviewEvalHasData(tx *store.Tx, instance string, params json.RawMessage, fields []string) (bool, error) {
	cur, err := reviewEvalCursor(tx, instance, fields)
	if err != nil {
		return false, err
	}
	d, err := reviewEvalScan(tx, cur, reviewEvalScope(params))
	return !d.empty(), err
}
