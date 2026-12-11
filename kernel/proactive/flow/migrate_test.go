package flow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/instances"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/packs"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	rootpacks "github.com/xiaohei-info/awesome-personal-agent/packs"
)

// goalItem writes a retired goal as the old kernel left it: kind goal, its spec and phase, through the item events.
func (e *env) goalItem(title string, spec map[string]any, phase domain.Phase, ask *domain.Ask) string {
	e.t.Helper()
	id := e.newItem(title)
	b, _ := json.Marshal(spec)
	e.update(func(tx *store.Tx) error {
		_, _, snap, err := items.Revise(tx, id, "update", e.now, func(it *domain.Item) error {
			it.Kind, it.Spec, it.Ask = domain.KindGoal, b, ask
			it.Phase = phase
			switch phase {
			case domain.PhaseWaiting:
				it.WaitingOn = &domain.WaitingOn{Kind: domain.WaitingExecutor, Ref: "rev"}
			}
			return nil
		})
		if err != nil {
			return err
		}
		if _, err := bumpFor(tx, id); err != nil {
			return err
		}
		return appendItemEvent(tx, id, snap, e.now)
	})
	return id
}

// The goal migration (§16.5): drive, watch with its schedule, a goal asking goal_wrap_up and one waiting on delegated
// work each become a coordinator flow; running it twice changes nothing; every migrated flow keeps a wake guarantee.
func TestMigrateGoals(t *testing.T) {
	e := setup(t)
	ld := packs.New(packs.Options{Builtin: rootpacks.FS, Kinds: items.NewKinds()})
	if _, err := ld.Load(); err != nil {
		t.Fatal(err)
	}
	if err := instances.Register(e.x, ld, nil); err != nil {
		t.Fatal(err)
	}
	future := e.now.Add(2 * time.Hour)
	drive := e.goalItem("drive", map[string]any{"mode": "drive", "until": "tests green", "drive": map[string]any{"max_rounds": 0, "cwd_mode": "run_dir"},
		"state": map[string]any{"rounds_used": 4, "next_at": future, "session_id": "sess-1"}, "idle_rounds": 1}, domain.PhaseOpen, nil)
	watch := e.goalItem("watch", map[string]any{"watch": "the release notes", "standing": true}, domain.PhaseOpen, nil)
	wrap := e.goalItem("wrap", map[string]any{"mode": "drive", "until": "done"}, domain.PhaseNeedsInput,
		&domain.Ask{AskInput: domain.AskInput{Question: "keep going?", Code: askGoalWrapUp, Options: []domain.AskOption{{ID: "continue", Label: "go on"}, {ID: "finish", Label: "finish"}}}})
	busy := e.newItem("busy")
	child := e.delegateStarted(ownerID, busy, "rev")
	e.update(func(tx *store.Tx) error {
		_, _, snap, err := items.Revise(tx, busy, "update", e.now, func(it *domain.Item) error {
			it.Kind, it.Spec = domain.KindGoal, json.RawMessage(`{"mode":"drive","until":"merged"}`)
			return nil
		})
		if err != nil {
			return err
		}
		if _, err := bumpFor(tx, busy); err != nil {
			return err
		}
		return appendItemEvent(tx, busy, snap, e.now)
	})
	e.update(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO instances_instance (id, pack, project, params, enabled) VALUES ('ins_w', 'goal', '', ?, 1)`,
			`{"goal":"`+watch+`","schedule":"24h","executor":"main"}`)
		return err
	})
	for range 2 {
		if _, err := e.f.Migrate(bg); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count(domain.EvFlowMigrated, ""); n != 4 {
		t.Fatalf("flow.migrated = %d, want 4 (once each)", n)
	}
	d := e.spec(drive)
	if d.Driver != DriverCoordinator || d.Coordinator != "main" || d.Until != "tests green" || d.Budget.MaxTurns != MaxTurnsCap ||
		d.State.Turns != 4 || d.State.Idle != 1 || d.Launch.CwdMode != "run_dir" || d.Launch.Session != "sess-1" {
		t.Errorf("drive: %+v", d)
	}
	if w := d.State.Wait; e.item(drive).Phase != domain.PhaseWaiting || w == nil || w.Kind != WaitTime || !w.Until.Equal(future) {
		t.Errorf("drive next_at: %s %+v", e.item(drive).Phase, w)
	}
	w := e.spec(watch)
	if w.Cadence != "24h" || w.Budget.MaxIdle != 0 || w.Until != "持续关注：the release notes" {
		t.Errorf("watch: %+v", w)
	}
	e.update(func(tx *store.Tx) error {
		in, err := instances.Get(tx, "ins_w")
		if err == nil && in.Enabled {
			t.Error("the watch goal's schedule is still on")
		}
		return err
	})
	if it := e.item(wrap); it.Phase != domain.PhaseReview {
		t.Errorf("goal_wrap_up goal is %s, want review", it.Phase)
	}
	if b := e.spec(busy).State.Wait; e.item(busy).Phase != domain.PhaseWaiting || b == nil || b.Kind != WaitChildren || len(b.Children) != 1 || b.Children[0] != child {
		t.Errorf("busy: %s %+v", e.item(busy).Phase, b)
	}
	e.sync()
	if e.item(watch).Phase != domain.PhaseOpen || e.spec(watch).State.Turn == nil {
		t.Errorf("the migrated watch flow did not start a turn")
	}
	e.guaranteed(watch)
	e.verify()
}

func bumpFor(tx *store.Tx, id string) (int64, error) { return command.Bump(tx, id) }

func appendItemEvent(tx *store.Tx, id string, snap json.RawMessage, at time.Time) error {
	_, err := eventlog.Append(tx, domain.Event{Type: domain.EvItemUpdated, Object: id, Actor: ownerID.Actor, Payload: snap, At: at})
	return err
}
