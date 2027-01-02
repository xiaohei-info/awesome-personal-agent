package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// turnStartOf is the latest turn start of flow item, with its turn-input.json decoded.
func (e *env) turnStartOf(item string) (background.TurnStart, map[string]json.RawMessage) {
	e.t.Helper()
	for _, s := range slices.Backward(e.sp.starts) {
		if s.Flow == item {
			var m map[string]json.RawMessage
			if err := json.Unmarshal(s.TurnInput, &m); err != nil {
				e.t.Fatalf("turn input of %s: %v (%s)", item, err, s.TurnInput)
			}
			return s, m
		}
	}
	e.t.Fatalf("no turn started for %s", item)
	return background.TurnStart{}, nil
}

// The flow engine hands every turn turn-input.json v1 (§4.3 of the flow delivery design): a unit turn works in its unit's
// repository (TurnStart.Repo) and gets the unit without its contract and only that repository; the flow's own turns work
// in the project's first repository and list the repositories of the units still alive, each once; results carry the
// latest result of each step of the generation, verbatim but for the evidence bound.
func TestTurnInput(t *testing.T) {
	e, proj := deliveryEnv(t)
	const repoA, repoB, repoC = "https://git.example/o/alpha.git", "https://git.example/o/beta.git", "https://git.example/o/gamma.git"
	for _, r := range []string{repoA, repoB, repoC} {
		e.must(ownerID, "project.repo.add", map[string]any{"id": proj, "remote": r})
	}
	y := e.projectItem(proj, "orders v2")
	e.startPlaybook(y, "plan-units")
	integration := IntegrationBranch(y)

	start, in := e.turnStartOf(y)
	if start.Repo != "" || string(in["v"]) != "1" || string(in["flow"]) != `"`+y+`"` || string(in["item"]) != `"`+y+`"` ||
		string(in["step"]) != `"plan"` || string(in["role"]) != `"planner"` || string(in["integration"]) != `"`+integration+`"` ||
		string(in["repos"]) != `[]` || string(in["results"]) != `{}` || in["unit"] != nil {
		t.Fatalf("planning turn: repo %q input %s", start.Repo, start.TurnInput)
	}
	e.play(y, "plan", Result{Conclusion: ResAdvance, Plan: plan([]PlanUnit{
		{ID: "u1", Title: "schema", Repo: repoB, Outputs: []string{"orders.schema"}, Scope: []string{"db.orders"}, Contract: json.RawMessage(`{"objective":"orders table","source_of_truth":[],"non_goals":[],"verification_notes":"v"}`)},
		{ID: "u2", Title: "api", Repo: repoA},
		{ID: "u3", Title: "ui", Repo: repoC},
		{ID: "u4", Title: "docs", Repo: repoB},
	})})
	item := func(id string) string { return e.unit(y, id).Item }
	u1, u2, u3 := item("u1"), item("u2"), item("u3")

	start, in = e.turnStartOf(u1)
	if start.Repo != repoB || string(in["flow"]) != `"`+y+`"` || string(in["item"]) != `"`+u1+`"` || string(in["turn"]) != `"`+start.Turn+`"` ||
		string(in["step"]) != `"implement"` || string(in["integration"]) != `"`+integration+`"` || string(in["repos"]) != `["`+repoB+`"]` {
		t.Fatalf("unit turn: repo %q input %s", start.Repo, start.TurnInput)
	}
	if got := string(in["unit"]); got != `{"id":"u1","repo":"`+repoB+`","outputs":["orders.schema"],"scope":["db.orders"]}` {
		t.Fatalf("unit %s", got)
	}

	evidence := make([]string, 12)
	for i := range evidence {
		evidence[i] = fmt.Sprintf("log:%d", i)
	}
	e.play(u1, "implement", Result{Conclusion: ResAdvance, Change: smallChange, Evidence: []string{"pr:1"}})
	e.play(u1, "verify", Result{Conclusion: ResAdvance, Verification: "ci:test=pass@abc1234", Evidence: evidence})
	_, in = e.turnStartOf(u1)
	var results map[string]TurnInputResult
	if err := json.Unmarshal(in["results"], &results); err != nil {
		t.Fatal(err)
	}
	if v := results["verify"]; len(results) != 2 || results["implement"].Conclusion != ResAdvance || !slices.Equal(results["implement"].Evidence, []string{"pr:1"}) ||
		v.Verification != "ci:test=pass@abc1234" || !slices.Equal(v.Evidence, evidence[:10]) {
		t.Fatalf("review turn results %s", in["results"])
	}

	// u3 is ended: its repository leaves the flow's list; u4 shares u1's.
	e.must(ownerID, "flow.stop", map[string]any{"id": u3})
	e.sync()
	u4 := item("u4")
	for _, u := range []string{u1, u2, u4} {
		for _, step := range []string{"implement", "verify", "review", "integrate"} {
			if e.current(u).Step != step { // u1 is past implement and verify already
				continue
			}
			e.play(u, step, Result{Conclusion: ResAdvance, Change: smallChange, Verification: "ok"})
		}
	}
	start, in = e.turnStartOf(y)
	if start.Repo != "" || string(in["step"]) != `"accept"` || string(in["repos"]) != `["`+repoB+`","`+repoA+`"]` || in["unit"] != nil {
		t.Fatalf("acceptance turn: repo %q input %s", start.Repo, start.TurnInput)
	}
	if !strings.Contains(string(in["results"]), `"plan"`) {
		t.Fatalf("acceptance turn results %s", in["results"])
	}
}

// results keep the latest result of each step of the generation, for the 16 steps reported most recently.
func TestLatestResults(t *testing.T) {
	var turns []domain.Item
	add := func(no, gen int, step string, r Result) {
		spec, err := withSpec(nil, "turn", TurnSpec{No: no, Gen: gen, Step: step})
		if err == nil {
			spec, err = withSpec(spec, "result", r)
		}
		if err != nil {
			t.Fatal(err)
		}
		turns = append(turns, domain.Item{Kind: domain.KindFlowTurn, Spec: spec})
	}
	for i := 1; i <= 17; i++ {
		add(i, 2, fmt.Sprintf("s%02d", i), Result{Conclusion: ResAdvance})
	}
	add(18, 2, "s05", Result{Conclusion: ResAgain, ReviewedCommit: "abc1234"})
	add(19, 1, "s06", Result{Conclusion: ResAgain}) // an older generation
	got := latestResults(turns, 2, "")
	if len(got) != 16 || got["s01"].Conclusion != "" || got["s02"].Conclusion != ResAdvance {
		t.Fatalf("steps %v", got)
	}
	if got["s05"].Conclusion != ResAgain || got["s05"].ReviewedCommit != "abc1234" || got["s06"].Conclusion != ResAdvance {
		t.Fatalf("latest per step: s05 %+v s06 %+v", got["s05"], got["s06"])
	}
}
