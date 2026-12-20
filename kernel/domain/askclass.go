package domain

// AskClass is the closed class of a question an Agent writes (Ask.Class, §7.2 "Ask classes and routing", Decision 138).
// The class decides only whether the owner is asked; it never widens what the caller may do. Adding a class changes the
// design first. The strings live only here: everything else refers to the constants (red-line check).
//
// It is not DeliveryClass (the handling class of a push).
type AskClass string

// Work-internal classes: always decided at once (the recommended option, else the first), never asked.
const (
	ClassWorkFix      AskClass = "work.fix"
	ClassWorkApproach AskClass = "work.approach"
	ClassWorkRetry    AskClass = "work.retry"
	ClassWorkNit      AskClass = "work.nit"
	ClassWorkRoutine  AskClass = "work.routine"
)

// Owner-decision classes: rows of the autonomy policy.
const (
	ClassAcceptReview   AskClass = "owner.accept.review"
	ClassAcceptProposal AskClass = "owner.accept.proposal"
	ClassAcceptResult   AskClass = "owner.accept.result"
	ClassClose          AskClass = "owner.close"
	ClassScope          AskClass = "owner.scope"
	ClassTradeoff       AskClass = "owner.tradeoff"
)

// Effect classes: rows of the autonomy policy.
const (
	ClassPushBranch     AskClass = "push_branch"
	ClassMergeOwn       AskClass = "merge_own"
	ClassMergeExternal  AskClass = "merge_external"
	ClassDeploy         AskClass = "deploy"
	ClassRelease        AskClass = "release"
	ClassNotifyExternal AskClass = "notify_external"
	ClassSendAsOwner    AskClass = "send_as_owner"
	ClassConfigChange   AskClass = "config_change"
	ClassDeleteData     AskClass = "delete_data"
	ClassSpend          AskClass = "spend"
)

// WorkClasses, DecisionRows and EffectRows list the classes of each group in panel order.
var (
	WorkClasses  = []AskClass{ClassWorkFix, ClassWorkApproach, ClassWorkRetry, ClassWorkNit, ClassWorkRoutine}
	DecisionRows = []AskClass{ClassAcceptReview, ClassAcceptProposal, ClassAcceptResult, ClassClose, ClassScope, ClassTradeoff}
	EffectRows   = []AskClass{ClassPushBranch, ClassMergeOwn, ClassMergeExternal, ClassDeploy, ClassRelease, ClassNotifyExternal,
		ClassSendAsOwner, ClassConfigChange, ClassDeleteData, ClassSpend}
)

// AutonomyRows are the 16 rows of the autonomy policy: the owner-decision rows, then the effect rows.
func AutonomyRows() []AskClass {
	return append(append([]AskClass{}, DecisionRows...), EffectRows...)
}

func in(c AskClass, set []AskClass) bool {
	for _, x := range set {
		if x == c {
			return true
		}
	}
	return false
}

// Work reports whether c is a work-internal class.
func (c AskClass) Work() bool { return in(c, WorkClasses) }

// Effect reports whether c is an effect class.
func (c AskClass) Effect() bool { return in(c, EffectRows) }

// Row reports whether c is a row of the autonomy policy (an owner decision or an effect).
func (c AskClass) Row() bool { return in(c, DecisionRows) || c.Effect() }

// Valid reports whether c is one of the enumerated classes.
func (c AskClass) Valid() bool { return c.Work() || c.Row() }

// ReasonClassRequired is the stable reason of the refusal of a missing or unknown ask class (§7.2): exit code 6.
const ReasonClassRequired = "class_required"

// ClassRequired is the refusal of a missing or unknown ask class (§7.2): exit code 6, reason class_required.
func ClassRequired(why string) *Error {
	e := NewError(CodeConflict, why, "pass --class with one of the ask classes (apa guide lists them); upgrade the plugin if it does not send one")
	e.Reason = ReasonClassRequired
	return e
}

// RedLines are the high-risk, irreversible classes (§14.3, Decision 159): a question of one of them is person-only.
var RedLines = []AskClass{ClassSpend, ClassDeleteData, ClassSendAsOwner, ClassMergeExternal}

// RedLine reports whether c is a red-line class.
func (c AskClass) RedLine() bool { return in(c, RedLines) }

// PersonOnly reports whether the unresolved question a is answered only by the owner in person (§14.3, Decision 159):
// its class is a red line, or it is the flow engine's flow_violation hand-back. An Agent cannot answer it even with
// "Decide for me" open. Every other question routed to the owner is answered on the owner's behalf only by an Agent
// whose card opens "Decide for me" (exit code 23 otherwise).
func (a Ask) PersonOnly() bool {
	return a.Resolution == nil && (a.Class.RedLine() || a.Code == AskFlowViolation)
}
