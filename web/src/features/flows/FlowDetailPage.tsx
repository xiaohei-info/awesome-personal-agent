import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useLocation, useParams, useSearchParams } from "react-router-dom";
import { ErrorNote } from "../../app/errors";
import { flowRelated } from "../../app/flows";
import { locale, useLang, useT } from "../../app/i18n";
import { useRunLiveness, type RunLiveness } from "../../app/liveness";
import { useNames } from "../../app/names";
import { LEDGER_EVENT } from "../../app/running";
import { useSession } from "../../app/session";
import { Disclosure, EmptyState, LongText, Skeleton, StatusIcon, statusOf } from "../../app/ui";
import { modelName } from "../executors/RunBits";
import { FlowControlPanel } from "./FlowControlPanel";
import { getSavedOverviewSearch, UnitProgressBar } from "./FlowsOverviewPage";
import { ObligationList } from "./ObligationList";
import { PlanList } from "./PlanList";
import { buildTimeline, computeStepStates, computeUnitSteps, elapsed, type TimelineEntry } from "./steps";
import { strings } from "./strings";
import type { FlowView, UnitView } from "./types";
import "./flows.css";

export function FlowDetailPage() {
  const { id } = useParams<{ id: string }>();
  const [searchParams, setSearchParams] = useSearchParams();
  const t = useT(strings);
  const lang = useLang();
  const { api } = useSession();
  const location = useLocation();
  const projectName = useNames("project");
  const executorName = useNames("executor");

  const [view, setView] = useState<FlowView | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const [selectedUnitId, setSelectedUnitId] = useState<string | null>(null);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [showPendingUnits, setShowPendingUnits] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const loadingRef = useRef(false);
  const dirtyRef = useRef(false);
  const mountedRef = useRef(true);
  const activeIdRef = useRef(id);
  activeIdRef.current = id;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    if (!id) return;
    if (loadingRef.current) {
      dirtyRef.current = true;
      return;
    }
    loadingRef.current = true;
    try {
      do {
        dirtyRef.current = false;
        const targetId = activeIdRef.current;
        if (!targetId) break;
        try {
          const next = await api.get<FlowView>("/flows/" + encodeURIComponent(targetId));
          if (mountedRef.current && activeIdRef.current === targetId) {
            setView(next);
            setErr(null);
          }
        } catch (e) {
          if (mountedRef.current && activeIdRef.current === targetId) setErr(e);
        }
      } while (dirtyRef.current && mountedRef.current);
    } finally {
      loadingRef.current = false;
    }
  }, [api, id]);

  useEffect(() => {
    setView(null);
    setSelectedUnitId(null);
    setDrawerOpen(false);
    void load();
  }, [load]);

  // Real-time sync from the single GET /v1/events long-poll (no separate polling timer).
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const onLedger = (e: Event) => {
      const types = ((e as CustomEvent<string[]>).detail ?? []) as string[];
      if (!flowRelated(types)) return;
      clearTimeout(timer);
      timer = setTimeout(() => void load(), 300);
    };
    const onVisible = () => {
      if (document.visibilityState === "visible") void load();
    };
    window.addEventListener(LEDGER_EVENT, onLedger);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      clearTimeout(timer);
      window.removeEventListener(LEDGER_EVENT, onLedger);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [load]);

  // Update relative elapsed strings every minute without hitting any API.
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 60_000);
    return () => window.clearInterval(timer);
  }, []);

  // Close mobile drawer on Escape.
  useEffect(() => {
    if (!drawerOpen) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setDrawerOpen(false);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [drawerOpen]);

  // Gather running run IDs (top-level flow + running unit subflows) for one shared liveness probe (#705).
  // Queued runs return unsupported from /runs/liveness and must not be probed until running (B1).
  const activeRunIds = useMemo(() => {
    if (!view) return [];
    const ids: string[] = [];
    if (view.current_run?.id && view.current_run.state === "running") {
      ids.push(view.current_run.id);
    }
    for (const u of view.units ?? []) {
      if (u.run?.id && u.run.state === "running") {
        ids.push(u.run.id);
      }
    }
    return ids;
  }, [view]);

  const { runs: liveness, silentAfterSec } = useRunLiveness(activeRunIds);

  // Auto-select the most urgent started unit (must have an item) when units exist and the user hasn't picked one yet.
  const selectedUnit = useMemo<UnitView | null>(() => {
    if (!view || view.units.length === 0) return null;
    const started = view.units.filter((u) => Boolean(u.item));
    if (started.length === 0) return null;
    if (selectedUnitId) {
      const picked = started.find((u) => u.id === selectedUnitId);
      if (picked) return picked;
    }
    const silentUnit = started.find((u) => u.run?.id && liveness[u.run.id]?.silent);
    if (silentUnit) return silentUnit;
    const needsUnit = started.find((u) => u.state === "running" && (u.phase === "needs_input" || u.phase === "review"));
    if (needsUnit) return needsUnit;
    const runningUnit = started.find((u) => u.state === "running");
    if (runningUnit) return runningUnit;
    return null;
  }, [view, selectedUnitId, liveness]);

  const stepStates = useMemo(() => (view ? computeStepStates(view) : []), [view]);
  const timeline = useMemo(() => (view ? buildTimeline(view, stepStates) : []), [view, stepStates]);

  const backTo = (location.state as { from?: string } | null)?.from || ("/flows" + getSavedOverviewSearch());

  if (!view && err != null) {
    return (
      <main>
        <Link className="flow-back" to={backTo} state={{ restoreScroll: true }}>
          ← {t.back}
        </Link>
        <ErrorNote error={err} />
      </main>
    );
  }
  if (!view) {
    return (
      <main>
        <Skeleton label={t.loading} />
      </main>
    );
  }

  const f = view.flow;
  const playbookLabel = f.playbook ? (t.playbooks[f.playbook] ?? f.playbook) : "";
  const silentUnitCount = view.units.filter((u) => u.run?.id && liveness[u.run.id]?.silent).length;
  const flowSilent = Boolean(view.current_run?.id && liveness[view.current_run.id]?.silent);
  const hasAlert = silentUnitCount > 0 || flowSilent || !view.guaranteed || view.phase === "needs_input";
  const hasPlanTab = Boolean(
    f.graph?.steps.some((s) => Boolean(s.expand)) || f.state.plan || view.units.length > 0 || searchParams.get("tab") === "plan",
  );
  const activeTab = hasPlanTab && searchParams.get("tab") === "plan" ? "plan" : "activity";
  const setTab = (tab: "activity" | "plan") => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      if (tab === "plan") next.set("tab", "plan");
      else {
        next.delete("tab");
        next.delete("peek");
      }
      return next;
    }, { replace: true });
  };
  const ended = view.phase === "done" || view.phase === "dropped";

  const onSelectUnit = (u: UnitView) => {
    if (!u.item) return;
    setSelectedUnitId(u.id);
    if (typeof window !== "undefined" && window.matchMedia?.("(max-width: 960px)").matches) {
      setDrawerOpen(true);
    }
  };
  const when = (iso?: string) => (iso ? new Date(iso).toLocaleString(locale()) : "");

  return (
    <main>
      <Link className="flow-back" to={backTo} state={{ restoreScroll: true }}>
        ← {t.back}
      </Link>

      <h1>{view.title}</h1>

      <div className="flow-detail-meta">
        {view.project && <span>{projectName(view.project)}</span>}
        <span>
          {playbookLabel
            ? t.byPlaybook(playbookLabel)
            : f.coordinator
              ? t.byCoordinator(executorName(f.coordinator))
              : t.coordinatorPlaybook}
        </span>
        {silentUnitCount > 0 && <span className="badge bad">{t.silentUnitsTag(silentUnitCount)}</span>}
        {flowSilent && <span className="badge bad">{t.silentFlowTag}</span>}
        {!view.guaranteed && view.phase !== "done" && view.phase !== "dropped" && (
          <span className="badge bad">{t.unguaranteedAlert}</span>
        )}
        {view.subjects.length > 0 && (
          <span className="sub">
            {t.tracking} {view.subjects.join("、")}
          </span>
        )}
        {f.until && (
          <span className="sub">
            {t.untilLabel}：{f.until}
          </span>
        )}
        {f.cadence && (
          <span className="sub">
            {t.cadenceLabel} {f.cadence}
            {view.next_period ? ` · ${t.nextPeriodLabel} ${when(view.next_period)}` : ""}
          </span>
        )}
        {f.budget.deadline && (
          <span className="sub">
            {t.deadlineLabel} {when(f.budget.deadline)}
          </span>
        )}
      </div>

      {(view.roles?.length ?? 0) > 0 && (
        <Disclosure className="flow-roles" summary={t.rolesTitle}>
          <ul className="sub-list">
            {view.roles!.map((r) => (
              <li key={`${r.role}@${r.complexity ?? ""}`}>
                <code>{r.role}</code>
                {r.complexity && <> <span className="badge plain">{t.complexity[r.complexity] ?? r.complexity}</span></>}
                {" "}
                {[r.executor ?? []].flat(2).map(executorName).join("、") || t.roleUnbound}
                {r.model && ` · ${modelName(r.model)}`}
                {r.thinking && ` · ${t.thinkingLabel} ${r.thinking}`}
              </li>
            ))}
          </ul>
        </Disclosure>
      )}

      {/* 4-state horizontal step bar with arrows */}
      {stepStates.length > 0 && (
        <div className="flow-stepper-box">
          <ol className="flow-stepper" aria-label={t.stepsLabel}>
            {stepStates.map((st, idx) => (
              <li key={st.step.id} className="flow-step-item">
                {idx > 0 && (
                  <span className="flow-step-arrow" aria-hidden="true">
                    →
                  </span>
                )}
                <span
                  className="flow-step-pill"
                  data-status={st.status}
                  data-healthy={!hasAlert ? "true" : undefined}
                  aria-current={st.status === "current" ? "step" : undefined}
                  title={st.skipReason ? t.skipReason[st.skipReason] : undefined}
                >
                  <span aria-hidden="true">
                    {st.status === "done" ? "✓" : st.status === "skipped" ? "⊘" : st.status === "current" ? "●" : "○"}
                  </span>
                  <span>{t.steps[st.step.id] ?? st.step.id}</span>
                </span>
              </li>
            ))}
          </ol>
          <div className="flow-step-legend" aria-hidden="true">
            <span>✓ {t.stepStatus.done}</span>
            <span>⊘ {t.stepStatus.skipped}</span>
            <span>● {t.stepStatus.current}</span>
            <span>○ {t.stepStatus.pending}</span>
          </div>
        </div>
      )}

      {/* Activity / Plan tabs for flows with a plan */}
      {hasPlanTab && (
        <div className="flows-pills flow-detail-tabs" role="tablist">
          <button type="button" role="tab" aria-selected={activeTab === "activity"} onClick={() => setTab("activity")}>
            {t.tabActivity}
          </button>
          <button type="button" role="tab" aria-selected={activeTab === "plan"} onClick={() => setTab("plan")}>
            {t.tabPlan}
          </button>
        </div>
      )}

      {activeTab === "plan" ? (
        <PlanList
          flowId={view.id}
          ended={ended}
          refreshKey={`${view.updated_at ?? ""}:${f.state.plan?.rev ?? 0}`}
          onChanged={load}
        />
      ) : (
        /* Desktop 2-column split / Mobile single column */
        <div className="flow-split">
          <section className="flow-main" aria-label={t.timelineTitle}>
            <div className="flow-timeline-head">
              <h2>{t.timelineTitle}</h2>
              <span className="sub">{t.timelineSub}</span>
            </div>

            {timeline.length === 0 ? (
              <EmptyState title={t.noTurns} />
            ) : (
              <ol className="flow-timeline">
                {timeline.map((entry, idx) => (
                  <TimelineNode
                    key={entry.key}
                    index={idx + 1}
                    entry={entry}
                    view={view}
                    liveness={liveness}
                    now={now}
                    lang={lang}
                    executorName={executorName}
                    selectedUnitId={selectedUnit?.id ?? null}
                    onSelectUnit={onSelectUnit}
                    showPendingUnits={showPendingUnits}
                    onTogglePending={() => setShowPendingUnits((v) => !v)}
                    hasAlert={hasAlert}
                  />
                ))}
              </ol>
            )}
          </section>

          {/* Desktop sticky right control panel */}
          <aside className="flow-side">
            <FlowControlPanel
              view={view}
              selectedUnit={selectedUnit}
              liveness={liveness}
              silentAfterSec={silentAfterSec}
              now={now}
              onChanged={load}
            />
          </aside>
        </div>
      )}

      {/* Mobile sticky trigger for the bottom drawer */}
      <div className="flow-mobile-trigger">
        <button type="button" className="primary" onClick={() => setDrawerOpen(true)}>
          {selectedUnit ? `${t.openControls} · ${selectedUnit.id}` : t.openControls}
        </button>
      </div>

      {/* Mobile bottom drawer (Mockup 3) */}
      {drawerOpen && (
        <div
          className="flow-drawer-backdrop"
          role="dialog"
          aria-modal="true"
          aria-label={t.openControls}
          onClick={(e) => {
            if (e.target === e.currentTarget) setDrawerOpen(false);
          }}
        >
          <div className="flow-drawer">
            <div className="flow-drawer-handle" aria-hidden="true" />
            <FlowControlPanel
              view={view}
              selectedUnit={selectedUnit}
              liveness={liveness}
              silentAfterSec={silentAfterSec}
              now={now}
              onChanged={load}
              onClose={() => setDrawerOpen(false)}
              mobile
            />
          </div>
        </div>
      )}

      {err != null && <ErrorNote error={err} />}
    </main>
  );
}

interface NodeProps {
  index: number;
  entry: TimelineEntry;
  view: FlowView;
  liveness: Record<string, RunLiveness>;
  now: number;
  lang: "zh" | "en";
  executorName: (id?: string | null) => string;
  selectedUnitId: string | null;
  onSelectUnit: (u: UnitView) => void;
  showPendingUnits: boolean;
  onTogglePending: () => void;
  hasAlert: boolean;
}

function TimelineNode({
  index,
  entry,
  view,
  liveness,
  now,
  lang,
  executorName,
  selectedUnitId,
  onSelectUnit,
  showPendingUnits,
  onTogglePending,
  hasAlert,
}: NodeProps) {
  const t = useT(strings);

  if (entry.kind === "turn") {
    const tv = entry.turn;
    const stepName = t.steps[entry.stepId] ?? entry.stepId;
    const tone = entry.isCurrent ? (hasAlert ? "current" : "current-ok") : tv.phase === "done" ? "ok" : "";
    const duration = tv.updated_at && tv.created_at && (tv.phase === "done" || tv.phase === "dropped")
      ? elapsed(tv.created_at, Date.parse(tv.updated_at), lang)
      : entry.isCurrent
        ? t.ranFor(elapsed(tv.created_at, now, lang))
        : "";

    return (
      <li className="flow-node">
        <span className="flow-node-num" data-tone={tone} aria-hidden="true">
          {index}
        </span>
        <div className="flow-node-body">
          <div className="flow-node-head">
            <b>{stepName}</b>
            <span className="sub">{tv.history ? t.historyRound : t.turnNo(tv.no)}</span>
            {tv.executor && <span className="sub">· {executorName(tv.executor)}</span>}
            {duration && <span className="sub">· {duration}</span>}
            {tv.older && <span className="badge plain">{t.earlierRound}</span>}
            {tv.phase === "dropped" && <span className="badge plain">{t.turnDroppedBadge}</span>}
          </div>
          <div className={"flow-card-box" + (tv.older || tv.phase === "dropped" ? " older" : "")}>
            <div>
              {tv.conclusion && <b>{t.conclusion[tv.conclusion] ?? tv.conclusion}：</b>}
              {tv.summary ? (
                <LongText source={tv.summary} lines={3} />
              ) : (
                <span className="sub">
                  {tv.phase === "open" ? t.expandRunning : tv.phase === "dropped" ? t.turnDroppedHint : ""}
                </span>
              )}
            </div>
            {(((tv.assumptions?.length ?? 0) > 0 || tv.rollback || tv.verification || (tv.evidence?.length ?? 0) > 0) || !tv.history) && (
              <div className="flow-note-row">
                {(tv.assumptions?.length ?? 0) > 0 && (
                  <Disclosure summary={<span className="badge plain">{t.assumptionsBtn(tv.assumptions!.length)}</span>}>
                    <ul className="sub-list">
                      {tv.assumptions!.map((a, i) => (
                        <li key={i}>{a}</li>
                      ))}
                    </ul>
                  </Disclosure>
                )}
                {tv.rollback && (
                  <Disclosure summary={<span className="badge plain">{t.rollbackBtn}</span>}>
                    <LongText source={tv.rollback} lines={4} />
                  </Disclosure>
                )}
                {tv.verification && (
                  <span className="badge ok plain" title={tv.verification}>
                    {t.verifiedTag}
                  </span>
                )}
                {(tv.evidence?.length ?? 0) > 0 && (
                  <Disclosure summary={<span className="badge plain">{t.evidenceBtn(tv.evidence!.length)}</span>}>
                    <ul className="sub-list">
                      {tv.evidence!.map((ev, i) => (
                        <li key={i}><code>{ev}</code></li>
                      ))}
                    </ul>
                  </Disclosure>
                )}
                {!tv.history && (
                  <Disclosure lazy summary={<span className="badge plain">{t.obligationsBtn}</span>}>
                    <ObligationList turnId={tv.id} />
                  </Disclosure>
                )}
              </div>
            )}
          </div>
        </div>
      </li>
    );
  }

  if (entry.kind === "gate") {
    const stepName = t.steps[entry.step.id] ?? entry.step.id;
    const ch = view.flow.state.source_change ?? view.flow.state.change;
    let explanation: string;
    if (entry.step.gate === "small_change") {
      if (entry.result === "pass") {
        explanation = ch ? t.gateSmallChangeSmall(ch.files, ch.additions, ch.deletions) : t.gateSmallChangeSmallPlain;
      } else {
        explanation = ch ? t.gateSmallChangeLarge(ch.files, ch.additions, ch.deletions) : t.gateSmallChangeLargePlain;
      }
    } else if (entry.step.gate === "findings_clear") {
      explanation = entry.result === "pass" ? t.gateFindingsClearPass : t.gateFindingsClearFail(view.flow.state.review?.open ?? 1);
    } else {
      explanation = entry.result === "pass" ? t.gateGenericPass : t.gateGenericFail;
    }

    return (
      <li className="flow-node">
        <span className="flow-node-num" data-tone="ok" aria-hidden="true">
          {index}
        </span>
        <div className="flow-node-body">
          <div className="flow-node-head">
            <b>{stepName}</b>
            <span className="sub">{t.stepAutoCheck}</span>
          </div>
          <div className="flow-card-box">
            <p style={{ margin: 0 }}>{explanation}</p>
            {entry.skippedSteps.map((sk) => (
              <div key={sk.id} className="flow-skip-note">
                ⊘ <b>{t.steps[sk.id] ?? sk.id}</b> · {t.stepSkippedBadge}：{t.skipReason[sk.reason]}
              </div>
            ))}
          </div>
        </div>
      </li>
    );
  }

  if (entry.kind === "expand") {
    const stepName = t.steps[entry.step.id] ?? entry.step.id;
    const units = entry.units;
    const doneCount = units.filter((u) => u.state === "done").length;
    const runningList = units.filter((u) => u.state === "running");
    const needsCount = runningList.filter((u) => u.phase === "needs_input" || u.phase === "review").length;
    const activeCount = runningList.length - needsCount;
    const pendingUnits = units.filter((u) => u.state === "pending");
    const visibleUnits = pendingUnits.length >= 2 && !showPendingUnits ? units.filter((u) => u.state !== "pending") : units;
    // Order units: silent -> needs_you -> running -> done -> pending
    const rank = (u: UnitView) => {
      if (u.run?.id && liveness[u.run.id]?.silent) return 0;
      if (u.state === "running" && (u.phase === "needs_input" || u.phase === "review")) return 1;
      if (u.state === "running") return 2;
      if (u.state === "done") return 3;
      return 4;
    };
    const orderedUnits = [...visibleUnits].sort((a, b) => rank(a) - rank(b));

    return (
      <li className="flow-node">
        <span className="flow-node-num" data-tone={entry.status === "current" ? (hasAlert ? "current" : "current-ok") : "ok"} aria-hidden="true">
          {index}
        </span>
        <div className="flow-node-body">
          <div className="flow-node-head">
            <b>{stepName}</b>
            <span className="sub">
              {t.expandHead(units.length)} · {entry.status === "done" ? t.expandDone : t.expandRunning}（
              <span className="flow-hint-desktop">{t.expandHint}</span>
              <span className="flow-hint-mobile">{t.expandHintMobile}</span>）
            </span>
          </div>
          <div className="flow-card-box">
            <div className="flow-units-summary">
              <span>
                <b>{t.unitTotal(units.length)}</b>
                {doneCount > 0 ? ` · ${t.unitDone(doneCount)}` : ""}
                {activeCount > 0 ? ` · ${t.unitRunning(activeCount)}` : ""}
                {needsCount > 0 ? ` · ${t.unitNeedsYou(needsCount)}` : ""}
                {pendingUnits.length > 0 ? ` · ${t.unitPending(pendingUnits.length)}` : ""}
              </span>
            </div>
            <UnitProgressBar total={units.length} done={doneCount} running={activeCount} needs={needsCount} />

            <ul className="flow-unit-list" aria-label={stepName}>
              {orderedUnits.map((u) => {
                const uLive = u.run?.id ? liveness[u.run.id] : undefined;
                const uSilent = Boolean(uLive?.silent);
                const miniSteps = computeUnitSteps(u);
                const uNeeds = u.state === "running" && (u.phase === "needs_input" || u.phase === "review");
                const selectable = Boolean(u.item);
                const body = (
                  <>
                    <div className="flow-unit-top">
                      <span className="flow-unit-name">
                        <StatusIcon status={statusOf(u.phase ?? (u.state === "done" ? "done" : u.state === "running" ? "open" : "waiting"))} />
                        <span>{u.id} {u.title}</span>
                      </span>
                      {miniSteps.length > 0 && u.state === "running" ? (
                        <span className="flow-mini-steps">
                          {miniSteps.map((ms, i) => (
                            <span key={ms.id}>
                              {i > 0 ? " → " : ""}
                              <span className={ms.status === "done" ? "done" : ms.status === "current" ? (uSilent ? "current" : "current-ok") : ""}>
                                {ms.status === "done" ? "✓" : ms.status === "current" ? "●" : "○"}{t.steps[ms.id] ?? ms.id}
                              </span>
                            </span>
                          ))}
                        </span>
                      ) : (
                        <span className={"badge " + (uNeeds ? "bad" : u.state === "done" ? "ok" : "plain")}>
                          {uNeeds ? t.permitState.asked : (t.unitState[u.state] ?? u.state)}
                        </span>
                      )}
                    </div>

                    <div className="flow-unit-tags">
                      {u.state === "running" && (u.rework ?? 0) > 0 && (
                        <span className="badge warn plain">{t.unitRework(u.rework!, u.max_rework || 3)}</span>
                      )}
                      {(u.open_blockers ?? 0) > 0 && (
                        <span className="badge bad plain">{t.unitBlockers(u.open_blockers!)}</span>
                      )}
                      {uSilent && (
                        <span className="badge bad plain">
                          ⚠ {u.executor ? `${executorName(u.executor)} · ` : ""}
                          {t.silentShort(elapsed(uLive?.last_activity_at ?? u.run?.started_at, now, lang))}
                        </span>
                      )}
                      {uNeeds && u.ask?.question && (
                        <span className="sub line-1">{u.ask.question}</span>
                      )}
                      {u.state === "done" && (
                        <span className="sub">
                          ✓ {t.unitTurns(u.turns ?? 0)} · {t.unitNoBlockers}
                          {u.commit ? ` · ${u.commit.slice(0, 8)}` : ""}
                        </span>
                      )}
                      {u.state === "pending" && (u.deps?.length ?? 0) > 0 && (
                        <span className="sub">{t.unitDeps(u.deps!.join(", "))}</span>
                      )}
                    </div>
                  </>
                );
                return (
                  <li
                    key={u.id}
                    className="flow-unit-item"
                    data-selected={selectable && selectedUnitId === u.id ? "true" : undefined}
                    data-silent={uSilent ? "true" : undefined}
                  >
                    {selectable ? (
                      <button type="button" className="flow-unit-btn" onClick={() => onSelectUnit(u)}>
                        {body}
                      </button>
                    ) : (
                      <div className="flow-unit-btn flow-unit-static">{body}</div>
                    )}
                  </li>
                );
              })}

              {/* Collapsible pending units row when >= 2 pending */}
              {pendingUnits.length >= 2 && (
                <li className="flow-pending-row">
                  <div className="act-row">
                    <span>
                      ○{" "}
                      {t.unitPendingCollapsed(
                        pendingUnits.map((p) => `${p.id} ${p.title}`).join("、"),
                        [...new Set(pendingUnits.flatMap((p) => p.deps ?? []))].join("、"),
                      )}
                    </span>
                    <button type="button" className="quiet" onClick={onTogglePending}>
                      {showPendingUnits ? t.unitPendingHide : t.unitPendingShow(pendingUnits.length)}
                    </button>
                  </div>
                </li>
              )}
            </ul>
          </div>
        </div>
      </li>
    );
  }

  // Wait step card
  const stepName = t.steps[entry.step.id] ?? entry.step.id;
  const wKind = view.flow.state.wait?.kind ?? "";
  return (
    <li className="flow-node">
      <span className="flow-node-num" data-tone="current-ok" aria-hidden="true">
        {index}
      </span>
      <div className="flow-node-body">
        <div className="flow-node-head">
          <b>{stepName}</b>
          <span className="sub">{t.waitTitle(t.waitKind[wKind] ?? wKind)}</span>
        </div>
        <div className="flow-card-box">
          <p style={{ margin: 0 }}>
            {view.flow.train?.reason
              ? t.trainReasonPrefix + (t.trainReason[view.flow.train.reason] ?? view.flow.train.reason)
              : t.waitKind[wKind] ?? wKind}
          </p>
        </div>
      </div>
    </li>
  );
}
