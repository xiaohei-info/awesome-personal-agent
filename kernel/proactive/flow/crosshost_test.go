package flow

import (
	"context"
	"encoding/json"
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
esac
echo "some log line"
printf '%s\n' '{"conclusion":"advance","summary":"implemented on another host","progress":{"progressed":true,"actions":["edit"]},"verification":"go test ./... ok","change":{"files":1,"additions":3,"deletions":1,"paths":["README.md"]}}'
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
			CheckAgent: executors.CheckRun, CheckStarted: executors.CheckStarted,
			OnResult:  func(r proc.Result) { svc.Settle(bg, r); l.done <- r },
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
		"executors": []map[string]any{far("px.a", "ok", "a"), far("px.b", "ok", "b"), far("px.down", "down", "c"), far("px.mute", "mute", "d"),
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
		"role_executor": map[string]any{"implementer": pool, "reviewer": "rev", "planner": "planner", "acceptor": "planner", "verifier": "rev", "deployer": "ops"}})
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
	if schema, err := os.ReadFile(filepath.Join(l.runs, res.Run.ID, executors.ReportSchemaFile)); err != nil || string(schema) != string(ResultSchema) {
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
		if t2.Executor != "px.b" || t2.Retries != 1 || !slices.Equal(t2.Tried, []string{"px.down"}) {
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
		if t2 := e.current(x); !t2.Supplement || t2.ID == t1.ID {
			t.Fatalf("no supplementary turn: %+v", t2)
		}
	})
}

// The executors of a pool on other hosts pass the same start check as on the APA host (§7.3, §14.7): one the project
// does not allow, or (under cwd_mode project_checkout) one for which the project has no repository, is passed over
// before any turn is made; a coordinator turn does not cross hosts.
func TestCrossHostTurnStartCheck(t *testing.T) {
	e, l := setupCrossHost(t)
	proj, _ := e.crossHostProject(l, "px.a", "px.b")
	e.must(ownerID, "project.allowed_executors.set", map[string]any{"id": proj, "executors": []string{"px.b", "rev", "planner", "ops", "impl", "main"}})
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
