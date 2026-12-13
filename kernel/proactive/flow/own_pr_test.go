package flow

import (
	"encoding/json"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func (e *env) permits(flow string) []decisions.PermitRow {
	e.t.Helper()
	var ps []decisions.PermitRow
	e.update(func(tx *store.Tx) (err error) { ps, err = decisions.FlowPermits(tx, flow); return })
	return ps
}

func permitOf(ps []decisions.PermitRow, effect domain.AskClass) (decisions.PermitRow, bool) {
	for _, p := range ps {
		if p.Effect == effect {
			return p, true
		}
	}
	return decisions.PermitRow{}, false
}

// A change-delivery flow that has no external subject opens its own pull request in the implement turn under a granted
// push_branch permit: at the merge step merge_own stays merge_own, and with merge_own automatic it is granted without a
// question (§7.2).
func TestOwnPullRequestOfAFlowKeepsMergeOwn(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"deploy": "owner"},
		"role_executor": map[string]string{"implementer": "impl", "reviewer": "rev"},
		"small_change":  map[string]any{"core_paths": []string{"kernel/orders/**", "kernel/risk/**"}}})
	x := e.projectItem(proj, "fix the double charge")
	e.startPlaybook(x, "change-delivery")
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "go test ./kernel/orders/... ok", Evidence: []string{"pr:o/r#7"}})
	e.play(x, "review", Result{Conclusion: ResAdvance})
	if cur := e.current(x); cur.Step != "merge" {
		t.Fatalf("turn in step %s, want merge", cur.Step)
	}
	if n := e.questions(x); n != 0 {
		t.Fatalf("questions = %d, want 0: merge_own is automatic for the flow's own pull request", n)
	}
	ps := e.permits(x)
	if p, ok := permitOf(ps, domain.ClassMergeOwn); !ok || p.State != decisions.PermitGranted || p.Via != decisions.ViaAutonomy || p.Subject != x {
		t.Fatalf("merge_own permit: %+v", ps)
	}
	if _, ok := permitOf(ps, domain.ClassMergeExternal); ok {
		t.Fatalf("merge_own was tightened: %+v", ps)
	}
}

// The same flow asked for merge_own on a pull request that is not its own is tightened: an unknown external subject,
// and its own subject once a pull request opened by someone else is attached to it.
func TestForeignPullRequestStaysMergeExternal(t *testing.T) {
	e := setup(t)
	e.f.o.OwnerOf = func(_ *store.Tx, ev domain.SourceEvent) bool { return ev.SenderVerified && ev.Sender == "me" }
	f := e.newItem("review alice's PR")
	src := domain.Source{ID: "src_code"}
	e.update(func(tx *store.Tx) error {
		if err := runner.AppendInternal(tx, src, domain.SourceEvent{ID: "pr-9-opened", Type: "pr.opened", Subject: "alice's PR", OccurredAt: e.now,
			Sender: "alice", SenderVerified: true, CorrelationKeys: []string{"o/r#9"}}); err != nil {
			return err
		}
		evs, err := runner.Events(tx, src.ID)
		if err != nil || len(evs) != 1 {
			t.Fatalf("source event: %v %d", err, len(evs))
		}
		return runner.SetDisposition(tx, evs[0].ID, domain.DispositionProposed, f, "")
	})
	e.startFlow(f, nil)
	e.sync()
	ask := func(effect, subject string) decisions.PermitResult {
		var r decisions.PermitResult
		_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": effect, "subject": subject}), &r)
		return r
	}
	// The flow was granted push_branch for itself, as its implement step would be.
	if r := ask("push_branch", f); r.State != decisions.PermitGranted {
		t.Fatalf("push_branch: %+v", r)
	}
	if r := ask("merge_own", "o/r#9"); r.Effect != domain.ClassMergeExternal {
		t.Fatalf("someone else's PR by key: %+v", r)
	}
	if r := ask("merge_own", f); r.Effect != domain.ClassMergeExternal {
		t.Fatalf("the flow's own subject with a foreign PR attached: %+v", r)
	}
}

// A manual flow.permit for an external subject the flow never opened is tightened even when the flow was granted
// push_branch for itself: the grant says what the flow pushed, not whose pull request the subject is.
func TestManualPermitOfUnknownSubjectStaysMergeExternal(t *testing.T) {
	e := setup(t)
	e.f.o.OwnerOf = func(_ *store.Tx, ev domain.SourceEvent) bool { return ev.SenderVerified && ev.Sender == "me" }
	f := e.newItem("ship it")
	e.startFlow(f, nil)
	e.sync()
	ask := func(effect, subject string) decisions.PermitResult {
		var r decisions.PermitResult
		_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": effect, "subject": subject}), &r)
		return r
	}
	if r := ask("push_branch", f); r.State != decisions.PermitGranted {
		t.Fatalf("push_branch: %+v", r)
	}
	if r := ask("merge_own", "o/r#77"); r.Effect != domain.ClassMergeExternal {
		t.Fatalf("unknown external subject: %+v", r)
	}
}

// A turn that asks for push_branch by hand and then merge_own for the flow itself is tightened: only the step engine's
// own grant (no turn) counts as the flow having opened the pull request.
func TestManualPushBranchPermitDoesNotMakeMergeOwn(t *testing.T) {
	e := setup(t)
	f := e.newItem("ship it")
	e.startFlow(f, nil)
	e.sync()
	ask := func(effect, subject string) decisions.PermitResult {
		var r decisions.PermitResult
		_ = json.Unmarshal(e.must(mainAgent, "flow.permit", map[string]any{"id": f, "effect": effect, "subject": subject}), &r)
		return r
	}
	if r := ask("push_branch", f); r.State != decisions.PermitGranted {
		t.Fatalf("push_branch: %+v", r)
	}
	if r := ask("merge_own", f); r.Effect != domain.ClassMergeExternal {
		t.Fatalf("manual push_branch then merge_own on the flow itself: %+v", r)
	}
}

// A flow that carries an external correlation key has an external subject: even the step engine's push_branch grant
// does not make the flow its own subject.
func TestFlowWithExternalKeyStaysMergeExternal(t *testing.T) {
	e, proj := deliveryEnv(t)
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"deploy": "owner"},
		"role_executor": map[string]string{"implementer": "impl", "reviewer": "rev"},
		"small_change":  map[string]any{"core_paths": []string{"kernel/orders/**", "kernel/risk/**"}}})
	x := e.projectItem(proj, "fix the double charge")
	e.startPlaybook(x, "change-delivery")
	e.update(func(tx *store.Tx) error {
		_, _, err := items.RelateKey(tx, x, items.Correlation{Key: "o/r#9"}, e.now)
		return err
	})
	e.play(x, "implement", Result{Conclusion: ResAdvance, Change: bigChange, Verification: "go test ./kernel/orders/... ok", Evidence: []string{"pr:o/r#7"}})
	e.play(x, "review", Result{Conclusion: ResAdvance})
	ps := e.permits(x)
	if _, ok := permitOf(ps, domain.ClassMergeOwn); ok {
		t.Fatalf("merge_own was not tightened: %+v", ps)
	}
	if _, ok := permitOf(ps, domain.ClassMergeExternal); !ok {
		t.Fatalf("no merge_external permit: %+v", ps)
	}
}
