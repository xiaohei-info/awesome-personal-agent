package background

import (
	"encoding/json"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/delegation"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

type reattachIn struct {
	Run string `json:"run"`
}

// ReattachResult is the result of run.reattach. Already is true when the run was already in
// running state in the ledger (the caller still invokes Dispatcher.Reattach to adopt an unwatched run).
type ReattachResult struct {
	Run     string          `json:"run"`
	Item    string          `json:"item"`
	From    domain.RunState `json:"from"`
	Already bool            `json:"already,omitempty"`
}

// reattachSpec defines run.reattach (POST /runs/{id}/reattach, apa run reattach, §13.6):
// reattaches a detached, failed, interrupted, or timed-out Agent background run to its external
// session via the declaration's frozen headless.await. Authorization is the same group as run.stop
// and run.steer ("Change everyday rules and reminders", always available to the owner on the Web).
// In one transaction it validates preconditions (awaitable declaration, started, reattachable state,
// target item still active, no other active run on target, executor/tool authorization), reopens the
// run and its delegation dispatch when not already running, and emits run.reattached.
func reattachSpec() command.Spec {
	parse := func(tx *store.Tx, in json.RawMessage) (reattachIn, proc.Record, error) {
		var v reattachIn
		if err := json.Unmarshal(in, &v); err != nil || v.Run == "" {
			return v, proc.Record{}, domain.NewError(domain.CodeInvalidRequest, "run is required", "send the run id")
		}
		rec, err := proc.Get(tx, v.Run)
		if err != nil {
			return v, rec, err
		}
		if c := rec.Run.Category; c != domain.RunBackground && c != domain.RunTask {
			return v, rec, domain.NewError(domain.CodeInvalidRequest, "only Agent background runs can be reattached", "pick a background or task run")
		}
		return v, rec, nil
	}
	return command.Spec{Name: "run.reattach", Action: authz.ActionChangeSettings, Group: authz.GroupRules, Page: "/running", KeepVersion: true,
		Object: func(tx *store.Tx, in json.RawMessage) (authz.Object, error) {
			_, rec, err := parse(tx, in)
			if err != nil {
				return authz.Object{}, err
			}
			it, err := items.Get(tx, rec.Run.Target)
			if err != nil {
				return authz.Object{}, err
			}
			return authz.Object{ID: it.ID, Assignee: it.Assignee, Kind: string(it.Kind), Project: it.Project}, nil
		},
		Apply: func(c *command.Ctx) (any, error) {
			v, rec, err := parse(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			if len(rec.Spec.Await) == 0 {
				return nil, domain.NewError(domain.CodeInvalidRequest, "this run cannot be reattached because its declaration has no headless.await", "declare headless.await for this executor")
			}
			if rec.Run.StartedAt == nil {
				return nil, domain.NewError(domain.CodeConflict, "run never started; nothing to reattach to", "start a new run instead")
			}
			if !rec.Run.State.CanReattach() {
				return nil, domain.NewError(domain.CodeConflict, "run already ended as "+string(rec.Run.State)+"; cannot reattach", "only running, failed, interrupted or timeout runs can be reattached")
			}
			it, err := items.Get(c.Tx, rec.Run.Target)
			if err != nil {
				return nil, err
			}
			if it.Phase.Terminal() {
				return nil, domain.NewError(domain.CodeConflict, "target item already ended as "+string(it.Phase), "reopen the item first if work should continue")
			}
			active, err := proc.Active(c.Tx, rec.Run.Target)
			if err != nil {
				return nil, err
			}
			for _, a := range active {
				if a.Run.ID != v.Run {
					return nil, domain.NewError(domain.CodeConflict, "target item already has an active run ("+a.Run.ID+")", "wait for it to finish or stop it first")
				}
			}
			if err := executors.CheckStarted(c.Tx, rec.Run); err != nil {
				return nil, err
			}
			out := ReattachResult{Run: v.Run, Item: rec.Run.Target, From: rec.Run.State}
			if rec.Run.State == domain.RunRunning {
				out.Already = true
				return out, nil
			}
			if _, err := proc.Reopen(c.Tx, v.Run, c.Now()); err != nil {
				return nil, err
			}
			if err := delegation.ReopenRun(c.Tx, v.Run, c.Now(), c.Caller.Actor, c.ChainDepth); err != nil {
				return nil, err
			}
			b, _ := json.Marshal(map[string]any{"run_id": v.Run, "category": rec.Run.Category, "from": rec.Run.State})
			_, err = c.Emit(domain.Event{Type: domain.EvRunReattached, Object: rec.Run.Target, Reason: "reattach run " + v.Run, Payload: b})
			return out, err
		}}
}
