package serve

import (
	"context"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/task"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/background"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/resume"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// backfillRunSessions copies the harness sessions that background, task and resume runs recorded before the run record kept
// them into the run record (§9.3, §16.5), so the daily review leaves out the conversations of these runs too. Runs
// settled since then record their session there directly. Idempotent: a run that already has its session is not touched.
func backfillRunSessions(ctx context.Context, st *store.Store) (int, error) {
	n := 0
	err := st.Update(ctx, func(tx *store.Tx) error {
		bg, err := background.RunSessions(tx)
		if err != nil {
			return err
		}
		tk, err := task.RunSessions(tx)
		if err != nil {
			return err
		}
		rs, err := resume.RunSessions(tx)
		if err != nil {
			return err
		}
		for _, m := range []map[string]string{bg, tk, rs} {
			for run, sid := range m {
				changed, err := proc.FillSession(tx, run, sid)
				if err != nil {
					return err
				}
				if changed {
					n++
				}
			}
		}
		return nil
	})
	return n, err
}
