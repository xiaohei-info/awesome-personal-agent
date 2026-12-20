// 内核取值的前端镜像（界面设计 §10）：界面按这些 ID 查 vocab.ts 的显示名，ID 本身只在「显示原始值」里可见。
// 每组注明出处；ids.check.test.ts 读这些出处，内核里有而这里没有时失败。
// 这里可以比内核多（例如先放进另一个改动即将新增的取值），不能比内核少。

/** 事项阶段：kernel/domain/phase.go */
export const PHASE = ["proposed", "open", "waiting", "needs_input", "review", "done", "dropped"] as const;
/** 优先级：kernel/domain/item.go Priority* */
export const PRIORITY = ["low", "normal", "high", "urgent"] as const;
/** 事项类型：kernel/domain/item.go Kind*；routine 来自 packs/routine */
export const ITEM_KIND = ["task", "note", "commitment", "decision", "delegation", "brief", "routine", "goal", "goal_round", "flow_turn", "flow_unit", "interest"] as const;
/** 等待对象：kernel/domain/item.go Waiting* */
export const WAITING = ["human", "executor", "external", "time"] as const;
/** 事项关系：kernel/domain/item.go Rel* */
export const RELATION = ["relates", "parent", "blocks", "derived_from", "supersedes", "basis", "output", "minutes"] as const;
/** 项目状态：kernel/domain/entities.go ProjectStatus */
export const PROJECT_STATUS = ["active", "paused", "archived"] as const;
/** 投递类别：kernel/domain/entities.go DeliveryClass */
export const DELIVERY_CLASS = ["decision", "brief", "reminder", "health", "wake"] as const;
/** 投递状态：kernel/domain/entities.go DeliveryState */
export const DELIVERY_STATE = ["pending", "claimed", "delivered", "acknowledged", "fallback_web", "superseded"] as const;
/** 路由：kernel/delivery/delivery.go Route*；另有 channel:<渠道名>，见 vocab 的 channelRoute */
export const ROUTE = ["inject", "wake", "web"] as const;
/** 被压成只留未读的原因：kernel/delivery/disturb.go Suppressed* */
export const SUPPRESSED = ["daily_cap", "muted"] as const;
/** 运行类别：kernel/domain/entities.go RunCategory */
export const RUN_CATEGORY = ["judge", "generate", "task", "background", "source_batch", "source", "transform", "reader"] as const;
/** 运行状态：kernel/domain/entities.go RunState */
export const RUN_STATE = ["queued", "running", "succeeded", "failed", "timeout", "stopped", "interrupted"] as const;
/** 运行者（§13.6，内核按字面量比较，无常量） */
export const RUNNER = ["task", "main_session"] as const;
/** 拉起方式（§13.6；kernel/wake LaunchWake） */
export const LAUNCH = ["headless", "wake"] as const;
/** 回执结果：kernel/delegation/delegation.go Outcome* */
export const OUTCOME = ["progress", "done", "blocked"] as const;
/** 操作者类型与入口：kernel/domain/event.go ActorType、Via */
export const ACTOR_TYPE = ["human", "agent", "system"] as const;
export const VIA = ["web", "cli", "clock", "rule", "source", "ext"] as const;
/** 会话类型：kernel/domain/event.go Session* */
export const SESSION_KIND = ["direct", "group", "unknown"] as const;
/** 错误码：kernel/domain/errors.go Code。models_paused 由「暂停模型」改动新增；grant_required、import_* 是导入取消后只读的历史值（旧拒绝记录用） */
export const ERROR_CODE = [
  "invalid_request", "unauthenticated", "permission_denied", "web_only", "executor_not_allowed", "risk_screening_pending",
  "basis_required", "session_not_direct", "grant_required", "import_source_mismatch", "import_limit_exceeded", "not_found", "conflict", "login_locked", "internal", "models_paused", "fetch_failed",
  "reauth_required", "tier_closed",
] as const;
/** 错误码里只说了类别、要靠服务端 why 才说得清的：显示「类别：why」 */
export const GENERIC_ERROR: readonly string[] = ["invalid_request", "conflict", "internal"];

/** 来源类型：kernel/domain/entities.go SourceType */
/** "capture" is the retired chat capture: history only (§9.3). */
export const SOURCE_TYPE = ["pull", "script", "webhook", "capture"] as const;
/** 来源事件处置：kernel/domain/entities.go Disposition */
export const DISPOSITION = ["pending", "attached", "proposed", "ignored", "unjudged", "expired", "digest", "alerted", "reminded"] as const;
/** 来源处理线队列状态：kernel/domain/entities.go SourceEvent.Queue */
export const QUEUE_STATUS = ["queued", "running", "done"] as const;
/** 未判定原因：kernel/domain/entities.go Unjudged*。models_paused 由「暂停模型」改动新增 */
export const UNJUDGED_REASON = ["model_unavailable", "outbound_unset", "undecided", "restored", "models_paused", "process_failed"] as const;
/** 外发范围：kernel/sources/registry/outbound.go Scope* */
export const OUTBOUND_SCOPE = ["full", "excerpt", "meta", "none"] as const;
/** 积压放开的步骤（§9.3；Web 自己的流程，不是内核常量） */
export const BACKLOG_STEP = ["rules", "score", "bands", "rejudge", "restore"] as const;
/** 挂靠消息状态：kernel/sources/runner/runner.go Attach* */
export const ATTACH_STATE = ["pending", "forwarded", "processed", "handed_back", "released"] as const;

/** 运行权限档：kernel/policy/policy.go Perm* */
export const PERM = ["read", "edit", "full"] as const;
/** 材料写入策略：kernel/policy/policy.go Write* */
export const WRITE = ["direct", "proposed"] as const;
/** 静音范围：kernel/policy/policy.go Mute* */
export const MUTE_SCOPE = ["source", "project", "item", "all"] as const;
/** 端点位置：kernel/policy/policy.go Locality* */
export const LOCALITY = ["local", "external"] as const;
/** 判断协议：kernel/policy/policy.go Protocol*；对数概率换算的协议在 SPIKE-LOGPROB（§21.3）有结论前 Web 不提供，前端产物里不得出现它的名字（ACT-JDP-11）。 */
export const PROTOCOL = ["system-one", "probability-judgment/1"] as const;
/** 概率来源（§8.8；内核按字面量写入） */
export const PROB_SOURCE = ["native", "logprobs", "self_reported"] as const;

/** 凭据种类：kernel/auth/auth.go Kind */
export const CRED_KIND = ["observer", "worker", "delegate", "ext", "webhook"] as const;
/** 执行者种类：kernel/executors/executors.go Kind* */
export const EXECUTOR_KIND = ["native-subagent", "external-cli", "remote-agent", "human"] as const;

/** 规则模式：kernel/rules/rules.go Mode* */
export const RULE_MODE = ["off", "observe", "auto"] as const;
/** 规则组：kernel/packs/pack.go 的 yaml 键 */
export const RULE_GROUP = ["clock_rules", "event_rules"] as const;
/** 规则类别（§14.8，由加载器推定） */
export const RULE_CLASS = ["reminder", "action"] as const;

/** 判断用途与内置模板：kernel/agents/direct/judge.go builtinUse（模板 → 用途） */
export const JUDGE_USE = ["inbound_screen", "inbound_urgent", "capture_prescreen", "risk_screen", "delivery_defer", "followup_defer"] as const;
export const JUDGE_TEMPLATE = ["triage-screen", "triage-urgent", "capture-prescreen", "web-only-screening", "delivery-defer", "follow-up-defer"] as const;
/** 判断后端、定案者、逐级结果：kernel/judgment/record/record.go */
export const JUDGE_BACKEND = ["classifier", "chat"] as const;
export const DECIDED_BY = ["classifier", "chat", "default"] as const;
export const LEVEL_OUTCOME = ["decided", "uncertain", "error", "skipped"] as const;
/** 抽检结论：kernel/judgment/spotcheck/spotcheck.go */
export const SPOT_RESULT = ["should_see", "correct"] as const;

/** 健康信号：api/health/health.go 的 sig(...) */
export const HEALTH_SIGNAL = [
  "source_failures", "outcall", "delivery_backlog", "chain_trips", "agentsmd_drift", "pack_rejections", "model_unavailable",
  "unjudged_backlog", "rule_fallbacks", "receipt_failures", "other_alerts", "stalled_delegations", "clock_lag",
] as const;
/** 自检项：kernel/doctor/report.go Order */
export const DOCTOR_CHECK = ["data_dir", "config", "tier", "model_endpoint", "sources", "packs", "host_plugin", "overlaps", "channels", "secrets", "connections", "authz"] as const;
/** 自检结论的机器码：kernel/doctor/codes.go Code*（Check.code、Detail.code、data.problems） */
export const DOCTOR_CODE = [
  "ok", "not_configured", "no_client", "unreachable", "timeout", "unauthorized", "protocol_error", "self_reported", "invalid_request",
  "no_answer", "region_unavailable",
  "skipped", "ledger_unreadable", "ledger_schema_differs", "facts_unreadable",
  "data_dir_ok", "data_dir_no_backup", "data_dir_missing", "data_dir_permissions", "ledger_missing", "ledger_damaged", "ledger_too_new", "ledger_migrate",
  "config_ok", "config_invalid", "config_exposed", "host_file_invalid",
  "tier_paused", "tier_kernel_only", "tier_no_host", "tier_full",
  "authz_switched", "authz_not_switched",
  "models_paused", "models_none", "models_ok", "models_failing",
  "sources_none", "sources_ok", "sources_attention", "sources_restored_missing",
  "source_ok", "source_command_missing", "source_outbound_unset", "source_outbound_full", "source_last_failed", "source_tool_timeout",
  "source_tool_version", "source_tool_missing", "source_tool_config", "source_tool_failed", "source_creds_missing", "source_webhook_key_missing",
  "packs_no_loader", "packs_ok", "packs_rejected", "pack_rejected",
  "host_none", "host_ok", "host_attention", "host_ready", "host_ready_no_selfcheck", "host_headless_missing", "host_selfcheck_failed",
  "host_hook_missing", "host_key_missing", "host_key_file_missing", "host_key_wrong_agent", "host_plugins_current", "host_plugins_stale",
  "overlaps_skipped", "overlaps_none", "overlaps_found", "overlap",
  "channels_none", "channels_ok", "channels_backlog", "channel_ok", "channel_backlog", "channel_orphan", "export_ok",
  "secrets_none", "secrets_ok", "secrets_key_missing", "secrets_key_mode", "secrets_unreadable",
  "connections_none", "connections_ok", "connections_problem", "connection_ok", "connection_problem", "connection_disabled",
] as const;
export type DoctorCode = (typeof DOCTOR_CODE)[number];

/** 内核生成的问题的类别码：kernel/domain/notice.go AskCode（Ask.code，设计 §6.3）。没有 code 的问题是旧格式，照原文显示。 */
export const ASK_CODE = [
  "task_incomplete", "task_refused", "background_incomplete", "background_refused", "resume_refused", "rule_action_failed",
  "source_auth_failed", "guideline_no_executor", "agentsmd_drift", "hosted_missing", "followup_rounds_used",
  // 流程推进器交回本人与本人定的待决（kernel/domain/flow.go，W29）；只有 flow_violation 与红线类别的 flow_decision 只限本人回答（决定 159）
  "flow_budget_exhausted", "flow_idle", "flow_not_converging", "flow_wait_timeout", "flow_no_report", "flow_run_failed", "flow_violation",
  "flow_step_failed", "flow_decision", "flow_plan_change",
  // 按证据结案、自治约定留给本人定（owner.close，W29）
  "close_evidence",
  // 只见于历史：目标迁成流程前在问的去留问题（迁移时转待验收）
  "goal_wrap_up",
] as const;
export type AskCode = (typeof ASK_CODE)[number];
/** 运行故障的类别码：kernel/domain/notice.go RunFaultCode（Run.fault，设计 §6.11）。运行故障是事件，不是问题。 */
export const RUN_FAULT = ["start_failed", "exec_denied", "exec_not_found", "exit_nonzero", "killed", "timeout", "lost", "interrupted", "unreachable", "capacity", "no_result"] as const;
export type RunFault = (typeof RUN_FAULT)[number];
/** 动作没能完成的类别码：kernel/domain/notice.go NoticeCode（other_alerts 的 notices，设计 §6.14 第 20 条、§15.2）。 */
export const NOTICE_CODE = ["task_refused", "background_refused", "resume_refused", "model_unset", "models_paused", "outbound_blocked", "chain_tripped", "action_rejected", "action_failed",
  "feed_drain_stopped", "feed_research_unable", "feed_result_invalid", "interests_unchecked"] as const;
export type NoticeCode = (typeof NOTICE_CODE)[number];
/** Rejection reasons: kernel/domain/errors.go Reason* (the reason of error bodies and rejection records): authorization (design §14.3; reauth_required means a Web session has not re-entered the password for a hard-line command), chain depth (§14.9) and another object on the owner's item (§9.4). */
export const REJECT_REASON = ["hard_line", "reauth_required", "tier_closed", "out_of_scope", "chain_depth_exceeded", "distinct_object", "engine_owned",
  // 自治约定（§7.2、§14.3，决定 138）：只限本人回答（authz.ReasonPersonOnly）、缺类别（decisions.ReasonClassRequired）、Agent 放宽一行
  "person_only", "class_required", "autonomy_loosen",
  // 兴趣建议的写入校验（§6.3、§9.3，W30）：名额满、命中屏蔽话题、同名兴趣、依据不足
  "slots_full", "excluded_topic", "duplicate_interest", "evidence_insufficient"] as const;
/** 问题类别：kernel/domain/askclass.go AskClass（§7.2）。前 5 个是工作内类别，后 16 个是自治约定的行（6 个替我拍板、10 个对外效果）。 */
export const ASK_CLASS = [
  "work.fix", "work.approach", "work.retry", "work.nit", "work.routine",
  "owner.accept.review", "owner.accept.proposal", "owner.accept.result", "owner.close", "owner.scope", "owner.tradeoff",
  "push_branch", "merge_own", "merge_external", "deploy", "release", "notify_external", "send_as_owner", "config_change", "delete_data", "spend",
] as const;
export type AskClass = (typeof ASK_CLASS)[number];
/** 自治约定的两组行，按面板顺序。 */
export const DECISION_ROWS = ASK_CLASS.slice(5, 11);
export const EFFECT_ROWS = ASK_CLASS.slice(11);
export const REAUTH = "reauth_required";
/** api/core ReasonCSRFInvalid：手里的 CSRF 令牌过时 */
export const CSRF_INVALID = "csrf_invalid";
/** 权限卡的十组：kernel/policy/card.go Group*（设计 §14.3），按卡上的顺序 */
export const PERMISSION_GROUP = ["view", "organize", "source_events", "decide", "rules", "connect", "outbound", "channels", "agents", "purge"] as const;
export type PermissionGroup = (typeof PERMISSION_GROUP)[number];
/** 后果较大的五组：折叠在「更多权限」里，开放时选有效期；物理删除没有「一直」 */
export const GRAVE_GROUP: readonly PermissionGroup[] = ["connect", "outbound", "channels", "agents", "purge"];
/** 改不了的规则：api/settings/exec/limits.go fixedRules（设计 §14.5） */
export const FIXED_RULE = ["runs_not_captured", "done_needs_evidence", "same_account_host"] as const;
/** 规矩改动撤不回的原因：kernel/why/rulechanges.go Revert* */
export const REVERT_WHY = ["run_started", "data_purged", "superseded", "not_revertible"] as const;
/** 旧模型授权单不可用的细分原因（只读历史值） */
export const GRANT_REASON = ["grant_screening_pending", "grant_risk_ceiling", "grant_not_for_background", "untrusted_origin", "untrusted_trigger"] as const;

/** 对外事件类型：kernel/domain/event.go Ev*（附录 B.4）；import.completed 是导入取消后只读的历史值 */
export const EVENT = [
  "item.created", "item.updated", "item.phase_changed", "item.deadline_passed", "item.progress_added", "proposal.attached", "import.completed",
  "decision.requested", "decision.resolved", "delegation.created", "delegation.reported", "command.rejected",
  "material.revised", "material.revision_proposed", "guideline.activated", "project.updated", "project.allowed_executors_changed",
  "rule.mode_changed", "allowlist.changed", "policy.changed", "grant.issued", "grant.revoked", "agent.configured", "agent.queued", "run.started", "run.finished", "run.stopped", "run.steered", "run.steer_delivered", "run.reattached", "decision.routed",
  "flow.started", "flow.turn_started", "flow.turn_reported", "flow.turn_ended", "flow.waiting", "flow.handed_back", "flow.violation", "flow.finished",
  "flow.paused", "flow.resumed", "flow.stopped", "flow.updated", "flow.timer_fired", "flow.migrated", "flow.plan_set", "flow.plan_amended",
  "permit.granted", "permit.asked", "permit.denied", "permit.used", "permit.revoked",
  "source.target_quarantined", "source.target_restored", "proposal.suppressed",
  "source.failed", "health.alert", "inbound.capture_failed", "auth.login", "auth.login_locked", "auth.password_changed", "auth.session_revoked", "authz.switched", "proposal.batch_handled", "proposal.batch_undone",
] as const;
/** 内部审计事件类型（各模块写入，不在对外清单里；查不到的显示原值） */
export const EVENT_INTERNAL = [
  "rule.observed", "rule.fired", "rule.timer_created", "inbound.disposed", "inbound.requeued", "inbound.captured", "instance.created",
  "instance.updated", "instance.toggled", "instance.fired", "item.start_requested", "material.revision_rejected", "material.revision_summarized",
  "followmsg.attached", "followmsg.processed", "followmsg.handed_back", "followmsg.released", "executor.declared",
  "executor.confirmed", "executor.rejected", "executor.disabled", "executor.enabled", "executor.migrated", "executor.changed", "executor.removed", "source.registered", "source.updated",
  "source.enabled", "source.disabled", "source.renamed", "item.deleted", "run.credential_exchanged", "timer.fired", "credential.assigned", "credential.scope_changed", "credential.scopes_migrated",
  "agents_md.rendered", "background.launched", "background.refused", "background.skipped", "delegation.dispatched", "delegation.dispatch_updated", "executor.enrolled", "followup.deferred", "followup.reminded", "inbound.spot_reviewed", "purge.executed", "resume.launched", "resume.refused", "resume.session_lost", "rule.skipped", "wake.lease_opened", "wake.lease_released", "source.replay_requested", "source.pull_requested", "source.webhook_key_created", "source.webhook_key_revoked", "source.webhook_key_rotated", "source.content_purged", "source.attachment_fetched", "retention.changed", "retention.swept",
  "connection.created", "connection.configured", "connection.enabled", "connection.disabled", "connection.renamed", "connection.removed",
  "delivery.read", "delivery.unread",
] as const;

// 以下是开放集合：能力包可以扩展，词表只登记内置的，查不到时显示原值。
/** 材料 kind（内置写入策略见 kernel/policy/policy.go Default） */
export const MATERIAL_KIND = ["minutes", "reference", "worknote", "requirement", "design", "guideline"] as const;
/** 内置能力包：packs/ 下各目录 */
export const PACK = ["brief", "review", "routine", "flow", "follow-up", "decision-card", "background-run", "guideline-draft", "agents-md", "inbound-triage", "feed", "review-eval"] as const;
/** 内置规则，按 包名/规则 id：packs/<包名>/pack.yaml */
export const BUILTIN_RULE = [
  "follow-up/follow-up-interval", "follow-up/stale-check", "brief/scheduled-brief", "review/scheduled-review",
  "routine/scheduled-routine", "guideline-draft/guideline-check", "feed/scheduled-feed", "review-eval/scheduled-review-eval",
] as const;
/** 视图字段（附录 C.8，packs/<包名>/views） */
export const VIEW_FIELD = ["title", "project", "created_at", "updated_at", "phase", "summary", "tag", "tags", "deadline", "planned_for", "priority", "spec.period", "spec.result"] as const;
/** 内置判断模板在能力包里声明的不确定带起始值（packs/<包>/prompts/<模板>.md 的 band，§8.9）；缺的一端按 0 或 1。
 * 筛选门槛页拖线的起点；本人在 Web 覆盖过的以策略为准。ids.check 对照包文件防漂移。 */
export const PACK_BAND: Record<string, { low?: number; high?: number }> = {
  "triage-screen": { low: 0.22, high: 0.55 },
  "triage-urgent": { low: 0.2, high: 0.55 },
  "web-only-screening": { low: 0.2 },
};
