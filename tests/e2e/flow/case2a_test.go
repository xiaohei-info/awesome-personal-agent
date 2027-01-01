//go:build e2e

package flow

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

// playScript is the headless executor of Case 2A: each run takes its turn id from the prompt, reads the turn's step
// with apa item show, and reports the next scripted result of that step (results/<step>-<n>.json, consumed in order)
// with its Agent's own key (APA_AGENT), as a real executor would with apa flow report.
const playScript = `#!/bin/sh
export APA_AGENT=acc-play
turn=$(printf '%%s' "$*" | grep -o 'itm_[0-9a-f]*' | head -1)
step=$(%[1]q item show "$turn" | grep -o '"step": *"[a-z_]*"' | head -1 | sed 's/.*"\([a-z_]*\)"$/\1/')
f=$(ls %[2]q/results/"$step"-*.json 2>/dev/null | sort | head -1)
[ -n "$f" ] || { echo "no scripted result for step $step" >&2; exit 3; }
%[1]q flow report "$turn" --file "$f" > /dev/null || exit 4
mv "$f" "$f.done"
echo '{"session_id":"play-1","outcome":"done"}'
`

// countEvents counts the events of a type on an object, read from the ledger.
func (f *fx) countEvents(typ, object string) int {
	f.t.Helper()
	out, err := exec.Command("sqlite3", "-readonly", filepath.Join(f.Home, "ledger.db"),
		fmt.Sprintf(`SELECT COUNT(*) FROM eventlog_event WHERE type = '%s' AND object = '%s'`, typ, object)).CombinedOutput()
	if err != nil {
		f.t.Fatalf("sqlite3: %v %s", err, out)
	}
	var n int
	fmt.Sscan(strings.TrimSpace(string(out)), &n)
	return n
}

type pbView struct {
	Phase string `json:"phase"`
	Flow  struct {
		Playbook string `json:"playbook"`
		Pack     string `json:"pack"`
		Budget   struct {
			MaxTurns    int `json:"max_turns"`
			MaxAgain    int `json:"max_again"`
			MaxIdle     int `json:"max_idle"`
			MaxParallel int `json:"max_parallel"`
		} `json:"budget"`
		Train *struct {
			Members []string `json:"members"`
			Reason  string   `json:"reason"`
		} `json:"train"`
		State struct {
			Step string `json:"step"`
			Wait *struct {
				Kind string `json:"kind"`
				Ref  string `json:"ref"`
			} `json:"wait"`
		} `json:"state"`
	} `json:"flow"`
	Ask *struct {
		Code   string            `json:"code"`
		Params map[string]string `json:"params"`
	} `json:"ask"`
	Turns []struct {
		Step       string `json:"step"`
		Executor   string `json:"executor"`
		Conclusion string `json:"conclusion"`
	} `json:"turns"`
	Guaranteed bool `json:"guaranteed"`
}

func (f *fx) pbFlow(id string) pbView {
	f.t.Helper()
	var v pbView
	if err := json.Unmarshal([]byte(f.webOK("GET", "/flows/"+id, "", 200)), &v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

// Case 2A (W29 design §10.4): a change delivered by the playbook change-delivery under the project's safety valve.
// Real binary and real headless runs: the project maps the roles to executors of one Agent whose card opens "Decide for
// me"; routine autonomy with merge_own and deploy kept by the project. From the start to green no question (the push
// is granted by the autonomy policy, core paths force a review, the review sends a blocker back to a fix); the merge
// and the deploy are the only two questions; the release train departs after the 30-minute quiet window and the
// release carries the member to the owner's acceptance.
func TestCase2AChangeDelivery(t *testing.T) {
	e := baseline.New(t)
	e.Init()
	e.Serve()
	e.IssueCredentials()
	e.CreateProjects()
	e.WireEndpoints()
	e.DeclareStubHarness()
	f := &fx{Env: e, t: t, w: t.TempDir()}
	var proj, x, r string
	results := filepath.Join(f.w, "results")

	f.step("setup: the executors, the project's roles and safety valve, routine autonomy", func() {
		script := filepath.Join(f.w, "play.sh")
		if err := os.WriteFile(script, []byte(fmt.Sprintf(playScript, e.Bin["apa"], f.w)), 0o755); err != nil {
			t.Fatal(err)
		}
		decl, _ := json.Marshal(map[string]any{"harness": "acc-play",
			"headless": map[string]any{"command": []string{script, "{prompt}"}, "session": map[string]any{"extract": "$.session_id"},
				"access": map[string]any{"read": []string{"--access=read"}, "edit": []string{"--access=edit"}, "full": []string{"--access=full"}}},
			"executors": []map[string]any{{"id": "acc-impl", "kind": "external-cli"}, {"id": "acc-rev", "kind": "external-cli"}, {"id": "acc-ops", "kind": "external-cli"}}})
		var out struct {
			Rev int `json:"rev"`
		}
		if err := json.Unmarshal([]byte(f.apa(e.DEL, string(decl), 0, "declare", "-")), &out); err != nil || out.Rev < 1 {
			t.Fatalf("declare acc-play: %v", err)
		}
		f.webOK("POST", "/settings/declarations/acc-play/"+fmt.Sprint(out.Rev)+"/confirm", "", 200)
		e.AgentKey("acc-play")
		e.SetTier("acc-play", "decide")
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(f.webOK("POST", "/projects", `{"name":"acc-ledger"}`, 201)), &p); err != nil {
			t.Fatal(err)
		}
		proj = p.ID
		e.Reauth()
		f.webOK("PUT", "/settings/autonomy", `{"preset":"routine","rows":{},"supplement":"","reason":"case 2a"}`, 200)
		f.webOK("PUT", "/settings/projects/"+proj+"/automation", `{"autonomy":{"merge_own":"owner","deploy":"owner"},`+
			`"role_executor":{"implementer":"acc-impl","reviewer":"acc-rev","deployer":"acc-ops","verifier":"acc-rev"},`+
			`"small_change":{"core_paths":["kernel/orders/**"]}}`, 200)
		if err := os.MkdirAll(results, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, body := range map[string]string{
			"implement-1": `{"conclusion":"advance","summary":"implemented the fix","progress":{"progressed":true,"actions":["edit","test"]},` +
				`"change":{"files":14,"additions":600,"deletions":20,"paths":["kernel/orders/place.go"]},"verification":"go test ./kernel/orders/... ok","assumptions":["the order table is unchanged"],"rollback":"revert the pull request commit","evidence":["pr:o/r#7"]}`,
			"review-1": `{"conclusion":"again","summary":"one blocker","progress":{"progressed":true},` +
				`"findings":[{"id":"F1","severity":"blocker","evidence":"kernel/orders/place.go:42 double charge","status":"open"},{"id":"F2","severity":"nit","status":"open"}]}`,
			"fix-1": `{"conclusion":"advance","summary":"fixed F1","progress":{"progressed":true},"change":{"files":1,"additions":4,"deletions":1,"paths":["kernel/orders/place.go"]}}`,
			"review-2": `{"conclusion":"advance","summary":"clean","progress":{"progressed":true},` +
				`"obligations":[{"id":"dimension:norms","status":"pass","locator":"file:kernel/orders/place.go:42"}]}`,
			"merge-1":   `{"conclusion":"advance","summary":"merged","progress":{"progressed":true},"evidence":["commit:abc"]}`,
			"deploy-1":  `{"conclusion":"advance","summary":"deployed","progress":{"progressed":true},"evidence":["commit:abc"]}`,
			"verify-1":  `{"conclusion":"advance","summary":"verified","progress":{"progressed":true},"verification":"version = main HEAD; health ok; smoke ok"}`,
			"publish-1": `{"conclusion":"advance","summary":"published","progress":{"progressed":true},"evidence":["commit:abc"]}`,
		} {
			if err := os.WriteFile(filepath.Join(results, name+".json"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	})

	f.step("1-5: from the start to green no question; the merge is the project's first question", func() {
		var it struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(f.webOK("POST", "/items", `{"kind":"task","title":"fix the double charge","phase":"open","project":"`+proj+`"}`, 201)), &it); err != nil {
			t.Fatal(err)
		}
		x = it.ID
		f.webOK("POST", "/flows", `{"item":"`+x+`","playbook":"change-delivery"}`, 201)
		v := f.pbFlow(x)
		if b := v.Flow.Budget; b.MaxTurns != 20 || b.MaxAgain != 3 || b.MaxIdle != 2 || b.MaxParallel != 3 || v.Flow.Pack != "flow@2.0.0" {
			t.Fatalf("budget %+v pack %s", b, v.Flow.Pack)
		}
		f.until("the merge question", func() bool { v = f.pbFlow(x); return v.Phase == "needs_input" })
		if v.Ask == nil || v.Ask.Code != "flow_decision" || f.countEvents("decision.requested", x) != 1 {
			t.Fatalf("merge question: %+v (questions %d)", v.Ask, f.countEvents("decision.requested", x))
		}
		var steps []string
		for _, tv := range v.Turns {
			steps = append(steps, tv.Step+"/"+tv.Executor+"/"+tv.Conclusion)
		}
		if got := strings.Join(steps, " "); got != "implement/acc-impl/advance review/acc-rev/again fix/acc-impl/advance review/acc-rev/advance" {
			t.Fatalf("turns before the merge: %s", got)
		}
	})

	f.step("6: the owner answers; the merge turn boards the release train", func() {
		f.webOK("POST", "/items/"+x+"/decide", `{"choice":"yes"}`, 200)
		f.until("the member at the station", func() bool {
			w := f.pbFlow(x).Flow.State.Wait
			return w != nil && w.Kind == "train" && w.Ref == ""
		})
		if v := f.pbFlow(x); !v.Guaranteed {
			t.Fatalf("no wake guarantee at the station: %+v", v)
		}
	})

	f.step("7: after the quiet window the release departs; the deploy is the second question; the release carries the member", func() {
		e.TCAdvance(31 * 60)
		f.until("the release departs", func() bool {
			for _, s := range f.flowsWith() {
				if s.Playbook == "release" {
					r = s.ID
					return true
				}
			}
			return false
		})
		v := f.pbFlow(r)
		if v.Flow.Train == nil || len(v.Flow.Train.Members) != 1 || v.Flow.Train.Members[0] != x || v.Flow.Train.Reason != "quiet" {
			t.Fatalf("release %+v", v.Flow.Train)
		}
		f.until("the deploy question", func() bool { v = f.pbFlow(r); return v.Phase == "needs_input" })
		if v.Ask == nil || v.Ask.Params["class"] != "deploy" {
			t.Fatalf("deploy question: %+v", v.Ask)
		}
		f.webOK("POST", "/items/"+r+"/decide", `{"choice":"yes"}`, 200)
		f.until("the member is accepted by the release", func() bool { return f.pbFlow(x).Phase == "review" })
		if p := f.pbFlow(r).Phase; p != "done" {
			t.Fatalf("release phase %s", p)
		}
		if n := f.countEvents("decision.requested", x) + f.countEvents("decision.requested", r); n != 2 {
			t.Fatalf("questions in the whole delivery = %d, want 2 (merge, deploy)", n)
		}
		if f.countEvents("flow.finished", x) != 1 || f.countEvents("flow.finished", r) != 1 {
			t.Fatal("each flow finishes once")
		}
	})
}

type pbSummary struct {
	ID       string `json:"id"`
	Playbook string `json:"playbook"`
}

func (f *fx) flowsWith() []pbSummary {
	f.t.Helper()
	var out struct {
		Flows []pbSummary `json:"flows"`
	}
	if err := json.Unmarshal([]byte(f.webOK("GET", "/flows", "", 200)), &out); err != nil {
		f.t.Fatal(err)
	}
	return out.Flows
}
