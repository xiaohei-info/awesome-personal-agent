package domain

// Question codes of the flow engine (Ask.Code, §6.3, §7.3, W29). The flow engine hands a flow back to the owner with
// one of the first eight; flow_plan_change asks whether to apply a plan revision that changes a flow's scope (params
// rev, base_rev, by, ops, delta_blob; options apply and decline); flow_decision is a pending decision or an effect the autonomy policy leaves to the owner
// (params class, subject, version). Only flow_violation, and a flow_decision of a red-line class, are person-only
// (Ask.PersonOnly); the others are answered by the owner or an Agent with "Decide for me". web/src/app/ids.ts ASK_CODE mirrors them.
const (
	AskFlowBudgetExhausted AskCode = "flow_budget_exhausted" // params.limit (turns, again, deadline), params.step
	AskFlowIdle            AskCode = "flow_idle"             // params.idle: turns in a row without progress; or params.reason unchanged, step, blockers: a step held the same plan back again
	AskFlowNotConverging   AskCode = "flow_not_converging"   // params.fingerprints: the blockers reported open again
	AskFlowWaitTimeout     AskCode = "flow_wait_timeout"     // params.wait: what was awaited
	AskFlowNoReport        AskCode = "flow_no_report"        // params.turn: the turn (and its supplement) wrote no result
	AskFlowRunFailed       AskCode = "flow_run_failed"       // params.turn, params.fault
	AskFlowViolation       AskCode = "flow_violation"        // params.subject, params.event: an effect happened without a permit
	AskFlowStepFailed      AskCode = "flow_step_failed"      // params.reason (turn_failed, executor_not_allowed, chain_depth_exceeded, …)
	AskFlowDecision        AskCode = "flow_decision"         // params.class, params.subject, params.version, params.waives: the blockers each option accepts
	AskFlowPlanChange      AskCode = "flow_plan_change"      // params.rev, base_rev, by, ops, delta_blob
)

// Flow reports whether c is a question code of the flow engine.
func (c AskCode) Flow() bool {
	switch c {
	case AskFlowBudgetExhausted, AskFlowIdle, AskFlowNotConverging, AskFlowWaitTimeout, AskFlowNoReport, AskFlowRunFailed,
		AskFlowViolation, AskFlowStepFailed, AskFlowDecision, AskFlowPlanChange:
		return true
	}
	return false
}
