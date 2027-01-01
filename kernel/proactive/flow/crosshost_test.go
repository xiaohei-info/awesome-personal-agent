package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/decisions"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/materials"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
)

// farScript plays an executor on another machine: it records its arguments in the run directory and, by its profile,
// returns a turn result on stdout (ok), prints no result (mute), or cannot be reached (down, exit 75).
const farScript = `d="$2"; printf '%s\n' "$@" > "$d/argv"
prev=""; mode=""
for a in "$@"; do [ "$prev" = "--profile" ] && mode="$a"; prev="$a"; done
case "$mode" in
down) exit 75;;
mute) echo "worked, forgot the result"; exit 0;;
bad) printf '%s\n' '{"conclusion":"again","summary":"bad","progress":{"progressed":false},"findings":[{"id":"F1","severity":"blocker","status":"open","evidence":"e","upstream":"wp00-unit"}]}'; exit 0;;
esac
echo "some log line"
printf '%s\n' '{"conclusion":"advance","summary":"implemented on another host","progress":{"progressed":true,"actions":["edit"]},"verification":"go test ./... ok","assumptions":["the base branch is green"],"rollback":"revert the merge commit","change":{"files":1,"additions":3,"deletions":1,"paths":["README.md"]}}'
`

// live is the real launch path of turns: background.Service over a proc dispatcher running farScript. Queued runs start
// only in settle, one step at a time, so the engine never sees a run end while it is still stepping.
type live struct {
	runs, script string
	done         chan proc.Result
	disp         *proc.Dispatcher
	open         atomic.Bool
}

// Dispatch starts queued runs only while settle lets them (background.Queue).
func (l *live) Dispatch(ctx context.Context) error {
	if !l.open.Load() {
		return nil
	}
	return l.disp.Dispatch(ctx)
}

// setupCrossHost is the flow env with the real launch path of turns on the APA host h.
func setupCrossHost(t *testing.T) (*env, *live) {
	t.Helper()
	l := &live{runs: filepath.Join(t.TempDir(), "runs"), done: make(chan proc.Result, 16)}
	e := setupWith(t, func(e *env) Starter {
		var svc *background.Service
		disp := proc.New(e.st, config.Config{MaxSubprocesses: 4, MaxShortSubprocesses: 1, RunRetryBackoff: []time.Duration{time.Millisecond}}, proc.Options{
			Limits: func(*store.Tx) (int, int, error) {
				if l.open.Load() {
					return 4, 1, nil
				}
				return 0, 0, nil
			},
			CheckAgent: executors.CheckRun, CheckStarted: executors.CheckStarted,
			// Close the gate before settling so a failover turn queued by Settle cannot start until the next l.settle (the
			// dispatcher also dispatches by itself when a run ends, so the gate is its quota, see Limits).
			OnResult:  func(r proc.Result) { l.open.Store(false); svc.Settle(bg, r); l.done <- r },
			OnStarted: func(r domain.Run) { svc.Started(r) },
		})
		t.Cleanup(disp.Close)
		l.disp = disp
		ld := packs.New(packs.Options{Builtin: rootpacks.FS, Kinds: items.NewKinds()})
		if _, err := ld.Load(); err != nil {
			t.Fatal(err)
		}
		var err error
		if svc, err = background.New(background.Options{Store: e.st, Exec: e.x, Packs: ld, Queue: l, RunsDir: l.runs, Owner: "owner", Host: "h", Stop: disp,
			Now: func() time.Time { return e.now }, OnError: func(_ string, err error) { t.Errorf("background: %v", err) }}); err != nil {
			t.Fatal(err)
		}
		svc.Attach(e.x)
		return svc
	})
	l.script = filepath.Join(t.TempDir(), "far.sh")
	if err := os.WriteFile(l.script, []byte(farScript), 0o700); err != nil {
		t.Fatal(err)
	}
	return e, l
}

// declareFar registers the declaration px (its card opens "Decide for me") with executors on other hosts: px.a
// (profile ok on host a), px.b (ok, host b), px.down (unreachable, host c), px.mute (no result, host d), and px.here on
// the APA host.
func (l *live) declareFar(e *env) {
	e.t.Helper()
	script := l.script
	far := func(id, profile, host string) map[string]any {
		return map[string]any{"id": id, "kind": "remote-agent", "host": host, "handle": map[string]string{"profile": profile}}
	}
	e.must(ownerID, "executor.register", map[string]any{"harness": "px",
		"executor_args": map[string]any{"profile": []string{"--profile", "{profile}"}},
		"headless": map[string]any{"command": []string{"sh", script, "{prompt}", "{run_dir}"}, "session": map[string]any{"extract": "$.session_id"}, "access": map[string]any{"read": []string{}},
			"remote_args": []string{"--schema", "{report_schema}", "--item={item_id}", "--repo={repo}", "--checkout={checkout}"},
			"exit_codes":  map[string]any{"unreachable": []int{75}}},
		"executors": []map[string]any{far("px.a", "ok", "a"), far("px.b", "ok", "b"), far("px.down", "down", "c"), far("px.mute", "mute", "d"), far("px.bad", "bad", "e"),
			{"id": "px.here", "kind": "external-cli", "handle": map[string]string{"profile": "ok"}}}})
	e.update(func(tx *store.Tx) error {
		_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error {
			p.AgentCards["px"] = policy.DefaultCard().With(policy.GroupDecide)
			return nil
		})
		return err
	})
}

// settle starts the queued turn run, waits for it to settle and lets the engine take its signals.
func (l *live) settle(e *env) proc.Result {
	e.t.Helper()
	l.open.Store(true)
	if err := l.disp.Dispatch(bg); err != nil {
		e.t.Fatal(err)
	}
	select {
	case r := <-l.done:
		l.open.Store(false)
		e.sync()
		return r
	case <-time.After(10 * time.Second):
		e.t.Fatal("no turn run settled")
	}
	return proc.Result{}
}

// argv is what the executor's command got for run.
func (l *live) argv(t *testing.T, run string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(l.runs, run, "argv"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// crossHostProject is a delivery project whose implementer role is played by pool, with a repository, and the
// executors of declareFar.
func (e *env) crossHostProject(l *live, pool ...string) (string, string) {
	proj := e.deliveryProject()
	l.declareFar(e)
	const repo = "https://git.example/o/ledger.git"
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": repo})
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "autonomy": map[string]string{"merge_own": "owner", "deploy": "owner"},
		"role_executor": map[string]any{"implementer": pool, "reviewer": pool, "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops"}})
	return proj, repo
}

// A playbook step turn goes to an executor on another host (§7.3, §13.6): the turn runs in cross-host mode (the
// cross-host wrapper with the protocol, the flow item's body and the brief; remote_args with the flow item and the
// project's repository; the turn result structure in the run directory; no key), its result comes back on stdout and
// the kernel reports it with the run's id, so the flow moves on as for a turn on the APA host.
func TestCrossHostTurnRunsAndReportsThroughStdout(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, repo := e.crossHostProject(l, "px.a")
	x := e.projectItem(proj, "x")
	e.must(ownerID, "item.update", map[string]any{"id": x, "body": "FLOW-BODY: change the README"})
	e.startPlaybook(x, "change-delivery")
	t1 := e.current(x)
	res := l.settle(e)

	argv := l.argv(t, res.Run.ID)
	joined := strings.Join(argv, "\n")
	for _, want := range []string{"--item=" + x, "--repo=" + repo, "--checkout=", "--schema"} {
		if !slices.Contains(argv, want) && !strings.Contains(joined, want) {
			t.Fatalf("argv lacks %q: %q", want, argv)
		}
	}
	for _, want := range []string{"这台机器上没有 APA", "----- 回合协议 -----", "FLOW-BODY: change the README", "流程 " + x} {
		if !strings.Contains(joined, want) {
			t.Fatalf("the cross-host prompt lacks %q", want)
		}
	}
	if schema, err := os.ReadFile(filepath.Join(l.runs, res.Run.ID, executors.ReportSchemaFile)); err != nil || string(schema) != string(ResultSchema(nil)) {
		t.Fatalf("turn result structure in the run directory: %s %v", schema, err)
	}
	if s := res.Run.AgentSnapshot; s == nil || !s.Remote || s.Executor != "px.a" {
		t.Fatalf("run snapshot: %+v", s)
	}

	turn := e.item(t1.ID)
	_, r, _ := turnOf(turn)
	if turn.Phase != domain.PhaseDone || r == nil || r.Conclusion != ResAdvance || r.Verification == "" {
		t.Fatalf("the stdout result was not reported: %s %+v", turn.Phase, r)
	}
	var by domain.Actor
	e.update(func(tx *store.Tx) error {
		ev := e.events(tx, domain.EvFlowTurnReported, x)
		if len(ev) != 1 {
			t.Fatalf("flow.turn_reported events: %d", len(ev))
		}
		by = ev[0].Actor
		return nil
	})
	if by.Type != domain.ActorSystem || by.Run != res.Run.ID {
		t.Fatalf("the kernel reports for the run: %+v", by)
	}
	st := e.spec(x).State
	if st.Last == nil || st.Last.Turn != t1.ID || st.Last.Conclusion != ResAdvance || st.Step == "implement" {
		t.Fatalf("the flow did not move on from the reported turn: %+v", st)
	}
}

// Every turn's brief names the project guideline as a hard constraint (§12.5): a turn on the APA host gets the command
// that reads the material, a cross-host turn the section carried after its brief and no apa command; a project without
// a guideline still points at the repository's AGENTS.md.
func TestBriefPointsAtTheProjectGuideline(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.a")
	if err := materials.RegisterWith(e.x, packMaterialSource{e.f.o.Packs}); err != nil {
		t.Fatal(err)
	}
	const head = "项目规范是本流程每个环节的硬约束"
	bare := e.projectItem(proj, "no guideline")
	e.startPlaybook(bare, "change-delivery")
	if body := e.item(e.current(bare).ID).Body; !strings.Contains(body, head+"，动手前先读：所改仓库根目录的 AGENTS.md") {
		t.Fatalf("without a guideline the brief does not point at AGENTS.md:\n%s", body)
	}
	l.settle(e)

	var m materials.Result
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{"project": proj, "kind": "guideline", "title": "g",
		"content": "## 约定\n\n- NO-NEW-DAEMONS", "reason": "r"}), &m)
	e.must(ownerID, "revision.confirm", map[string]any{"id": m.Revision})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	if body := e.item(e.current(x).ID).Body; !strings.Contains(body, head) || !strings.Contains(body, "apa material show "+m.Material+" --full（rev="+m.Revision+"）") {
		t.Fatalf("the brief does not say how to read the guideline:\n%s", body)
	}
	far := strings.Join(l.argv(t, l.settle(e).Run.ID), "\n")
	for _, want := range []string{head + "，动手前先读：随附在最后的「项目规范」一节（rev=" + m.Revision + "）", "NO-NEW-DAEMONS"} {
		if !strings.Contains(far, want) {
			t.Fatalf("the cross-host prompt lacks %q:\n%s", want, far)
		}
	}
	if strings.Contains(far, "apa material show") {
		t.Fatalf("the cross-host prompt reads the ledger:\n%s", far)
	}
}

// A cross-host turn that cannot be reached is passed on to the next executor of the pool on another host (a transient
// fault, §7.3); one whose output carries no turn result ended without one and gets its supplementary turn, with the
// reason on the run.
func TestCrossHostTurnFailover(t *testing.T) {
	t.Run("unreachable goes on to the next host", func(t *testing.T) {
		e, l := setupCrossHost(t)
		proj, _ := e.crossHostProject(l, "px.down", "px.b")
		x := e.projectItem(proj, "x")
		e.startPlaybook(x, "change-delivery")
		if got := e.current(x).Executor; got != "px.down" {
			t.Fatalf("first turn on %s", got)
		}
		first := l.settle(e)
		if first.Run.Fault == nil || first.Run.Fault.Code != domain.FaultUnreachable {
			t.Fatalf("the down host: %s %+v", first.Run.State, first.Run.Fault)
		}
		t2 := e.current(x)
		if t2.Executor != "px.b" || t2.Retries != 1 || !slices.Equal(triedIDs(t2.Tried), []string{"px.down"}) {
			t.Fatalf("failover turn %+v", t2)
		}
		l.settle(e)
		if _, r, _ := turnOf(e.item(t2.ID)); r == nil || r.Conclusion != ResAdvance {
			t.Fatalf("the failover turn on px.b did not report: %+v", r)
		}
	})
	t.Run("no result in the output", func(t *testing.T) {
		e, l := setupCrossHost(t)
		proj, _ := e.crossHostProject(l, "px.mute")
		x := e.projectItem(proj, "x")
		e.startPlaybook(x, "change-delivery")
		t1 := e.current(x)
		l.settle(e)
		var fin map[string]any
		e.update(func(tx *store.Tx) error {
			ev := e.events(tx, domain.EvRunFinished, t1.ID)
			if len(ev) != 1 {
				t.Fatalf("run.finished on the turn: %d", len(ev))
			}
			return json.Unmarshal(ev[0].Payload, &fin)
		})
		if msg, _ := fin["error"].(string); !strings.Contains(msg, "conclusion") {
			t.Fatalf("the run does not say why the turn has no result: %v", fin)
		}
		if fin["fault"] != nil {
			t.Fatalf("cross-host LLM run without report:stdout must not set a fault: %v", fin["fault"])
		}
		t2 := e.current(x)
		if !t2.Supplement || t2.ID == t1.ID {
			t.Fatalf("no supplementary turn: %+v", t2)
		}
		if !strings.Contains(t2.SupplementReason, "conclusion") {
			t.Fatalf("supplementary turn missing rejection reason: %q", t2.SupplementReason)
		}
		if body := e.item(t2.ID).Body; !strings.Contains(body, "conclusion") {
			t.Fatalf("supplementary turn brief missing rejection reason: %s", body)
		}
		res2 := l.settle(e)
		prompt2, err := os.ReadFile(filepath.Join(l.runs, res2.Run.ID, "prompt.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(prompt2), "conclusion") {
			t.Fatalf("supplementary cross-host prompt missing rejection reason")
		}
	})
}

// The executors of a pool on other hosts pass the same start check as on the APA host (§7.3, §14.7): one the project
// does not allow, or (under cwd_mode project_checkout) one for which the project has no repository, is passed over
// before any turn is made; a coordinator turn does not cross hosts.
func TestCrossHostTurnStartCheck(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.a", "px.b")
	e.must(ownerID, "project.allowed_executors.set", map[string]any{"id": proj, "executors": []string{"px.b", "planner", "ops", "impl", "main"}})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	if got := e.current(x).Executor; got != "px.b" {
		t.Fatalf("turn on %s, want px.b (px.a is not allowed in the project)", got)
	}

	var p struct{ ID string }
	_ = json.Unmarshal(e.must(ownerID, "project.create", map[string]any{"name": "no-repo"}), &p)
	var pr domain.Project
	e.update(func(tx *store.Tx) (err error) { pr, err = projects.Get(tx, p.ID); return })
	starter := e.f.o.Starter
	e.update(func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		for _, c := range []struct{ executor, runner, cwd, want string }{
			{"px.a", executors.RunnerTask, "project_checkout", background.RefusedNoCheckout},
			{"px.a", executors.RunnerTask, "", ""},
			{"px.a", executors.RunnerMainSession, "", background.RefusedNotLaunchable},
			{"px.here", executors.RunnerTask, "project_checkout", background.RefusedNoCheckout},
		} {
			r, err := starter.TurnRefusal(tx, pol, c.executor, c.runner, c.cwd, &pr)
			if err != nil {
				return err
			}
			if got := ""; r != nil && r.Reason != c.want || r == nil && c.want != "" {
				if r != nil {
					got = r.Reason
				}
				t.Errorf("%s %s cwd=%q: refused %q, want %q", c.executor, c.runner, c.cwd, got, c.want)
			}
		}
		return nil
	})
}

// A failover from an executor on another host to one of another Agent whose card does not open "Decide for me" revokes
// the automatic grant and asks the owner before the new executor's turn starts, as on the APA host (§7.2, §14.5).
func TestCrossHostFailoverAcrossAgentsDecidesEffectsAgain(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.down", "py.e") // py.e: another Agent, default card
	e.must(ownerID, "executor.register", map[string]any{"harness": "py",
		"headless":  map[string]any{"command": []string{"true", "{prompt}", "{run_dir}"}, "session": map[string]any{"extract": "$.session_id"}, "access": map[string]any{"read": []string{}}},
		"executors": []map[string]any{{"id": "py.e", "kind": "remote-agent", "host": "e"}}})
	x := e.projectItem(proj, "x")
	e.startPlaybook(x, "change-delivery")
	l.settle(e)
	it := e.item(x)
	if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Params["class"] != string(domain.ClassPushBranch) || e.spec(x).State.Turn != nil {
		t.Fatalf("the effect was not asked before the turn on py.e: %s %+v", it.Phase, it.Ask)
	}
	var ps []decisions.PermitRow
	e.update(func(tx *store.Tx) (err error) { ps, err = decisions.FlowPermits(tx, x); return })
	revoked := slices.ContainsFunc(ps, func(p decisions.PermitRow) bool { return p.State == decisions.PermitRevoked })
	if !revoked {
		t.Fatalf("the grant under px's card was not revoked: %+v", ps)
	}
}

// events are the events of type on object.
func (e *env) events(tx *store.Tx, typ, object string) []domain.Event {
	e.t.Helper()
	es, err := eventlog.Query(tx, eventlog.Filter{Type: typ, Object: object}, 0, 1000)
	if err != nil {
		e.t.Fatal(err)
	}
	out := make([]domain.Event, len(es))
	for i, x := range es {
		out[i] = x.Event
	}
	return out
}

// A role is chosen with the runner its step's turn runs with, the runner StartTurn checks (§7.3): a step that runs its
// task role in main_session passes over the executor on another host, and a step that runs its main_session role as a
// task may go to one. With the role's default runner the first would pick px.a, whose start StartTurn then refuses,
// and the second would leave px.a out.
func TestRoleChoiceFollowsTheStepRunner(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.a")
	e.must(ownerID, "project.automation", map[string]any{"id": proj, "role_executor": map[string]any{"worker": []string{"px.a", "px.here"}, "lead": []string{"px.here", "px.a"}}})
	e.busy("px.here", 1)
	x := e.projectItem(proj, "x")
	g := &packs.Playbook{ID: "g", Roles: map[string]packs.Role{"worker": {DefaultRunner: "task"}, "lead": {DefaultRunner: "main_session"}},
		Steps: []packs.Step{
			{ID: "local", Role: "worker", Runner: "main_session", Brief: "b", On: map[string]string{"advance": "far"}},
			{ID: "far", Role: "lead", Runner: "task", Brief: "b"},
		}}
	for _, c := range []struct{ step, runner, want string }{{"local", "main_session", "px.here"}, {"far", "task", "px.a"}} {
		sp := Spec{V: 1, Driver: DriverPlaybook, Playbook: "g", Pack: "p@1", Graph: g, Budget: Budget{MaxTurns: 20}, State: State{Step: c.step, Gen: 1, Seq: 1}}
		e.update(func(tx *store.Tx) error {
			_, pol, err := policy.Current(tx)
			if err != nil {
				return err
			}
			it, err := items.Get(tx, x)
			if err != nil {
				return err
			}
			f, err := e.f.facts(tx, it, sp, pol, 10)
			if err != nil {
				return err
			}
			out := Decide(Input{Flow: x, Now: e.now, Spec: sp, Phase: domain.PhaseOpen, Signals: []Signal{{Kind: SigScan}}, Facts: f})
			i := slices.IndexFunc(out.Actions, func(a Action) bool { return a.Kind == ActStartTurn })
			if i < 0 {
				t.Fatalf("step %s: no turn started: %+v", c.step, out.Actions)
			}
			tn := out.Actions[i].Turn
			if tn.Runner != c.runner || tn.Executor != c.want {
				t.Fatalf("step %s: turn %s on %s, want %s on %s", c.step, tn.Runner, tn.Executor, c.runner, c.want)
			}
			refused, err := e.f.o.Starter.TurnRefusal(tx, pol, tn.Executor, tn.Runner, sp.Launch.CwdMode, nil)
			if err != nil || refused != nil {
				t.Fatalf("step %s: StartTurn would refuse the chosen %s: %+v %v", c.step, tn.Executor, refused, err)
			}
			return nil
		})
	}
}

// A cross-host turn cannot read the flow item, so its brief carries the flow's subject keys and the subject's current
// version (Appendix C.7): a step brief such as pr-ack reads the PR from them.
func TestCrossHostTurnCarriesTheSubject(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.a")
	x := e.projectItem(proj, "x")
	e.must(ownerID, "flow.start", map[string]any{"item": x, "playbook": "change-delivery", "subjects": []string{"o/r#7", "chat:thread:t1"}})
	e.sync()
	res := l.settle(e)
	if joined := strings.Join(l.argv(t, res.Run.ID), "\n"); !strings.Contains(joined, "流程主体键：chat:thread:t1, o/r#7") {
		t.Fatalf("the cross-host prompt lacks the subject keys: %s", joined)
	}
	sp := e.spec(x)
	sp.State.Subject = "sha2"
	fi := e.item(x)
	e.update(func(tx *store.Tx) error {
		_, pol, err := policy.Current(tx)
		if err != nil {
			return err
		}
		b, _, err := e.f.brief(tx, fi, sp, Facts{}, pol, &Turn{No: 2, Gen: 1, Step: "implement", Role: "implementer", Executor: "px.a"}, nil, nil)
		if err != nil {
			return err
		}
		if !strings.Contains(b, "（当前版本 sha2）") {
			t.Fatalf("the brief lacks the subject's version: %s", b)
		}
		return nil
	})
}

// The flow item a cross-host turn reads carries a body of any flow cut at flowRunes, but a unit's body, which is the
// unit's task description, whole: a cut brief would leave the executor on another machine without part of its task.
func TestFlowMaterialCutsFlowBodyNotUnitBody(t *testing.T) {
	body := strings.Repeat("把结算拆成独立步骤。", 1000) + "TAIL-MARK" // 9000+ characters
	it := domain.Item{ID: "itm_x", Title: "t", Body: body}
	if m := flowMaterial(it, Spec{}, false); strings.Contains(m, "TAIL-MARK") || !strings.Contains(m, "已截断") || strings.Contains(m, "apa item show") {
		t.Errorf("a long flow body was not cut, or the cross-host notice points at apa:\n%.200s", m)
	}
	if m := flowMaterial(it, Spec{}, true); strings.Contains(m, "TAIL-MARK") || !strings.Contains(m, "apa item show itm_x") {
		t.Errorf("a local turn's cut notice does not point at the full text:\n%.200s", m)
	}
	if m := flowMaterial(it, Spec{Origin: OriginUnit}, false); !strings.Contains(m, body) || strings.Contains(m, "已截断") {
		t.Errorf("a unit body was cut (%d characters in the material)", len([]rune(m)))
	}
}

// Local executors declaring headless.report: stdout report turn results from stdout without a session or key;
// when they exit 0 with no valid result (or one refused by flow.report), settlement records fault no_result,
// which fails over in the pool or hands back flow_run_failed without starting a supplementary turn (§11.5).
func TestStdoutReportTurnSettlementAndNoResult(t *testing.T) {
	register := func(e *env, l *live, harness, execID, scriptBody string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), harness+".sh")
		if err := os.WriteFile(path, []byte(scriptBody), 0o700); err != nil {
			t.Fatal(err)
		}
		e.must(ownerID, "executor.register", map[string]any{
			"harness": harness,
			"headless": map[string]any{
				"command": []string{"sh", path, "{run_dir}", "--item={item_id}", "--repo={repo}", "--checkout={checkout}"},
				"report":  executors.ReportStdout,
				"access":  map[string]any{"read": []string{}},
			},
			"executors": []map[string]any{{"id": execID, "kind": "external-cli"}},
		})
		e.update(func(tx *store.Tx) error {
			_, err := policy.Update(tx, ownerID.Actor, "test", func(p *policy.Policy) error {
				p.AgentCards[harness] = policy.DefaultCard().With(policy.GroupDecide)
				return nil
			})
			return err
		})
	}
	setupProj := func(e *env, checkout string, pool ...string) string {
		e.t.Helper()
		proj := e.deliveryProject()
		e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": "https://git.example/o/r.git"})
		e.must(ownerID, "project.checkout.set", map[string]any{"id": proj, "remote": "https://git.example/o/r.git", "host": "h", "path": checkout})
		e.must(ownerID, "project.automation", map[string]any{"id": proj,
			"autonomy":      map[string]string{"merge_own": "owner", "deploy": "owner"},
			"role_executor": map[string]any{"implementer": pool, "reviewer": pool, "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops"}})
		return proj
	}

	t.Run("local stdout report succeeds", func(t *testing.T) {
		e, l := setupCrossHost(t)
		co := t.TempDir()
		proj := setupProj(e, co, "det.ok")
		register(e, l, "det-ok", "det.ok", `printf '%s\n' "$@" > "$1/argv"
printf '%s\n' '{"conclusion":"advance","summary":"checked","progress":{"progressed":true,"actions":["edit"]},"verification":"ci=pass","assumptions":["the base branch is green"],"rollback":"revert the merge commit","change":{"files":1,"additions":1,"deletions":0,"paths":["a.go"]}}'`)
		x := e.projectItem(proj, "x")
		e.startPlaybook(x, "change-delivery")
		t1 := e.current(x)
		res := l.settle(e)

		if res.Run.AgentSnapshot == nil || res.Run.AgentSnapshot.Report != executors.ReportStdout || res.Run.AgentSnapshot.Remote {
			t.Fatalf("snapshot = %+v", res.Run.AgentSnapshot)
		}
		argv := l.argv(t, res.Run.ID)
		if !slices.Contains(argv, "--item="+x) || !slices.Contains(argv, "--repo=https://git.example/o/r.git") || !slices.Contains(argv, "--checkout="+co) {
			t.Fatalf("local command placeholders not filled: %q", argv)
		}
		turn := e.item(t1.ID)
		_, r, _ := turnOf(turn)
		if turn.Phase != domain.PhaseDone || r == nil || r.Conclusion != ResAdvance {
			t.Fatalf("turn not reported: %s %+v", turn.Phase, r)
		}
		if st := e.spec(x).State; st.Step == "implement" {
			t.Fatalf("flow did not advance: %+v", st)
		}
	})

	t.Run("missing result records no_result and never starts supplementary turn", func(t *testing.T) {
		e, l := setupCrossHost(t)
		proj := setupProj(e, t.TempDir(), "det.mute")
		register(e, l, "det-mute", "det.mute", `echo "no json here"; exit 0`)
		x := e.projectItem(proj, "x")
		e.startPlaybook(x, "change-delivery")
		t1 := e.current(x)
		l.settle(e)

		var fin struct {
			State string        `json:"state"`
			Fault *domain.Fault `json:"fault"`
		}
		e.update(func(tx *store.Tx) error {
			ev := e.events(tx, domain.EvRunFinished, t1.ID)
			if len(ev) != 1 {
				t.Fatalf("run.finished count = %d", len(ev))
			}
			return json.Unmarshal(ev[0].Payload, &fin)
		})
		if fin.State != "failed" || fin.Fault == nil || fin.Fault.Code != domain.FaultNoResult {
			t.Fatalf("run.finished = %+v, want failed with fault no_result", fin)
		}
		it := e.item(x)
		if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskFlowRunFailed {
			t.Fatalf("flow should hand back flow_run_failed, not start supplement: phase=%s ask=%+v", it.Phase, it.Ask)
		}
		if e.spec(x).State.Turn != nil {
			t.Fatalf("unexpected supplementary turn started: %+v", e.spec(x).State.Turn)
		}
	})

	t.Run("refused result records no_result and fails over in pool without supplement", func(t *testing.T) {
		e, l := setupCrossHost(t)
		proj := setupProj(e, t.TempDir(), "det.bad", "det.good")
		register(e, l, "det-bad", "det.bad", `printf '%s\n' '{"conclusion":"not_a_conclusion","summary":"bad"}'`)
		register(e, l, "det-good", "det.good", `printf '%s\n' '{"conclusion":"advance","summary":"ok","progress":{"progressed":true,"actions":["edit"]},"verification":"ci=pass","assumptions":["the base branch is green"],"rollback":"revert the merge commit","change":{"files":1,"additions":1,"deletions":0,"paths":["a.go"]}}'`)
		x := e.projectItem(proj, "x")
		e.startPlaybook(x, "change-delivery")
		t1 := e.current(x)
		l.settle(e)

		var fin struct {
			Fault *domain.Fault `json:"fault"`
		}
		e.update(func(tx *store.Tx) error {
			ev := e.events(tx, domain.EvRunFinished, t1.ID)
			if len(ev) != 1 {
				t.Fatalf("run.finished count = %d", len(ev))
			}
			return json.Unmarshal(ev[0].Payload, &fin)
		})
		if fin.Fault == nil || fin.Fault.Code != domain.FaultNoResult {
			t.Fatalf("refused stdout result fault = %+v, want no_result", fin.Fault)
		}
		t2 := e.current(x)
		if t2.Executor != "det.good" || t2.Supplement || !slices.Equal(triedIDs(t2.Tried), []string{"det.bad"}) {
			t.Fatalf("expected pool failover (not supplement) to det.good, got %+v", t2)
		}
		l.settle(e)
		if st := e.spec(x).State; st.Step == "implement" {
			t.Fatalf("failover executor did not advance flow: %+v", st)
		}
	})
}

// A cross-host playbook turn whose step declares focus_materials delivers the full text of each material as a file
// under runDir/materials/<id>.md (never bloating argv and never telling the remote executor to call apa material show),
// while a local turn keeps bounded excerpts + apa material show. A large structured artifact (>64KB, past the kept
// stdout tail) returned on stdout is recovered from spooled stdout, committed to the ledger, and advances the flow.
func TestCrossHostFocusMaterialsAndLargeArtifactReport(t *testing.T) {
	e, l := setupCrossHost(t)
	if err := materials.RegisterWith(e.x, packMaterialSource{e.f.o.Packs}); err != nil {
		t.Fatal(err)
	}
	proj := e.deliveryProject()
	const repo = "https://git.example/o/ledger.git"
	e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": repo})
	e.must(ownerID, "project.checkout.set", map[string]any{"id": proj, "remote": repo, "host": "h", "path": t.TempDir()})

	// Large (>80KB) design_doc payload written to a file that the fake remote executor prints on stdout,
	// exercising spooled stdout recovery (>64KB tailLimit) through turnResult -> flow.report -> processArtifacts.
	largeDoc := "---\nproblem: \"large design\"\nnon_goals: []\nmodules: [core, engine]\ncontracts: [c1]\nregistries:\n  - id: r1\n    path: internal/reg.go\ncompat: []\n---\n" +
		strings.Repeat("excerpt from full design source line.\n", 2200) + "ARTIFACT-TAIL-MARK\n"
	reportJSON, err := json.Marshal(map[string]any{
		"conclusion": "advance",
		"summary":    "ingested full design source",
		"progress":   map[string]any{"progressed": true, "actions": []string{"read_file"}},
		"artifacts":  []map[string]any{{"kind": "design_doc", "content": largeDoc}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(reportPath, append(reportJSON, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(t.TempDir(), "intake.sh")
	script := `printf '%s\n' "$@" > "$2/argv"
echo "remote log line"
cat "` + reportPath + `"
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	e.must(ownerID, "executor.register", map[string]any{
		"harness": "px",
		"headless": map[string]any{
			"command":     []string{"sh", scriptPath, "{prompt}", "{run_dir}"},
			"session":     map[string]any{"extract": "$.session_id"},
			"access":      map[string]any{"read": []string{}},
			"remote_args": []string{"--schema", "{report_schema}", "--item={item_id}", "--repo={repo}"},
		},
		"executors": []map[string]any{
			{"id": "px.far", "kind": "remote-agent", "host": "a"},
			{"id": "px.here", "kind": "external-cli"},
		},
	})
	e.must(ownerID, "project.automation", map[string]any{
		"id": proj,
		"role_executor": map[string]any{
			"planner":       "px.far",
			"plan_reviewer": "px.here",
			"acceptor":      "px.here",
			"integrator":    "px.here",
			"implementer":   "px.here",
			"verifier":      "px.here",
			"reviewer":      "px.here",
		},
	})

	// 210KB+ design_source material linked as basis.
	bigSource := "SOURCE-HEAD\n" + strings.Repeat("架构细则与边界约定正文内容。", 5500) + "\nSOURCE-TAIL\n"
	var mat struct{ Material string }
	_ = json.Unmarshal(e.must(ownerID, "material.commit", map[string]any{
		"project": proj, "kind": "design_source", "title": "Large Design v3.4",
		"content": bigSource, "reason": "seed large design source",
	}), &mat)

	x := e.projectItem(proj, "feiji-intake")
	e.must(ownerID, "item.relate", map[string]any{"from": x, "to": mat.Material, "type": domain.RelBasis})
	e.startPlaybook(x, "doc-plan")
	res := l.settle(e)

	// 1. Cross-host run received full material file on disk and clean path in prompt (no apa material show, no full text in argv).
	matFile := filepath.Join(l.runs, res.Run.ID, remoteMaterialsDir, mat.Material+".md")
	gotMat, err := os.ReadFile(matFile)
	if err != nil {
		t.Fatalf("remote focus material file missing: %v", err)
	}
	if string(gotMat) != bigSource {
		t.Fatalf("remote focus material length = %d, want %d", len(gotMat), len(bigSource))
	}
	prompt, err := os.ReadFile(filepath.Join(l.runs, res.Run.ID, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	ps := string(prompt)
	if !strings.Contains(ps, matFile) {
		t.Fatalf("cross-host prompt missing material file path %q", matFile)
	}
	if strings.Contains(ps, "参考材料（只放摘录") || strings.Contains(ps, "Focus materials (excerpts only") {
		t.Fatalf("cross-host prompt must not carry local excerpt header")
	}
	if strings.Contains(ps, "SOURCE-TAIL") {
		t.Fatalf("cross-host prompt must not inline 210KB source into argv")
	}
	if len(ps) > 32<<10 {
		t.Fatalf("cross-host prompt unexpectedly large: %d bytes", len(ps))
	}

	// 2. Large (>80KB) design_doc returned via spooled stdout was committed and advanced the flow to acceptance.
	if st := e.spec(x).State; st.Step != "acceptance" {
		t.Fatalf("flow step = %q, want acceptance (gates=%v)", st.Step, st.Gates)
	}
	var savedDoc string
	e.update(func(tx *store.Tx) error {
		m, err := outputMaterialOf(tx, x, "design_doc")
		if err != nil || m == nil {
			t.Fatalf("output design_doc missing: %v %v", m, err)
		}
		v, err := materials.GetRevision(tx, m.CurrentRev)
		if err != nil {
			return err
		}
		savedDoc = v.Content
		return nil
	})
	if savedDoc != largeDoc {
		t.Fatalf("committed design_doc length = %d, want %d", len(savedDoc), len(largeDoc))
	}

	// 3. Local turn keeps excerpt + apa material show and does not write runDir/materials.
	e.must(ownerID, "project.automation", map[string]any{
		"id": proj,
		"role_executor": map[string]any{
			"planner":       "px.here",
			"plan_reviewer": "px.here",
			"acceptor":      "px.here",
			"integrator":    "px.here",
			"implementer":   "px.here",
			"verifier":      "px.here",
			"reviewer":      "px.here",
		},
	})
	xLocal := e.projectItem(proj, "feiji-local")
	e.must(ownerID, "item.relate", map[string]any{"from": xLocal, "to": mat.Material, "type": domain.RelBasis})
	e.startPlaybook(xLocal, "doc-plan")
	resLocal := l.settle(e)
	if _, err := os.Stat(filepath.Join(l.runs, resLocal.Run.ID, remoteMaterialsDir)); !os.IsNotExist(err) {
		t.Fatalf("local turn should not write %s dir: %v", remoteMaterialsDir, err)
	}
	localPrompt, err := os.ReadFile(filepath.Join(l.runs, resLocal.Run.ID, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(localPrompt), "apa material show <id> --full") || !strings.Contains(string(localPrompt), "SOURCE-HEAD") || strings.Contains(string(localPrompt), "SOURCE-TAIL") {
		t.Fatalf("local turn should keep bounded excerpt + apa material show")
	}
}

// Cross-host turns with an unmaterialized plan draft (e.g. plan_review over a large 40-unit plan) receive the full
// plan JSON under runDir/materials/plan-draft.json and its path in prompt.md, even when the inline brief summary is
// truncated past draftBudget.
func TestCrossHostPlanDraftCompanionFile(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.bad")

	// Build a 40-unit draft exceeding draftBudget (20,000 runes) so the inline brief truncates trailing units.
	units := make([]PlanUnit, 40)
	for i := range units {
		units[i] = PlanUnit{
			ID:       fmt.Sprintf("wp%02d-unit", i),
			Title:    fmt.Sprintf("Work package %02d", i),
			Brief:    fmt.Sprintf("MARKER-%02d ", i) + strings.Repeat("detail ", 120),
			Scope:    []string{fmt.Sprintf("internal/wp%02d", i)},
			Outputs:  []string{fmt.Sprintf("out_%02d", i)},
			Contract: json.RawMessage(`{"objective":"deliver unit"}`),
		}
	}
	put, _, err := e.f.putBlob(Plan{Units: units})
	if err != nil {
		t.Fatal(err)
	}

	// Settle turn 1 with a kernel refusal (upstream without anchors) so turn 1's supplementary turn renders both the
	// refusal reason AND the cross-host plan-draft companion file.
	x := e.projectItem(proj, "refusal-and-draft")
	e.startPlaybook(x, "change-delivery")
	e.update(func(tx *store.Tx) error {
		it, err := items.Get(tx, x)
		if err != nil {
			return err
		}
		sp, _ := specOf(it)
		sp.State.Plan = &PlanState{Draft: &PlanDraft{
			Blob:  put.Ref,
			Units: len(units),
			Turn:  "itm_prev",
			Step:  "decompose",
		}}
		_, _, _, err = items.Revise(tx, x, "attach draft", e.now, func(it *domain.Item) error {
			var err error
			it.Spec, err = withSpec(it.Spec, "flow", sp)
			return err
		})
		return err
	})
	l.settle(e) // turn 1 refused by flow.report -> starts supplementary turn 2

	t2 := e.current(x)
	if !t2.Supplement || !strings.Contains(t2.SupplementReason, "an upstream defect names the unit") {
		t.Fatalf("expected supplement turn with refusal reason, got %+v", t2)
	}
	res2 := l.settle(e)
	runDir := filepath.Join(l.runs, res2.Run.ID)
	promptBytes, err := os.ReadFile(filepath.Join(runDir, "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(promptBytes)
	draftPath := filepath.Join(runDir, planDraftFileRel())
	if !strings.Contains(prompt, "an upstream defect names the unit") {
		t.Fatalf("supplementary prompt missing kernel refusal reason")
	}
	if !strings.Contains(prompt, draftPath) {
		t.Fatalf("cross-host prompt missing plan-draft.json path %s", draftPath)
	}
	// Verify the inline brief was truncated while the companion file contains all 40 units intact.
	if strings.Contains(prompt, "wp39-unit") {
		t.Fatalf("expected inline brief to truncate trailing unit wp39-unit")
	}
	rawDraft, err := os.ReadFile(draftPath)
	if err != nil {
		t.Fatalf("read companion plan-draft.json: %v", err)
	}
	var gotPlan Plan
	if err := json.Unmarshal(rawDraft, &gotPlan); err != nil {
		t.Fatalf("unmarshal companion plan-draft.json: %v", err)
	}
	if len(gotPlan.Units) != 40 || gotPlan.Units[39].ID != "wp39-unit" || !strings.Contains(gotPlan.Units[39].Brief, "MARKER-39") {
		t.Fatalf("companion plan-draft.json incomplete: count=%d last=%+v", len(gotPlan.Units), gotPlan.Units[len(gotPlan.Units)-1])
	}
}
