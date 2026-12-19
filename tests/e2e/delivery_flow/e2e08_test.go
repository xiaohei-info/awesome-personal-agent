//go:build e2e

package deliveryflow

import (
	"encoding/json"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
)

// E2E-8 (blueprint §8.3) capacity: the implementer role is a pool of two executors. A run that exits with the declared
// capacity code switches the turn to the other executor of the pool without spending a turn; when every executor is
// out of capacity the flow waits until the earliest reset plus a minute, then the turn runs again and the flow goes on.
func TestE2E08CapacityPoolAndBackoff(t *testing.T) {
	r := NewRig(t, Options{Extra: []string{"df-impl-b"}})
	roles := map[string]any{}
	for k, v := range Roles {
		roles[k] = v
	}
	roles["implementer"] = []string{"df-impl", "df-impl-b"}
	b, _ := json.Marshal(map[string]any{"autonomy": map[string]string{"merge_own": "auto", "deploy": "auto"}, "role_executor": roles})
	r.WebOK("PUT", "/settings/projects/"+r.Project+"/automation", string(b), 200)
	r.Scenario = Scenario{Units: Units(1, 0, nil)}
	var executors []string
	r.Play = func(tn Turn) *Reply {
		if tn.Unit == "u01" && tn.Step == "implement" && tn.Attempt <= 2 {
			r.mu.Lock()
			executors = append(executors, tn.Executor)
			r.mu.Unlock()
			return &Reply{Exit: ExitCapacity, Stdout: `{"retry_after_sec": 600}`}
		}
		return nil
	}
	y := r.Start("orders", "plan-units", nil)
	var u flow.View
	r.Until("u01 waiting for the capacity reset", func() bool {
		id := r.unitItem(y, "u01")
		if id == "" {
			return false
		}
		u = r.flowOrNil(id)
		return u.Flow.State.Wait != nil && u.Flow.State.Wait.Kind == flow.WaitTime
	})
	r.mu.Lock()
	tried := append([]string(nil), executors...)
	r.mu.Unlock()
	if len(tried) != 2 || tried[0] == tried[1] {
		t.Fatalf("the capacity failover ran on %v, want both executors of the pool", tried)
	}
	st := u.Flow.State
	if st.Turns > 1 || st.CapacitySince == nil {
		t.Fatalf("after both executors hit capacity: turns %d since %v", st.Turns, st.CapacitySince)
	}
	if w := st.Wait; w.Until == nil || w.Until.Sub(w.Since) < 600*1e9 || w.Until.Sub(w.Since) > 720*1e9 {
		t.Fatalf("the wait does not end at the reset plus a minute: %+v", w)
	}
	r.TCAdvance(15 * 60)
	r.ToReview(y)
	if n := r.Attempts(r.Unit(y, "u01"), "implement"); n != 3 {
		t.Fatalf("implement runs %d, want 3 (two at capacity, one after the reset)", n)
	}
	r.CheckLedger()
}
