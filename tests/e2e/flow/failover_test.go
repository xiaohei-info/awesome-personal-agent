//go:build e2e

package flow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

// switchScript is the headless executor of the switch case: its first run hangs (a turn that went silent) until it is
// stopped; any later run reports the implement turn as advance with its Agent's key.
const switchScript = `#!/bin/sh
export APA_AGENT=acc-sw
if [ ! -e %[2]q/hung ]; then
  echo $$ > %[2]q/hung
  exec sleep 300
fi
turn=$(printf '%%s' "$*" | grep -o 'itm_[0-9a-f]*' | head -1)
%[1]q flow report "$turn" --file %[2]q/implement.json > /dev/null || exit 4
echo '{"session_id":"sw-1","outcome":"done"}'
`

// The owner switches a hung turn to the next executor of its role's pool (flow.failover, Decision 145): the real binary
// stops the hung run with its closed turn, starts the same turn on the alternate, and the flow goes on without a hold.
func TestManualFailoverSwitchesAHungTurn(t *testing.T) {
	e := baseline.New(t)
	e.Init()
	e.Serve()
	e.IssueCredentials()
	e.CreateProjects()
	e.WireEndpoints()
	e.DeclareStubHarness()
	f := &fx{Env: e, t: t, w: t.TempDir()}
	var proj, x string

	f.step("setup: a pool of two implementers", func() {
		script := filepath.Join(f.w, "sw.sh")
		if err := os.WriteFile(script, []byte(fmt.Sprintf(switchScript, e.Bin["apa"], f.w)), 0o755); err != nil {
			t.Fatal(err)
		}
		result := `{"conclusion":"advance","summary":"implemented","progress":{"progressed":true},"change":{"files":1,"additions":2,"deletions":1,"paths":["a.go"]},` +
			`"verification":"go test ./... ok","assumptions":["none"],"rollback":"revert the commit"}`
		if err := os.WriteFile(filepath.Join(f.w, "implement.json"), []byte(result), 0o644); err != nil {
			t.Fatal(err)
		}
		decl, _ := json.Marshal(map[string]any{"harness": "acc-sw",
			"headless": map[string]any{"command": []string{script, "{prompt}"}, "session": map[string]any{"extract": "$.session_id"},
				"access": map[string]any{"read": []string{"--access=read"}, "edit": []string{"--access=edit"}, "full": []string{"--access=full"}}},
			"executors": []map[string]any{{"id": "sw-a", "kind": "external-cli"}, {"id": "sw-b", "kind": "external-cli"}, {"id": "sw-rev", "kind": "external-cli"}}})
		var out struct {
			Rev int `json:"rev"`
		}
		if err := json.Unmarshal([]byte(f.apa(e.DEL, string(decl), 0, "declare", "-")), &out); err != nil || out.Rev < 1 {
			t.Fatalf("declare acc-sw: %v", err)
		}
		f.webOK("POST", "/settings/declarations/acc-sw/"+fmt.Sprint(out.Rev)+"/confirm", "", 200)
		e.AgentKey("acc-sw")
		e.SetTier("acc-sw", "decide")
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(f.webOK("POST", "/projects", `{"name":"acc-switch"}`, 201)), &p); err != nil {
			t.Fatal(err)
		}
		proj = p.ID
		e.Reauth()
		f.webOK("PUT", "/settings/autonomy", `{"preset":"routine","rows":{},"supplement":"","reason":"switch case"}`, 200)
		f.webOK("PUT", "/settings/projects/"+proj+"/automation", `{"autonomy":{},"role_executor":{"implementer":["sw-a","sw-b"],"reviewer":"sw-rev"}}`, 200)
	})

	type view struct {
		Flow struct {
			State struct {
				Turns int `json:"turns"`
				Wait  *struct {
					Kind string `json:"kind"`
				} `json:"wait"`
				Turn *struct {
					ID       string   `json:"id"`
					No       int      `json:"no"`
					Executor string   `json:"executor"`
					Run      string   `json:"run"`
					Tried    []string `json:"tried"`
				} `json:"turn"`
			} `json:"state"`
		} `json:"flow"`
		Failover *struct {
			To string `json:"to"`
		} `json:"failover"`
		Turns []struct {
			ID         string `json:"id"`
			No         int    `json:"no"`
			Step       string `json:"step"`
			Executor   string `json:"executor"`
			Phase      string `json:"phase"`
			Conclusion string `json:"conclusion"`
		} `json:"turns"`
	}
	get := func() view {
		var v view
		if err := json.Unmarshal([]byte(f.webOK("GET", "/flows/"+x, "", 200)), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	var hung, hungRun string

	f.step("the first turn hangs on sw-a; the flow view offers sw-b", func() {
		var it struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(f.webOK("POST", "/items", `{"kind":"task","title":"switch me","phase":"open","project":"`+proj+`"}`, 201)), &it); err != nil {
			t.Fatal(err)
		}
		x = it.ID
		f.webOK("POST", "/flows", `{"item":"`+x+`","playbook":"change-delivery"}`, 201)
		f.until("the hung run", func() bool { _, err := os.Stat(filepath.Join(f.w, "hung")); return err == nil })
		v := get()
		if v.Flow.State.Turn == nil || v.Flow.State.Turn.Executor != "sw-a" || v.Failover == nil || v.Failover.To != "sw-b" {
			t.Fatalf("before the switch: turn %+v, failover %+v", v.Flow.State.Turn, v.Failover)
		}
		hung, hungRun = v.Flow.State.Turn.ID, v.Flow.State.Turn.Run
	})

	f.step("the switch runs the same turn on sw-b; the hung run is stopped and the flow does not hold", func() {
		var out struct{ Turn, To string }
		if err := json.Unmarshal([]byte(f.webOK("POST", "/flows/"+x+"/failover", `{"turn":"`+hung+`"}`, 200)), &out); err != nil || out.To != "sw-b" {
			t.Fatalf("failover: %+v %v", out, err)
		}
		f.until("the implement turn reported on sw-b", func() bool {
			for _, tv := range get().Turns {
				if tv.Step == "implement" && tv.Executor == "sw-b" && tv.Conclusion == "advance" {
					return true
				}
			}
			return false
		})
		v := get()
		var old, again string
		for _, tv := range v.Turns {
			switch {
			case tv.ID == hung:
				old = tv.Phase
			case tv.Step == "implement" && tv.Executor == "sw-b" && again == "":
				again = fmt.Sprint(tv.No)
			}
		}
		if old != "dropped" || again != "1" || (v.Flow.State.Wait != nil && v.Flow.State.Wait.Kind == "hold") {
			t.Fatalf("after the switch: old turn %s, switched turn number %s, wait %+v", old, again, v.Flow.State.Wait)
		}
		f.until("the hung run stopped", func() bool {
			var run struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal([]byte(f.webOK("GET", "/runs/"+hungRun, "", 200)), &run)
			return run.State != "running" && run.State != "queued"
		})
		f.until("the hung process ended", func() bool {
			b, _ := os.ReadFile(filepath.Join(f.w, "hung"))
			var pid int
			fmt.Sscan(string(b), &pid)
			return pid > 0 && syscall.Kill(pid, 0) != nil
		})
	})
}
