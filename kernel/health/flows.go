package health

import (
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/items"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// FlowViolation is an active flow handed back because the owner's account did an effect without a permit (§7.2): it
// stays until the owner answers the hand-back.
type FlowViolation struct {
	Flow    string `json:"flow"`
	Subject string `json:"subject,omitempty"`
	Event   string `json:"event,omitempty"`
}

// SuppressedWindow is how far back the count of suppressed re-raises looks (§15.2).
const SuppressedWindow = 30 * 24 * time.Hour

// Flows reads the W29 rows of the health view (§15.2) that need no flow engine: open flow violations, quarantined
// source targets and the count of re-raises suppressed by closure fingerprints in the last 30 days. Flows without a wake
// guarantee come from the engine's own function through Options.Unguaranteed.
func Flows(tx *store.Tx, now time.Time) (violations []FlowViolation, quarantined []runner.TargetRow, suppressed int, err error) {
	fs, err := items.ActiveFlows(tx)
	if err != nil {
		return
	}
	for _, f := range fs {
		if a := f.Ask; a != nil && a.Resolution == nil && a.Code == domain.AskFlowViolation {
			violations = append(violations, FlowViolation{Flow: f.ID, Subject: a.Params["subject"], Event: a.Params["event"]})
		}
	}
	if quarantined, err = runner.Quarantined(tx); err != nil {
		return
	}
	n, err := eventlog.CountSince(tx, domain.EvProposalSuppressed, now.Add(-SuppressedWindow), "", "")
	return violations, quarantined, int(n), err
}
