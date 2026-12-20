package domain

import "testing"

// Only the red-line classes and flow_violation are person-only (§14.3, Decision 159), whatever code carries the class;
// every other row and flow code is left to the permission card, and an answered question is never person-only.
func TestPersonOnlyIsTheRedLines(t *testing.T) {
	red := map[AskClass]bool{ClassSpend: true, ClassDeleteData: true, ClassSendAsOwner: true, ClassMergeExternal: true}
	for _, c := range append(AutonomyRows(), WorkClasses...) {
		for _, code := range []AskCode{"", AskFlowDecision} {
			if got := (Ask{AskInput: AskInput{Class: c, Code: code}}).PersonOnly(); got != red[c] {
				t.Errorf("class %s code %q: person-only %v", c, code, got)
			}
		}
	}
	for _, code := range []AskCode{AskFlowBudgetExhausted, AskFlowIdle, AskFlowNotConverging, AskFlowWaitTimeout, AskFlowNoReport,
		AskFlowRunFailed, AskFlowViolation, AskFlowStepFailed, AskFlowDecision, AskFlowPlanChange, AskCloseEvidence} {
		if got := (Ask{AskInput: AskInput{Code: code}}).PersonOnly(); got != (code == AskFlowViolation) {
			t.Errorf("code %s: person-only %v", code, got)
		}
	}
	answered := Ask{AskInput: AskInput{Class: ClassSpend}, Resolution: &Resolution{Choice: "a"}}
	if answered.PersonOnly() {
		t.Error("an answered question is not person-only")
	}
}
