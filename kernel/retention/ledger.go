package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// Fixed terms for ledger records that only serve the process that wrote them (§6.15). They are not settings: past
// them a record has no reader. Each owning module deletes its own rows; this package only says when.
const (
	// SourceRunRetention: a finished source fetch. The source's statistics and cursor hold its outcome, and
	// run.finished stays in the event log; Agent runs (task, background, source batch) are kept for good.
	SourceRunRetention = 7 * day
	// IdemRetention: an idempotency record, which answers a retry of the same request with the first result.
	IdemRetention = 7 * day
	// DirectResultRetention: a model result kept to answer the same input again without a call.
	DirectResultRetention = 14 * day
)

const day = 24 * time.Hour

// expireRecords deletes the records past their term, one owning module per transaction; failures are joined.
func (s *Service) expireRecords(ctx context.Context, rep *Report) error {
	now := s.o.Now()
	steps := []struct {
		name string
		n    *int64
		f    func(tx *store.Tx) (int64, error)
	}{
		{"source runs", &rep.SourceRuns, func(tx *store.Tx) (int64, error) {
			return proc.ExpireFinished(tx, domain.RunSource, now.Add(-SourceRunRetention))
		}},
		{"idempotency records", &rep.IdemKeys, func(tx *store.Tx) (int64, error) { return command.ExpireIdem(tx, now.Add(-IdemRetention)) }},
		{"model results", &rep.DirectResults, func(tx *store.Tx) (int64, error) {
			return direct.ExpireResults(tx, now.Add(-DirectResultRetention))
		}},
		{"AGENTS.md renders", &rep.Renders, agentsmd.PruneRenders},
		{"closure fingerprints", &rep.Closures, func(tx *store.Tx) (int64, error) { return items.ExpireClosures(tx, now.Add(-items.ClosureRetention)) }},
		{"source targets", &rep.Targets, func(tx *store.Tx) (int64, error) { return runner.ExpireTargets(tx, now.Add(-runner.TargetOKRetention)) }},
	}
	var errs []error
	for _, st := range steps {
		if err := s.o.Store.Update(ctx, func(tx *store.Tx) (err error) { *st.n, err = st.f(tx); return }); err != nil {
			errs = append(errs, fmt.Errorf("retention: expire %s: %w", st.name, err))
		}
	}
	return errors.Join(errs...)
}
