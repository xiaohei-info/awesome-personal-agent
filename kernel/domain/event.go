package domain

import (
	"encoding/json"
	"time"
)

// ActorType 区分操作者类别。
type ActorType string

const (
	ActorHuman  ActorType = "human"
	ActorAgent  ActorType = "agent"
	ActorSystem ActorType = "system"
)

// Via 是操作入口。
type Via string

const (
	ViaWeb    Via = "web"
	ViaCLI    Via = "cli"
	ViaClock  Via = "clock"
	ViaRule   Via = "rule"
	ViaSource Via = "source"
	ViaExt    Via = "ext"
)

// 会话类型：旧模型里凭本人原话的代理写入要求 SessionDirect；现在不参与任何判定，只为读旧事件保留。
const (
	SessionDirect  = "direct"
	SessionGroup   = "group"
	SessionUnknown = "unknown"
)

// Actor 是变更的操作者（§6.7）。
type Actor struct {
	Type      ActorType `json:"type"`
	Principal string    `json:"principal"`
	Via       Via       `json:"via"`
	Harness   string    `json:"harness,omitempty"`
	Session   string    `json:"session,omitempty"`
	// SessionAssumed: the request named no session and Session was filled in from the main session setting (§13.6). It is
	// good for attribution, but does not prove which conversation the request came from (§7.4).
	SessionAssumed bool `json:"session_assumed,omitempty"`
	// SessionKind 是旧模型里接入方自报的会话类型；新事件不写，只为解码旧事件保留。
	SessionKind string `json:"session_kind,omitempty"`
	Run         string `json:"run,omitempty"`
	OnBehalfOf  string `json:"on_behalf_of,omitempty"`
}

// Basis 是授权依据：策略版本与规则 id（自动动作必填）。
type Basis struct {
	PolicyVersion int    `json:"policy_version"`
	RuleID        string `json:"rule_id,omitempty"`
	// Via 是"凭什么"（§14.3 审计）：owner_web、owner_channel、organize（一档）、allowance（Agent 档位放开）、rule。
	Via string `json:"via,omitempty"`
	// Command、Tier、Agent 由命令管线填：哪条命令、它这次的档位、调用者所属的 Agent。规矩改动清单（3a）与按 Agent 撤回据此取。
	Command string `json:"command,omitempty"`
	Tier    string `json:"tier,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

// Basis.Via 的取值。
const (
	BasisOwnerWeb     = "owner_web"
	BasisOwnerChannel = "owner_channel"
	BasisOrganize     = "organize"
	BasisAllowance    = "allowance"
	BasisRule         = "rule"
)

// Event 是账本的追加日志，也是对外事件流（§6.7）。
type Event struct {
	Seq         int64           `json:"seq"` // 单调递增，也是订阅游标
	Type        string          `json:"type"`
	Object      string          `json:"object"`
	Actor       Actor           `json:"actor"`
	Reason      string          `json:"reason,omitempty"`
	Payload     json.RawMessage `json:"payload"` // 足以重放这次变更
	ChainDepth  int             `json:"chain_depth"`
	Basis       *Basis          `json:"basis,omitempty"`
	ResolvedVia string          `json:"resolved_via,omitempty"`
	Evidence    string          `json:"evidence,omitempty"`
	Grant       string          `json:"grant,omitempty"` // 依据授权单写入时的授权单 id（§6.7、§14.5）
	At          time.Time       `json:"at"`
	// Imported 是导入批次 id，只有导入写下的事件才有；RecordedAt 是实际写入账本的时刻，只在与 At 不同时记录，即导入事件（§6.7）。
	// 导入已取消，不再产生新的导入事件；旧账本里带 Imported 的事件仍只进账本与折叠，自动化一律走 eventlog 的"现场"读法。
	Imported   string    `json:"imported,omitempty"`
	RecordedAt time.Time `json:"recorded_at,omitzero"`
}

// 标准事件类型（附录 B.4）；对外事件类型只增不改。
const (
	EvItemCreated                    = "item.created"
	EvItemUpdated                    = "item.updated"
	EvItemPhaseChanged               = "item.phase_changed"
	EvItemDeadlinePassed             = "item.deadline_passed"
	EvItemProgressAdded              = "item.progress_added"
	EvProposalAttached               = "proposal.attached"
	EvDecisionRequested              = "decision.requested"
	EvDecisionResolved               = "decision.resolved"
	EvDelegationCreated              = "delegation.created"
	EvDelegationReported             = "delegation.reported"
	EvCommandRejected                = "command.rejected"
	EvMaterialRevised                = "material.revised"
	EvMaterialRevisionProposed       = "material.revision_proposed"
	EvGuidelineActivated             = "guideline.activated"
	EvProjectUpdated                 = "project.updated"
	EvProjectAllowedExecutorsChanged = "project.allowed_executors_changed"
	EvRuleModeChanged                = "rule.mode_changed"
	EvAllowlistChanged               = "allowlist.changed"
	EvPolicyChanged                  = "policy.changed"
	EvGrantIssued                    = "grant.issued"
	EvGrantRevoked                   = "grant.revoked"
	EvAgentConfigured                = "agent.configured"
	EvAgentQueued                    = "agent.queued"
	EvRunStarted                     = "run.started"
	EvRunFinished                    = "run.finished"
	// EvRunStopped 是有人中途停下一次 Agent 后台运行（§13.6）：对象是运行的目标事项，载荷 {run_id, category, from}，操作者是停的人。
	EvRunStopped = "run.stopped"
	// EvRunSteered 是有人给在跑（或排队中）的 Agent 后台运行递了一段话（§13.6）：对象是运行的目标事项，
	// 载荷 {run_id, comment, item, executor, text, delivery}（delivery 为 sending 或 queued），操作者是递话的人。
	EvRunSteered = "run.steered"
	// EvRunSteerDelivered 是一次递话的结果：载荷 {run_id, comment, delivered, fault, detail, deferred, by}，操作者是内核。没送达不判运行失败。
	EvRunSteerDelivered = "run.steer_delivered"
	// EvRunReattached records an external Agent run reattached to its underlying session (§13.6):
	// object is the run's target item, payload {run_id, category, from}.
	EvRunReattached = "run.reattached"
	// EvDecisionRouted records a question settled by its ask class without the owner (§7.2, W29): a work-internal class
	// (resolved_via work) or a row the autonomy policy makes automatic (resolved_via autonomy, listed in Decided for you and
	// revertible with item.revert). It is an item event: the payload is the item snapshot (before is the pending question)
	// plus routed {class, choice, via, basis}.
	EvDecisionRouted = "decision.routed"
	// Flow lifecycle (§7.3, W29): the object is the flow item; turn events carry turn, no, gen, executor and key; payloads
	// carry only what changed.
	EvFlowStarted      = "flow.started"
	EvFlowTurnStarted  = "flow.turn_started"
	EvFlowTurnReported = "flow.turn_reported"
	EvFlowTurnEnded    = "flow.turn_ended"
	EvFlowWaiting      = "flow.waiting"
	EvFlowHandedBack   = "flow.handed_back"
	EvFlowViolation    = "flow.violation"
	EvFlowFinished     = "flow.finished"
	EvFlowPaused       = "flow.paused"
	EvFlowResumed      = "flow.resumed"
	EvFlowStopped      = "flow.stopped"
	EvFlowUpdated      = "flow.updated"
	EvFlowTimerFired   = "flow.timer_fired"
	EvFlowMigrated     = "flow.migrated"
	// EvFlowPlanSet records a plan materialized as plan units (§7.3): payload rev, units, edges, blob, digest.
	EvFlowPlanSet = "flow.plan_set"
	// EvFlowPlanAmended records a plan revision (§7.3): payload rev, base_rev, via (owner | work), by, ops (summary),
	// delta_blob, decision (the flow_plan_change question answered, when the owner applied one).
	EvFlowPlanAmended = "flow.plan_amended"
	// Effect permits (§7.2, W29): the object is the flow item; payload permit, effect, subject, version, via.
	EvPermitGranted = "permit.granted"
	EvPermitAsked   = "permit.asked"
	EvPermitDenied  = "permit.denied"
	EvPermitUsed    = "permit.used"
	EvPermitRevoked = "permit.revoked"
	// Source targets (§9.2, W29): the object is the source; payload target, status, code, fails (quarantined) or by
	// (restored: probe, owner).
	EvSourceTargetQuarantined = "source.target_quarantined"
	EvSourceTargetRestored    = "source.target_restored"
	// EvProposalSuppressed records a re-raised source event settled as ignored by a closure fingerprint (§9.3, W29): the
	// object is the source event; payload key, version, item.
	EvProposalSuppressed = "proposal.suppressed"
	EvSourceFailed       = "source.failed"
	EvImportCompleted    = "import.completed" // 只读的历史值：导入已取消（§7.1），不再写入；旧账本里的这类事件照常读出
	EvHealthAlert        = "health.alert"
	// EvAuthzSwitched 记权限模型第二版的一次性切换（§16.5）：撤了哪些授权单、清了哪些问题、写了哪一版策略。
	// 内部事件，不在 B.4 的对外稳定集合里。
	EvAuthzSwitched = "authz.switched"
	// 批量处理建议的审计（§7.2）：每次批量（含按批撤销）一条，对象是批次号，载荷记方式、动作、条数、理由与逐条结果。
	// 内部事件，不在 B.4 的对外稳定集合里。
	EvProposalBatchHandled = "proposal.batch_handled"
	EvProposalBatchUndone  = "proposal.batch_undone"

	// 登录审计（§14.13）：载荷不含口令。
	EvAuthLogin           = "auth.login"
	EvAuthLoginLocked     = "auth.login_locked"
	EvAuthPasswordChanged = "auth.password_changed"
	EvAuthSessionRevoked  = "auth.session_revoked"
)

// RegisteredEventTypes 是对外开放的稳定事件类型表，顺序同附录 B.4。
var RegisteredEventTypes = []string{
	EvItemCreated, EvItemUpdated, EvItemPhaseChanged, EvItemDeadlinePassed,
	EvDecisionRequested, EvDecisionResolved,
	EvDelegationCreated, EvDelegationReported,
	EvCommandRejected,
	EvMaterialRevised, EvMaterialRevisionProposed, EvGuidelineActivated,
	EvProjectUpdated, EvProjectAllowedExecutorsChanged,
	EvRuleModeChanged, EvAllowlistChanged, EvPolicyChanged, EvGrantIssued, EvGrantRevoked,
	EvAgentConfigured, EvAgentQueued, EvRunStarted, EvRunFinished, EvSourceFailed, EvHealthAlert,
	EvAuthLogin, EvAuthLoginLocked, EvAuthPasswordChanged, EvAuthSessionRevoked,
	EvItemProgressAdded, EvProposalAttached, EvImportCompleted,
	EvRunStopped, EvRunSteered, EvRunSteerDelivered, EvRunReattached,
	EvFlowStarted, EvFlowTurnStarted, EvFlowTurnReported, EvFlowTurnEnded, EvFlowWaiting, EvFlowHandedBack, EvFlowViolation,
	EvFlowFinished, EvFlowPaused, EvFlowResumed, EvFlowStopped, EvFlowUpdated, EvFlowTimerFired, EvFlowMigrated,
	EvFlowPlanSet, EvFlowPlanAmended,
	EvDecisionRouted,
	EvPermitGranted, EvPermitAsked, EvPermitDenied, EvPermitUsed, EvPermitRevoked,
	EvSourceTargetQuarantined, EvSourceTargetRestored, EvProposalSuppressed,
}

var registered = func() map[string]bool {
	m := make(map[string]bool, len(RegisteredEventTypes))
	for _, t := range RegisteredEventTypes {
		m[t] = true
	}
	return m
}()

// IsRegisteredEventType 判断事件类型是否对外开放（订阅只可见登记类型）。
func IsRegisteredEventType(t string) bool { return registered[t] }
