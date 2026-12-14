import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useLocation, useNavigate, useNavigationType, useSearchParams } from "react-router-dom";
import { useFlows } from "../../app/flows";
import { useLang, useT } from "../../app/i18n";
import { useRunLiveness, type RunLiveness } from "../../app/liveness";
import { useNames } from "../../app/names";
import { PageHead } from "../../app/page";
import { EmptyState, Skeleton } from "../../app/ui";
import { Val } from "../../app/values";
import { effectiveRisk, elapsed, silentRunsOf, sortFlows } from "./steps";
import { strings } from "./strings";
import type { FlowRisk, FlowSummary } from "./types";
import "./flows.css";

// Preserves the last overview query string and scroll position across detail navigation.
const overviewMemory = { search: "", scrollY: 0 };

export function getSavedOverviewSearch(): string {
  return overviewMemory.search;
}

export function resetOverviewMemory(): void {
  overviewMemory.search = "";
  overviewMemory.scrollY = 0;
}

const GROUPS: FlowRisk[] = ["stuck", "needs_you", "normal"];

export function FlowsOverviewPage() {
  const t = useT(strings);
  const lang = useLang();
  const { flows } = useFlows();
  const projectName = useNames("project");
  const executorName = useNames("executor");
  const [params, setParams] = useSearchParams();
  const location = useLocation();
  const navType = useNavigationType();
  const navigate = useNavigate();
  const [now, setNow] = useState(() => Date.now());
  const restoredRef = useRef(false);

  // Refresh relative elapsed labels once per minute without fetching any API.
  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 60_000);
    return () => window.clearInterval(id);
  }, []);

  const statusFilter = (params.get("status") ?? "") as "" | FlowRisk;
  const projectFilter = params.get("project") ?? "";
  const playbookFilter = params.get("playbook") ?? "";

  useEffect(() => {
    overviewMemory.search = location.search;
  }, [location.search]);

  // Restore scroll position when returning from a flow detail page.
  useEffect(() => {
    if (flows === null || restoredRef.current) return;
    const shouldRestore = Boolean((location.state as { restoreScroll?: boolean } | null)?.restoreScroll) || navType === "POP";
    if (shouldRestore && overviewMemory.scrollY > 0) {
      restoredRef.current = true;
      const y = overviewMemory.scrollY;
      const raf = window.requestAnimationFrame(() => window.scrollTo?.(0, y));
      return () => window.cancelAnimationFrame(raf);
    }
  }, [flows, location.state, navType]);

  const topLevel = useMemo(() => (flows ?? []).filter((f) => !f.parent_flow), [flows]);

  const activeRunIds = useMemo(
    () => topLevel.flatMap((f) => (f.active_runs ?? []).map((r) => r.run)),
    [topLevel],
  );
  const { runs: liveness } = useRunLiveness(activeRunIds);

  const sorted = useMemo(() => sortFlows(topLevel, liveness), [topLevel, liveness]);

  // Dropdown options come from all top-level flows so filters remain discoverable.
  const projectOptions = useMemo(() => {
    const ids = new Set<string>();
    for (const f of topLevel) ids.add(f.project || "__none__");
    return [...ids].sort((a, b) => a.localeCompare(b));
  }, [topLevel]);

  const playbookOptions = useMemo(() => {
    const ids = new Set<string>();
    for (const f of topLevel) ids.add(f.playbook || "__coordinator__");
    return [...ids].sort((a, b) => a.localeCompare(b));
  }, [topLevel]);

  // Apply project + playbook first so status pill counts reflect the selected project/playbook.
  const scoped = useMemo(
    () =>
      sorted.filter((f) => {
        if (projectFilter) {
          const p = f.project || "__none__";
          if (p !== projectFilter) return false;
        }
        if (playbookFilter) {
          const pb = f.playbook || "__coordinator__";
          if (pb !== playbookFilter) return false;
        }
        return true;
      }),
    [sorted, projectFilter, playbookFilter],
  );

  const counts = useMemo(() => {
    const c: Record<FlowRisk, number> = { stuck: 0, needs_you: 0, normal: 0 };
    for (const f of scoped) c[effectiveRisk(f, liveness)]++;
    return c;
  }, [scoped, liveness]);

  const visible = useMemo(
    () => (statusFilter ? scoped.filter((f) => effectiveRisk(f, liveness) === statusFilter) : scoped),
    [scoped, statusFilter, liveness],
  );

  const grouped = useMemo(() => {
    const map: Record<FlowRisk, FlowSummary[]> = { stuck: [], needs_you: [], normal: [] };
    for (const f of visible) map[effectiveRisk(f, liveness)].push(f);
    return map;
  }, [visible, liveness]);

  const setFilter = (key: string, val: string) => {
    const next = new URLSearchParams(params);
    if (val) next.set(key, val);
    else next.delete(key);
    setParams(next, { replace: true });
  };

  const clearFilters = () => setParams(new URLSearchParams(), { replace: true });

  const openFlow = (id: string) => {
    overviewMemory.scrollY = window.scrollY;
    overviewMemory.search = location.search;
    navigate("/flows/" + encodeURIComponent(id), { state: { from: "/flows" + location.search } });
  };

  const playbookLabel = (pb?: string) => (pb ? (t.playbooks[pb] ?? pb) : t.coordinatorPlaybook);

  return (
    <main>
      <div className="flows-head">
        <div>
          <PageHead lede={t.lede}>{t.title}</PageHead>
        </div>
        <span className="flows-sync">{t.syncNote}</span>
      </div>

      {flows === null ? (
        <Skeleton label={t.loading} />
      ) : topLevel.length === 0 ? (
        <EmptyState title={t.empty} note={t.emptyNote} />
      ) : (
        <>
          <div className="flows-bar">
            <div className="flows-pills" role="group" aria-label={t.statusFilter}>
              <button type="button" aria-pressed={statusFilter === ""} onClick={() => setFilter("status", "")}>
                {t.filterAll(scoped.length)}
              </button>
              {GROUPS.map((g) => (
                <button key={g} type="button" aria-pressed={statusFilter === g} onClick={() => setFilter("status", statusFilter === g ? "" : g)}>
                  <span className={"dot " + (g === "stuck" ? "bad" : g === "needs_you" ? "warn" : "")} aria-hidden="true" />
                  {t.filterGroup[g]} {counts[g]}
                </button>
              ))}
            </div>

            <div className="flows-selects">
              <select aria-label={t.projectFilter} value={projectFilter} onChange={(e) => setFilter("project", e.target.value)}>
                <option value="">{t.allProjects(topLevel.length)}</option>
                {projectOptions.map((id) => (
                  <option key={id} value={id}>
                    {id === "__none__" ? t.noProject : projectName(id)}
                  </option>
                ))}
              </select>
              <select aria-label={t.playbookFilter} value={playbookFilter} onChange={(e) => setFilter("playbook", e.target.value)}>
                <option value="">{t.allPlaybooks(topLevel.length)}</option>
                {playbookOptions.map((pb) => (
                  <option key={pb} value={pb}>
                    {pb === "__coordinator__" ? t.coordinatorPlaybook : playbookLabel(pb)}
                  </option>
                ))}
              </select>
            </div>
          </div>

          {visible.length === 0 ? (
            <EmptyState
              title={t.emptyFiltered}
              action={
                <button type="button" onClick={clearFilters}>
                  {t.clearFilters}
                </button>
              }
            />
          ) : (
            GROUPS.filter((g) => grouped[g].length > 0).map((g) => (
              <section key={g} className="flow-group" aria-label={t.filterGroup[g]}>
                <h2 className="flow-group-head" data-risk={g}>
                  <span className={"dot " + (g === "stuck" ? "bad" : g === "needs_you" ? "warn" : "")} aria-hidden="true" />
                  <span>{t.filterGroup[g]}</span>
                  <span className="flow-group-count">{grouped[g].length}</span>
                </h2>
                <ul className="flow-grid">
                  {grouped[g].map((f) => (
                    <FlowOverviewCard
                      key={f.id}
                      flow={f}
                      risk={g}
                      liveness={liveness}
                      now={now}
                      lang={lang}
                      projectLabel={f.project ? projectName(f.project) : t.noProject}
                      playbookLabel={playbookLabel(f.playbook)}
                      executorName={executorName}
                      onOpen={() => openFlow(f.id)}
                      fromSearch={location.search}
                    />
                  ))}
                </ul>
              </section>
            ))
          )}
        </>
      )}
    </main>
  );
}

interface CardProps {
  flow: FlowSummary;
  risk: FlowRisk;
  liveness: Record<string, RunLiveness>;
  now: number;
  lang: "zh" | "en";
  projectLabel: string;
  playbookLabel: string;
  executorName: (id?: string | null) => string;
  onOpen: () => void;
  fromSearch: string;
}

function FlowOverviewCard({ flow, risk, liveness, now, lang, projectLabel, playbookLabel, executorName, onOpen, fromSearch }: CardProps) {
  const t = useT(strings);
  const stepName = flow.step ? (t.steps[flow.step] ?? flow.step) : t.coordinatorPlaybook;
  const paused = flow.wait === "hold";
  const silentRuns = silentRunsOf(flow, liveness);
  const firstSilent = silentRuns[0];
  const firstActive = flow.active_runs?.[0];
  const firstLive = firstActive ? liveness[firstActive.run] : undefined;

  const timeMeta =
    risk === "needs_you"
      ? t.waitingForYou(elapsed(flow.updated_at, now, lang) || t.justNow)
      : paused
        ? t.updatedAgo(elapsed(flow.updated_at, now, lang) || t.justNow)
        : t.ranFor(elapsed(flow.created_at ?? flow.updated_at, now, lang) || t.justNow);

  const badgeTone = risk === "stuck" ? "bad" : risk === "needs_you" ? "warn" : paused ? "plain" : "ok";
  const detailPath = "/flows/" + encodeURIComponent(flow.id);
  const itemPath = "/items/" + encodeURIComponent(flow.id);

  // Stop card click when user clicks an inner link or button.
  const onCardClick = (e: React.MouseEvent) => {
    if ((e.target as HTMLElement).closest("a, button")) return;
    onOpen();
  };

  return (
    <li className="flow-card" data-risk={risk} onClick={onCardClick}>
      <div className="flow-card-top">
        <span className="flow-card-meta line-1">
          {projectLabel} · {playbookLabel} · {timeMeta}
        </span>
        <span className={"badge plain " + badgeTone}>
          {t.stepBadge(stepName, flow.step_index ?? 0, flow.step_total ?? 0)}
        </span>
      </div>

      <h3 className="flow-card-title">
        <Link
          to={detailPath}
          state={{ from: "/flows" + fromSearch }}
          onClick={() => {
            overviewMemory.scrollY = window.scrollY;
            overviewMemory.search = fromSearch;
          }}
        >
          {flow.title}
        </Link>
      </h3>

      {flow.units ? (
        <>
          <div className="flow-card-sub">
            <span className="line-1">
              {stepName} {t.unitSummary(flow.units.done, flow.units.total)}
              {flow.units.running > 0 ? ` · ${t.unitRunning(flow.units.running)}` : ""}
              {(flow.units.needs_owner ?? 0) > 0 ? ` · ${t.unitNeedsYou(flow.units.needs_owner!)}` : ""}
              {(flow.units.pending ?? 0) > 0 ? ` · ${t.unitPending(flow.units.pending!)}` : ""}
            </span>
          </div>
          <UnitProgressBar
            total={flow.units.total}
            done={flow.units.done}
            running={flow.units.running}
            needs={flow.units.needs_owner ?? 0}
          />
        </>
      ) : (
        <div className="flow-card-sub">
          <span className="line-1">
            {(flow.step_total ?? 0) > 0 && (
              <StepDots total={flow.step_total!} index={flow.step_index ?? 0} risk={risk} />
            )}
            {paused
              ? t.pausedByYou
              : flow.train_reason
                ? t.trainReasonPrefix + (t.trainReason[flow.train_reason] ?? flow.train_reason)
                : flow.subjects?.length
                  ? `${t.tracking} ${flow.subjects.join(", ")}`
                  : ""}
          </span>
          {paused && flow.max_turns ? (
            <span className="sub">{t.turnUsageInline(flow.turns, flow.max_turns)}</span>
          ) : firstActive?.executor ? (
            <span className="sub">
              ▸ {executorName(firstActive.executor)}
              {firstActive.started_at ? ` · ${elapsed(firstActive.started_at, now, lang)}` : ""}
            </span>
          ) : null}
        </div>
      )}

      {/* Bottom strip: silent alert / stuck alert / owner action / live activity */}
      {firstSilent ? (
        <div className="flow-strip" data-tone="bad" role="status">
          <span className="flow-strip-text line-1">
            ⚠{" "}
            {firstSilent.unit
              ? t.silentUnitAlert(
                  firstSilent.unit,
                  firstSilent.step ? (t.steps[firstSilent.step] ?? firstSilent.step) : "",
                  elapsed(liveness[firstSilent.run]?.last_activity_at ?? firstSilent.started_at, now, lang),
                )
              : t.silentFlowAlert(
                  stepName,
                  elapsed(liveness[firstSilent.run]?.last_activity_at ?? firstSilent.started_at, now, lang),
                )}
            {liveness[firstSilent.run]?.last_action ? ` · ${liveness[firstSilent.run].last_action}` : ""}
          </span>
          <button type="button" onClick={onOpen}>
            {t.viewAction}
          </button>
        </div>
      ) : risk === "stuck" ? (
        <div className="flow-strip" data-tone="bad" role="status">
          <span className="flow-strip-text line-1">
            ⚠ {flow.guaranteed === false ? t.unguaranteedAlert : flow.ask_summary || t.stuckAskAlert}
          </span>
          <button type="button" onClick={onOpen}>
            {t.viewAction}
          </button>
        </div>
      ) : risk === "needs_you" ? (
        <div className="flow-strip" data-tone="warn">
          <span className="flow-strip-text line-1">
            ⚑{" "}
            {flow.phase === "review"
              ? flow.step === "rollback"
                ? t.needsReviewRollback
                : t.needsReview
              : flow.ask_class
                ? <>{t.needsApprove("")}<Val k="askClass" id={flow.ask_class} /></>
                : flow.ask_summary
                  ? t.needsDecide(flow.ask_summary)
                  : (flow.units?.needs_owner ?? 0) > 0
                    ? t.needsUnitYou(flow.units!.needs_owner!)
                    : t.needsReview}
          </span>
          <Link className="btn" to={flow.phase === "needs_input" || flow.phase === "review" ? itemPath : detailPath}>
            {flow.phase === "review" ? t.reviewAction : flow.phase === "needs_input" ? t.answerAction : t.viewAction}
          </Link>
        </div>
      ) : paused ? (
        <div className="flow-card-foot line-1">{t.pausedHint}</div>
      ) : firstLive && (firstLive.state === "fresh" || firstLive.state === "stale") ? (
        <div className="flow-card-foot line-1">
          {[
            firstLive.last_activity_at ? t.lastActivity(elapsed(firstLive.last_activity_at, now, lang)) : "",
            firstLive.last_action ?? "",
            firstLive.state === "stale" ? t.livenessUnavailable : "",
          ]
            .filter(Boolean)
            .join(" · ")}
        </div>
      ) : firstLive?.state === "unreachable" ? (
        <div className="flow-card-foot line-1">{t.livenessUnavailable}</div>
      ) : null}
    </li>
  );
}

function StepDots({ total, index, risk }: { total: number; index: number; risk: FlowRisk }) {
  const count = Math.min(total, 10);
  return (
    <span className="step-dots" aria-hidden="true">
      {Array.from({ length: count }, (_, i) => {
        const s = index > 0 && i + 1 < index ? "done" : i + 1 === index ? "current" : "pending";
        return <span key={i} className="step-dot" data-s={s} data-risk={risk} />;
      })}
    </span>
  );
}

export function UnitProgressBar({ total, done, running, needs }: { total: number; done: number; running: number; needs: number }) {
  if (total <= 0) return null;
  const pct = (n: number) => `${Math.round((n / total) * 100)}%`;
  return (
    <div className="unit-bar" aria-hidden="true">
      {done > 0 && <span className="unit-bar-done" style={{ width: pct(done) }} />}
      {running > 0 && <span className="unit-bar-running" style={{ width: pct(running) }} />}
      {needs > 0 && <span className="unit-bar-needs" style={{ width: pct(needs) }} />}
    </div>
  );
}
