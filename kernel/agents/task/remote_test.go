package task

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/inject"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/goal"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// remote registers a confirmed declaration whose only executor <name>.far is on another machine. Its run records the
// prompt, the arguments after the run directory and its working directory, then prints report as its last stdout line.
func (e *env) remote(name, report string) string {
	e.t.Helper()
	path := filepath.Join(e.dir, name+".sh")
	script := `d="$2"; printf '%s' "$1" > "$d/prompt.seen"; shift 2; printf '%s\n' "$@" > "$d/args"; pwd -P > "$d/args.pwd"
echo 'some progress output'
cat <<'APA_REPORT'
` + report + `
APA_REPORT
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		e.t.Fatal(err)
	}
	e.must(owner, "executor.register", map[string]any{"harness": name, "headless": map[string]any{
		"command": []string{"sh", path, "{prompt}", "{run_dir}"}, "session": map[string]any{"assign": []string{"--session", "{session_id}"}}, "access": map[string][]string{"read": {}},
		"remote_args": []string{"--schema", "{report_schema}"}},
		"executors": []map[string]any{{"id": name + ".far", "kind": "remote-agent", "host": "far"}}})
	return name + ".far"
}

// A schedule's task run may go to an executor on another machine (§13.6): it is ready, the start prompt carries the
// wrapper, the template, the owner's instruction and the material, the report structure goes through remote_args, and
// the kernel writes the reported spec and summary back and closes the item; the digest counts only then.
func TestRemoteScheduleRunReportsThroughTheKernel(t *testing.T) {
	e := setup(t)
	far := e.remote("hr", `{"outcome":"done","summary":"Quiet day.\nNothing urgent.","spec":{"period":"2026-03-01 08:30","sections":[{"title":"Today","body":"- nothing urgent"}]}}`)
	if err := e.st.View(bg, func(tx *store.Tx) error {
		tg, err := ReadyFor(tx, "", far, "this-host")
		if err == nil && (tg.Reason != "" || !tg.Remote) {
			t.Fatalf("a remote executor is ready for schedules: %+v", tg)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tk := e.task(far, "write-brief")
	tk.Instruction, tk.Digest = "OWNER-INSTRUCTION", []string{"evt_1"}
	tk.Files = []RawFile{{Name: "raw-1.txt", Text: "RAW-BODY"}}
	out, err := e.svc.Launch(bg, tk)
	if err != nil || out.Run == "" {
		t.Fatalf("launch: %+v %v", out, err)
	}
	res := e.waitResult()
	runDir := filepath.Join(e.runs, out.Run)

	prompt := read(t, filepath.Join(runDir, "prompt.seen"))
	for _, want := range []string{"定时任务的事项 " + out.Item, "写一份简报，写回事项 " + out.Item, "OWNER-INSTRUCTION", injection, "RAW-BODY", inject.Wrap(inject.TagChildItem, "定时任务资料").Open} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("the remote prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, filepath.Join(runDir, "materials.json")) || strings.Contains(prompt, "instruction.txt") {
		t.Fatalf("a remote run cannot read files on the APA host: %s", prompt)
	}
	schema := filepath.Join(runDir, executors.ReportSchemaFile)
	if args := read(t, filepath.Join(runDir, "args")); !strings.HasPrefix(args, "--schema\n"+schema+"\n") || read(t, schema) != string(remoteSchema) {
		t.Fatalf("remote args and report structure: %q", args)
	}
	if pwd, _ := filepath.EvalSymlinks(runDir); strings.TrimSpace(read(t, filepath.Join(runDir, "args.pwd"))) != pwd {
		t.Fatal("a remote run is started in its run directory")
	}

	it := e.item(out.Item)
	if res.Run.State != domain.RunSucceeded || it.Phase != domain.PhaseDone || it.Summary != "Quiet day. Nothing urgent." {
		t.Fatalf("the kernel writes the report back: %s %q", it.Phase, it.Summary)
	}
	var spec struct {
		Period   string `json:"period"`
		Sections []struct{ Body string }
	}
	if json.Unmarshal(it.Spec, &spec) != nil || spec.Period != "2026-03-01 08:30" || len(spec.Sections) != 1 {
		t.Fatalf("spec: %s", it.Spec)
	}
	var digested int64
	qerr := e.st.View(bg, func(tx *store.Tx) error {
		r, err := tx.Query(`SELECT COUNT(*) FROM summaries_digested WHERE event = 'evt_1'`)
		if err == nil && r.Next() {
			err = r.Scan(&digested)
		}
		r.Close()
		return err
	})
	if qerr != nil || digested != 1 {
		t.Fatalf("a valid remote brief marks its digest: %d %v", digested, qerr)
	}
}

// A round of a goal run on another machine folds into the goal like a local one: the kernel writes the round's
// result, closes it, and the goal's state follows (§7.3).
func TestRemoteGoalRoundFoldsIntoGoal(t *testing.T) {
	e := setup(t)
	if err := goal.Register(e.x, func(_ command.Commit, err error) { e.errs <- err }); err != nil {
		t.Fatal(err)
	}
	far := e.remote("hr", `{"outcome":"done","summary":"stars up","spec":{"status":"120 stars\nup 20","progressed":true}}`)
	e.setDailyExecutor(far)
	round, ins := e.goalRound()
	if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(round, ins)); err != nil {
		t.Fatal(err)
	}
	res := e.waitResult()
	if p := read(t, filepath.Join(e.runs, res.Run.ID, "prompt.seen")); !strings.Contains(p, "GOAL-BACKGROUND") {
		t.Fatalf("the remote prompt carries the goal: %s", p)
	}
	if it := e.item(round); it.Phase != domain.PhaseDone {
		t.Fatalf("round %s", it.Phase)
	}
	var parent string
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { parent, _, err = items.ParentOf(tx, round); return })
	g := e.item(parent)
	var spec struct {
		State struct{ Status, Round string } `json:"state"`
	}
	if json.Unmarshal(g.Spec, &spec) != nil || spec.State.Round != round || g.Summary != "120 stars" {
		t.Fatalf("goal state: %s %q", g.Spec, g.Summary)
	}
}

// A remote run whose report does not count hands the item to the owner with the reason, as a local run does;
// a question it reports is the owner's question.
func TestRemoteReportThatDoesNotCount(t *testing.T) {
	for _, c := range []struct{ name, report, want string }{
		{"none", `all done, trust me`, "没有按回报结构返回结果"},
		{"blocked", `{"outcome":"blocked","summary":"no access to the mailbox"}`, "no access to the mailbox"},
		{"incomplete", `{"outcome":"done","summary":"wrote it","spec":{"period":"2026-03-01 08:30"}}`, "spec.sections[].body"},
		{"one option", `{"outcome":"done","summary":"?","ask":{"question":"Pay?","options":["yes"]}}`, "回报被内核拒绝"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			out, err := e.svc.Launch(bg, e.task(e.remote("hr", c.report), "write-brief"))
			if err != nil {
				t.Fatal(err)
			}
			e.waitResult()
			it := e.item(out.Item)
			if it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Code != domain.AskTaskIncomplete || !strings.Contains(it.Ask.Params["detail"], c.want) {
				t.Fatalf("%s %+v", it.Phase, it.Ask)
			}
		})
	}
	e := setup(t)
	out, err := e.svc.Launch(bg, e.task(e.remote("hr", `{"outcome":"done","summary":"need a call","ask":{"question":"Which week?","options":["this","next"]}}`), "write-brief"))
	if err != nil {
		t.Fatal(err)
	}
	e.waitResult()
	if it := e.item(out.Item); it.Phase != domain.PhaseNeedsInput || it.Ask == nil || it.Ask.Question != "Which week?" || len(it.Ask.Options) != 2 {
		t.Fatalf("the run's own question: %s %+v", it.Phase, it.Ask)
	}
}

// A template whose result is a material revision cannot be handed back across hosts: it does not start.
func TestRemoteRunOfMaterialTemplateDoesNotStart(t *testing.T) {
	e := setup(t)
	_, err := e.svc.Launch(bg, e.task(e.remote("hr", `{}`), "material"))
	var ns *domain.NotStarted
	if !errors.As(err, &ns) || ns.Code != domain.NoticeTaskRefused || !strings.Contains(ns.Detail, "材料修订") || len(e.runList()) != 0 {
		t.Fatalf("%v", err)
	}
}

// The material of a cross-host run is shared out by section (§13.6): a huge activity section cannot crowd out the digest,
// and a cut part is marked where it stands. A brief that did not get its digest section whole still counts, but its digest
// is not marked digested; run.finished names what was cut, and the next brief lists the digest again.
func TestRemoteMaterialOverBudgetHoldsTheDigest(t *testing.T) {
	report := `{"outcome":"done","summary":"brief","spec":{"period":"2026-03-01 08:30","sections":[{"title":"Today","body":"- x"}]}}`
	for _, c := range []struct {
		name         string
		digest       int
		marked       int64
		cut          string
		digestInFull bool
	}{
		{"activity is cut, the digest is whole", 2 << 10, 1, "activity", true},
		{"the digest itself is cut", 200 << 10, 0, "activity,digest", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			tk := e.task(e.remote("hr", report), "write-brief")
			digest := `{"digest":"` + strings.Repeat("d", c.digest) + `DIGEST-END"}`
			tk.Materials = []Material{{Name: "activity", Body: strings.Repeat("a", 400<<10)}, {Name: digestMaterial, Body: digest}}
			tk.Digest = []string{"evt_1"}
			out, err := e.svc.Launch(bg, tk)
			if err != nil {
				t.Fatal(err)
			}
			res := e.waitResult()
			prompt := read(t, filepath.Join(e.runs, res.Run.ID, "prompt.seen"))
			if len(prompt) > remoteBudget+16<<10 || !strings.Contains(prompt, "资料段 activity（已截断") || strings.Contains(prompt, digest) != c.digestInFull {
				t.Fatalf("prompt of %d bytes: activity cut and marked, digest whole=%v", len(prompt), c.digestInFull)
			}
			if it := e.item(out.Item); it.Phase != domain.PhaseDone {
				t.Fatalf("the brief itself counts: %s", it.Phase)
			}
			var marked int64
			_ = e.st.View(bg, func(tx *store.Tx) error {
				r, err := tx.Query(`SELECT COUNT(*) FROM summaries_digested WHERE event = 'evt_1'`)
				if err == nil && r.Next() {
					err = r.Scan(&marked)
				}
				r.Close()
				return err
			})
			var p struct {
				Cut []string `json:"material_cut"`
			}
			evs := e.agentEvents(out.Item)
			if len(evs) == 0 || json.Unmarshal(evs[len(evs)-1].Payload, &p) != nil || strings.Join(p.Cut, ",") != c.cut || marked != c.marked {
				t.Fatalf("digest marked %d (want %d), material_cut %v (want %s)", marked, c.marked, p.Cut, c.cut)
			}
		})
	}
}

// A goal round on another machine that returned a report missing a declared field goes to the owner as is: running it
// again would not fill the field. Only a run that returned no report is retried like one that wrote nothing back.
func TestRemoteGoalRoundRetriesOnlyAMissingReport(t *testing.T) {
	for _, c := range []struct {
		name, report string
		retried      bool
	}{
		{"incomplete report", `{"outcome":"done","summary":"looked","spec":{"progressed":true}}`, false},
		{"no report", `nothing structured here`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			if err := goal.Register(e.x, func(_ command.Commit, err error) { e.errs <- err }); err != nil {
				t.Fatal(err)
			}
			e.setDailyExecutor(e.remote("hr", c.report))
			round, ins := e.goalRound()
			if err := e.svc.CallAgent(AgentOptions{})(bg, e.goalCall(round, ins)); err != nil {
				t.Fatal(err)
			}
			e.waitResult()
			fired := 0
			for _, ev := range e.eventsOfType(instances.EvFired) {
				if ev.Object == ins {
					fired++
				}
			}
			it := e.item(round)
			if c.retried && (it.Phase != domain.PhaseDropped || fired != 1) || !c.retried && (it.Phase != domain.PhaseNeedsInput || fired != 0) {
				t.Fatalf("round %s, schedule fired %d times", it.Phase, fired)
			}
		})
	}
}

// A routine that asks for the result as a material too cannot be handed back across hosts either: it does not start,
// instead of delivering only half and reporting done.
func TestRemoteRoutineWithMaterialOutputDoesNotStart(t *testing.T) {
	e := setup(t)
	e.setDailyExecutor(e.remote("hr", `{}`))
	c := e.call("full", e.openItem())
	c.Instance.Params = json.RawMessage(`{"schedule":"24h","output":"item_and_material"}`)
	ns := notStarted(t, e.svc.CallAgent(AgentOptions{})(bg, c), domain.NoticeTaskRefused)
	if !strings.Contains(ns.Detail, "另存为一条材料") || len(e.runList()) != 0 {
		t.Fatalf("%+v", ns)
	}
}

// A schedule's task run goes only to an executor the project allows: a cross-host one carries the project's guideline and
// material to another machine (§6.14 item 5).
func TestTaskRunOutsideProjectAllowedExecutorsDoesNotStart(t *testing.T) {
	e := setup(t)
	far := e.remote("hr", `{}`)
	var p struct{ ID string }
	_ = json.Unmarshal(e.must(owner, "project.create", map[string]any{"name": "P"}).Value, &p)
	e.must(owner, "project.allowed_executors.set", map[string]any{"id": p.ID, "executors": []string{"someone-else"}})
	tk := e.task(far, "write-brief")
	tk.Project = p.ID
	out, err := e.svc.Launch(bg, tk)
	if ns := notStarted(t, err, domain.NoticeTaskRefused); !strings.Contains(ns.Detail, "项目允许的执行者") || out.Item != "" || len(e.runList()) != 0 {
		t.Fatalf("%+v %+v", ns, out)
	}
}

// The report is looked for in the spooled full output only up to maxSpooledReport, so a runaway output cannot exhaust
// memory; over it the run says why there is no report.
func TestRemoteReportIsNotSearchedInAHugeSpool(t *testing.T) {
	res := proc.Result{Run: domain.Run{ID: "run_x"}, Stdout: []byte("tail without a report"), StdoutDropped: 1, StdoutTotal: maxSpooledReport + 1, StdoutFiles: []string{"stdout-001.txt"}}
	if _, failure := reportOf(res, t.TempDir()); !strings.Contains(failure, "MiB") {
		t.Fatalf("failure: %q", failure)
	}
}
