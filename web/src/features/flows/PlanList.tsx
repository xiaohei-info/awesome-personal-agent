import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { ApiError } from "../../app/api";
import { ErrorNote } from "../../app/errors";
import { locale, useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { Disclosure, EmptyState, PeekPanel, PreText, Skeleton, StatusIcon, statusOf, toast } from "../../app/ui";
import { Val } from "../../app/values";
import { PlanAmendForm } from "./PlanAmendForm";
import { strings } from "./strings";
import type { PlanOp, PlanRevision, PlanRow, PlanUnitView, PlanView } from "./types";

const UNIT_STATES = ["pending", "running", "done", "dropped", "skipped"] as const;

function makeIdemKey(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return "amend-" + crypto.randomUUID();
  }
  return "amend-" + Date.now() + "-" + Math.random().toString(36).slice(2, 10);
}

interface AmendResp {
  id: string;
  rev?: number;
  via?: string;
  routed?: string;
  question?: string;
}

export function PlanList({ flowId, ended, refreshKey, onChanged }: {
  flowId: string;
  ended: boolean;
  refreshKey: string;
  onChanged: () => Promise<void>;
}) {
  const t = useT(strings);
  const tp = t.plan;
  const { api } = useSession();
  const [params, setParams] = useSearchParams();

  const [plan, setPlan] = useState<PlanView | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const [stateFilter, setStateFilter] = useState("");
  const [repoFilter, setRepoFilter] = useState("");
  const [knownRepos, setKnownRepos] = useState<string[]>([]);
  const [allUnitIds, setAllUnitIds] = useState<string[]>([]);
  const [loadingMore, setLoadingMore] = useState(false);

  const [peekUnit, setPeekUnit] = useState<PlanUnitView | null>(null);
  const [peekErr, setPeekErr] = useState<unknown>(null);

  const [showAddForm, setShowAddForm] = useState(false);
  const [stagedOps, setStagedOps] = useState<PlanOp[]>([]);
  const [amendReason, setAmendReason] = useState("");
  const [amendBusy, setAmendBusy] = useState(false);
  const [amendErr, setAmendErr] = useState<unknown>(null);
  const [conflictRev, setConflictRev] = useState<number | null>(null);
  const idemKeyRef = useRef<string>(makeIdemKey());
  const planReqRef = useRef(0);

  const [revReload, setRevReload] = useState(0);

  const peekId = params.get("peek");
  const openPeek = useCallback((unitId: string) => {
    setParams((prev) => {
      const next = new URLSearchParams(prev);
      next.set("tab", "plan");
      next.set("peek", unitId);
      return next;
    }, { replace: true });
  }, [setParams]);
  const closePeek = useCallback(() => {
    setParams((prev) => {
      const next = new URLSearchParams(prev);
      next.delete("peek");
      return next;
    }, { replace: true });
  }, [setParams]);

  const queryFor = useCallback((cursor?: string) => {
    const q = new URLSearchParams();
    if (stateFilter) q.set("state", stateFilter);
    if (repoFilter) q.set("repo", repoFilter);
    if (cursor) q.set("cursor", cursor);
    const qs = q.toString();
    return "/flows/" + encodeURIComponent(flowId) + "/plan" + (qs ? "?" + qs : "");
  }, [flowId, stateFilter, repoFilter]);

  const loadPlan = useCallback(async (): Promise<PlanView | null> => {
    const seq = ++planReqRef.current;
    try {
      const next = await api.get<PlanView>(queryFor());
      if (seq !== planReqRef.current) return null;
      setPlan(next);
      setErr(null);
      if (!stateFilter && !repoFilter) {
        const repos = [...new Set(next.units.map((u) => u.repo).filter((r): r is string => Boolean(r)))].sort();
        setKnownRepos(repos);
        setAllUnitIds(next.units.map((u) => u.id));
      } else {
        setKnownRepos((prev) => [...new Set([...prev, ...next.units.map((u) => u.repo).filter((r): r is string => Boolean(r))])].sort());
        setAllUnitIds((prev) => [...new Set([...prev, ...next.units.map((u) => u.id)])]);
      }
      return next;
    } catch (e) {
      if (seq !== planReqRef.current) return null;
      setErr(e);
      return null;
    }
  }, [api, queryFor, stateFilter, repoFilter]);

  useEffect(() => () => {
    planReqRef.current += 1;
  }, []);

  useEffect(() => {
    void loadPlan();
  }, [loadPlan, refreshKey]);

  // Reset per-flow local state when navigating to a different flow.
  useEffect(() => {
    setStateFilter("");
    setRepoFilter("");
    setKnownRepos([]);
    setAllUnitIds([]);
    setStagedOps([]);
    setAmendReason("");
    setAmendErr(null);
    setConflictRev(null);
    setShowAddForm(false);
    idemKeyRef.current = makeIdemKey();
  }, [flowId]);

  // Load selected unit detail into the Peek drawer.
  useEffect(() => {
    if (!peekId) {
      setPeekUnit(null);
      setPeekErr(null);
      return;
    }
    let live = true;
    setPeekUnit(null);
    setPeekErr(null);
    api.get<PlanUnitView>("/flows/" + encodeURIComponent(flowId) + "/plan/units/" + encodeURIComponent(peekId)).then(
      (res) => { if (live) setPeekUnit(res); },
      (e) => { if (live) setPeekErr(e); },
    );
    return () => { live = false; };
  }, [api, flowId, peekId, refreshKey, revReload]);

  const loadMore = async () => {
    if (!plan?.next_cursor || loadingMore) return;
    const seq = planReqRef.current;
    setLoadingMore(true);
    try {
      const more = await api.get<PlanView>(queryFor(plan.next_cursor));
      if (seq !== planReqRef.current) return;
      setPlan((prev) => prev ? { ...more, units: [...prev.units, ...more.units] } : more);
      setAllUnitIds((prev) => [...new Set([...prev, ...more.units.map((u) => u.id)])]);
      setKnownRepos((prev) => [...new Set([...prev, ...more.units.map((u) => u.repo).filter((r): r is string => Boolean(r))])].sort());
    } catch (e) {
      if (seq !== planReqRef.current) return;
      setErr(e);
    } finally {
      setLoadingMore(false);
    }
  };

  const stageOp = useCallback((op: PlanOp) => {
    setStagedOps((prev) => [...prev, op]);
    setAmendErr(null);
    setConflictRev(null);
    idemKeyRef.current = makeIdemKey();
  }, []);

  const removeStagedOp = (index: number) => {
    setStagedOps((prev) => prev.filter((_, i) => i !== index));
    setAmendErr(null);
    setConflictRev(null);
    idemKeyRef.current = makeIdemKey();
  };

  const clearBatch = () => {
    setStagedOps([]);
    setAmendReason("");
    setAmendErr(null);
    setConflictRev(null);
    idemKeyRef.current = makeIdemKey();
  };

  const submitAmend = async () => {
    if (!plan || stagedOps.length === 0 || amendBusy) return;
    setAmendBusy(true);
    setAmendErr(null);
    setConflictRev(null);
    try {
      const body = {
        base_rev: plan.rev,
        ops: stagedOps,
        ...(amendReason.trim() ? { reason: amendReason.trim() } : {}),
      };
      const res = await api.post<AmendResp>(
        "/flows/" + encodeURIComponent(flowId) + "/amend",
        body,
        { "Idempotency-Key": idemKeyRef.current },
      );
      setStagedOps([]);
      setAmendReason("");
      setShowAddForm(false);
      idemKeyRef.current = makeIdemKey();
      setRevReload((n) => n + 1);
      if (res.routed === "asked") {
        toast(tp.amendedAsked);
      } else if (res.rev != null) {
        toast(tp.amendedOk(res.rev));
      }
      await loadPlan();
      await onChanged();
    } catch (e) {
      setAmendErr(e);
      if (e instanceof ApiError && e.status === 409) {
        idemKeyRef.current = makeIdemKey();
        const refreshed = await loadPlan();
        if (refreshed) setConflictRev(refreshed.rev);
        await onChanged();
      }
    } finally {
      setAmendBusy(false);
    }
  };

  const groups = useMemo(() => {
    if (!plan) return [];
    const map = new Map<number, PlanRow[]>();
    for (const u of plan.units) {
      const list = map.get(u.depth) ?? [];
      list.push(u);
      map.set(u.depth, list);
    }
    return [...map.entries()].sort((a, b) => a[0] - b[0]);
  }, [plan]);

  const visibleIds = useMemo(() => (plan ? plan.units.map((u) => u.id) : []), [plan]);

  // Candidate upstream units for add_dep include existing units plus newly staged add_unit ids.
  const depCandidates = useMemo(() => {
    const ids = new Set(allUnitIds);
    for (const op of stagedOps) {
      if (op.op === "add_unit") ids.add(op.id);
    }
    return [...ids];
  }, [allUnitIds, stagedOps]);

  if (!plan && err != null) return <ErrorNote error={err} />;
  if (!plan) return <Skeleton label={tp.loading} />;

  const totalCount = Object.values(plan.counts).reduce((a, b) => a + b, 0);
  const fixOver = plan.fixes.max > 0 && plan.fixes.used >= plan.fixes.max;
  const canAmend = !ended && plan.rev > 0 && !plan.change;

  const formatOp = (op: PlanOp) => {
    switch (op.op) {
      case "add_unit": return tp.opLabel.add_unit(op.id);
      case "add_dep": return tp.opLabel.add_dep(op.from, op.to);
      case "abandon_unit": return tp.opLabel.abandon_unit(op.unit);
      case "hold_unit": return op.held ? tp.opLabel.hold(op.unit) : tp.opLabel.release(op.unit);
    }
  };

  return (
    <div className="flow-plan">
      {/* Header: rev, fix budget, add unit trigger */}
      <div className="flow-plan-head">
        <div className="flow-plan-badges">
          {plan.rev > 0 && <span className="badge plain">{tp.rev(plan.rev)}</span>}
          <span className={"badge " + (fixOver ? "bad" : plan.fixes.used > 0 ? "warn" : "plain")}>
            {tp.fixBudget(plan.fixes.used, plan.fixes.max)}
          </span>
        </div>
        {canAmend && (
          <button type="button" onClick={() => setShowAddForm((v) => !v)}>
            {tp.addUnitBtn}
          </button>
        )}
      </div>

      {/* Pending owner approval for a scope change */}
      {plan.change && (
        <div className="flow-strip" data-tone="warn" role="status">
          <span className="flow-strip-text">
            {tp.pendingChange} · <code>{plan.change.ops}</code>
          </span>
          <Link className="btn" to={"/items/" + encodeURIComponent(flowId)}>
            {tp.pendingChangeGo}
          </Link>
        </div>
      )}

      {/* Staged amend batch bar */}
      {stagedOps.length > 0 && (
        <section className="flow-card-box flow-amend-batch" aria-label={tp.batchTitle(stagedOps.length)}>
          <div className="flow-plan-head">
            <strong>{tp.batchTitle(stagedOps.length)}</strong>
            <button type="button" className="quiet" disabled={amendBusy} onClick={clearBatch}>
              {tp.batchClear}
            </button>
          </div>
          <ul className="flow-amend-ops">
            {stagedOps.map((op, idx) => (
              <li key={idx} className="flow-amend-op-row">
                <span>{formatOp(op)}</span>
                <button type="button" className="quiet" disabled={amendBusy} onClick={() => removeStagedOp(idx)}>
                  {tp.batchRemove}
                </button>
              </li>
            ))}
          </ul>
          <div className="flow-steer-row">
            <input
              type="text"
              aria-label={tp.batchReason}
              placeholder={tp.batchReason}
              value={amendReason}
              onChange={(e) => {
                setAmendReason(e.target.value);
                idemKeyRef.current = makeIdemKey();
              }}
            />
            <button type="button" className="primary" disabled={amendBusy} onClick={() => void submitAmend()}>
              {tp.batchSubmit}
            </button>
          </div>
          {amendErr != null && <ErrorNote error={amendErr} />}
          {conflictRev != null && <p className="sub" role="status">{tp.conflictRefreshed(conflictRev)}</p>}
        </section>
      )}

      {/* Add unit form */}
      {showAddForm && (
        <PlanAmendForm
          repos={knownRepos}
          onStage={(op) => {
            stageOp(op);
            setShowAddForm(false);
          }}
          onCancel={() => setShowAddForm(false)}
        />
      )}

      {plan.rev === 0 ? (
        <EmptyState title={plan.draft ? tp.emptyDraft(plan.draft.units) : tp.empty} />
      ) : (
        <>
          {/* Filter bar: state pills + repo select */}
          <div className="flows-bar">
            <div className="flows-pills" role="group" aria-label={t.statusFilter}>
              <button
                type="button"
                aria-pressed={stateFilter === ""}
                onClick={() => setStateFilter("")}
              >
                {tp.allStates(totalCount)}
              </button>
              {UNIT_STATES.map((st) => {
                const count = plan.counts[st] ?? 0;
                if (count === 0 && stateFilter !== st) return null;
                return (
                  <button
                    key={st}
                    type="button"
                    aria-pressed={stateFilter === st}
                    onClick={() => setStateFilter(stateFilter === st ? "" : st)}
                  >
                    {t.unitState[st] ?? st} {count}
                  </button>
                );
              })}
            </div>
            {knownRepos.length > 0 && (
              <div className="flows-selects">
                <select
                  aria-label={tp.repoFilter}
                  value={repoFilter}
                  onChange={(e) => setRepoFilter(e.target.value)}
                >
                  <option value="">{tp.allRepos}</option>
                  {knownRepos.map((r) => <option key={r} value={r}>{r}</option>)}
                </select>
              </div>
            )}
          </div>

          {/* Depth-grouped unit list */}
          {groups.length === 0 ? (
            <EmptyState
              title={tp.emptyFiltered}
              action={
                <button type="button" onClick={() => { setStateFilter(""); setRepoFilter(""); }}>
                  {t.clearFilters}
                </button>
              }
            />
          ) : (
            <div className="flow-plan-groups">
              {groups.map(([depth, rows]) => (
                <section key={depth} className="flow-plan-depth" aria-label={tp.depthHead(depth, rows.length)}>
                  <h3 className="flow-group-head">
                    <span>{tp.depthHead(depth, rows.length)}</span>
                  </h3>
                  <ul className="flow-unit-list">
                    {rows.map((u) => {
                      const isFix = (u.fix_of?.length ?? 0) > 0 || Boolean(u.fix_for);
                      const badgeTone = u.state === "done" ? "ok" : u.state === "dropped" ? "bad" : "plain";
                      return (
                        <li
                          key={u.id}
                          data-item={u.id}
                          data-peeked={peekId === u.id || undefined}
                          className="flow-unit-item"
                          data-selected={peekId === u.id ? "true" : undefined}
                        >
                          <button type="button" className="flow-unit-btn" onClick={() => openPeek(u.id)}>
                            <div className="flow-unit-top">
                              <span className="flow-unit-name">
                                <StatusIcon status={statusOf(u.phase)} />
                                <code>{u.id}</code>
                                <span className="line-1">{u.title}</span>
                              </span>
                              <span className={"badge " + badgeTone}>{t.unitState[u.state] ?? u.state}</span>
                            </div>
                            <div className="flow-unit-tags">
                              {u.repo && <span className="badge plain">{u.repo}</span>}
                              <span className="sub">{tp.weight(u.weight)}</span>
                              {isFix && (
                                <span className="badge warn" title={u.fix_of?.join(", ")}>
                                  {u.fix_for ? tp.fixForTag(u.fix_for) : tp.fixTag}
                                </span>
                              )}
                              {u.complexity && <span className="badge plain">{t.complexity[u.complexity] ?? u.complexity}</span>}
                              {u.held && <span className="badge plain">{tp.heldTag}</span>}
                              {u.parked && <span className="badge warn">{tp.parkedTag}</span>}
                            </div>
                          </button>
                        </li>
                      );
                    })}
                  </ul>
                </section>
              ))}
            </div>
          )}

          {plan.next_cursor && (
            <div className="actions">
              <button type="button" disabled={loadingMore} onClick={() => void loadMore()}>
                {tp.loadMore}
              </button>
            </div>
          )}
        </>
      )}

      {/* Collapsible revision history */}
      <Disclosure lazy summary={tp.revisionsTitle} className="flow-plan-revs">
        <PlanRevisionHistory flowId={flowId} reloadKey={revReload} />
      </Disclosure>

      {err != null && <ErrorNote error={err} />}

      {/* Right detail drawer reusing PeekPanel */}
      {peekId && (
        <PeekPanel
          key="plan-peek"
          id={peekId}
          ids={visibleIds}
          href={peekUnit?.progress ? "/flows/" + encodeURIComponent(peekUnit.item) : undefined}
          title={peekUnit?.title ?? peekId}
          className="flow-plan-peek"
          onOpen={openPeek}
          onClose={closePeek}
        >
          <UnitDetailDrawer
            unit={peekUnit}
            err={peekErr}
            canAmend={canAmend}
            depCandidates={depCandidates}
            onSelectUnit={openPeek}
            onStage={stageOp}
          />
        </PeekPanel>
      )}
    </div>
  );
}

function UnitDetailDrawer({ unit, err, canAmend, depCandidates, onSelectUnit, onStage }: {
  unit: PlanUnitView | null;
  err: unknown;
  canAmend: boolean;
  depCandidates: string[];
  onSelectUnit: (id: string) => void;
  onStage: (op: PlanOp) => void;
}) {
  const t = useT(strings);
  const tp = t.plan;
  const [satisfies, setSatisfies] = useState(false);
  const [newDep, setNewDep] = useState("");

  useEffect(() => {
    setSatisfies(false);
    setNewDep("");
  }, [unit?.id]);

  if (err != null) return <ErrorNote error={err} />;
  if (!unit) return <Skeleton label={tp.unitLoading} />;

  const isFix = (unit.fix_of?.length ?? 0) > 0 || Boolean(unit.fix_for);
  const existingDeps = new Set(unit.deps ?? []);
  const availableDeps = depCandidates.filter((id) => id !== unit.id && !existingDeps.has(id));
  const hasFields = Boolean(
    (unit.inputs?.length ?? 0) > 0 ||
    (unit.outputs?.length ?? 0) > 0 ||
    (unit.scope?.length ?? 0) > 0 ||
    (unit.claims?.length ?? 0) > 0,
  );

  return (
    <div className="flow-unit-drawer">
      <div className="flow-unit-drawer-head">
        <h2>
          <code>{unit.id}</code> {unit.title}
        </h2>
        <div className="flow-unit-tags">
          <StatusIcon status={statusOf(unit.phase)} />
          <span className={"badge " + (unit.state === "done" ? "ok" : unit.state === "dropped" ? "bad" : "plain")}>
            {t.unitState[unit.state] ?? unit.state}
          </span>
          {unit.repo && <span className="badge plain">{unit.repo}</span>}
          <span className="sub">{tp.weight(unit.weight)}</span>
          <span className="sub">{tp.unitRev(unit.rev)}</span>
          {isFix && (
            <span className="badge warn">
              {unit.fix_for ? tp.fixForTag(unit.fix_for) : tp.fixTag}
            </span>
          )}
          {unit.complexity && <span className="badge plain">{t.complexity[unit.complexity] ?? unit.complexity}</span>}
          {unit.held && <span className="badge plain">{tp.heldTag}</span>}
          {unit.parked && <span className="badge warn">{tp.parkedTag}</span>}
          {unit.dropped && <span className="badge plain">{tp.droppedBy[unit.dropped] ?? unit.dropped}</span>}
          {unit.satisfies && <span className="badge ok">{tp.satisfiesTag}</span>}
        </div>
      </div>

      {/* Unit flow link: only when progress != null to avoid 404 */}
      <div className="actions">
        {unit.progress ? (
          <Link className="btn primary" to={"/flows/" + encodeURIComponent(unit.item)}>
            {t.openUnitFlow}
          </Link>
        ) : (
          <span className="sub">{tp.notStartedNote}</span>
        )}
      </div>

      {(unit.fix_of?.length ?? 0) > 0 && (
        <section className="flow-drawer-sec">
          <h3>{tp.fixTag}</h3>
          <ul className="sub-list">
            {unit.fix_of!.map((fp) => <li key={fp}><code>{fp}</code></li>)}
          </ul>
        </section>
      )}

      {/* Brief */}
      <section className="flow-drawer-sec">
        <h3>{tp.briefTitle}</h3>
        <PreText>{unit.body || tp.none}</PreText>
      </section>

      {/* Contract */}
      {unit.contract !== undefined && unit.contract !== null && (
        <section className="flow-drawer-sec">
          <h3>{tp.contractTitle}</h3>
          <PreText>{typeof unit.contract === "string" ? unit.contract : JSON.stringify(unit.contract, null, 2)}</PreText>
        </section>
      )}

      {/* Generic fields */}
      {hasFields && (
        <section className="flow-drawer-sec">
          <h3>{tp.fieldsTitle}</h3>
          <dl className="flow-drawer-dl">
            {(unit.inputs?.length ?? 0) > 0 && (
              <>
                <dt>{tp.inputs}</dt>
                <dd>{unit.inputs!.map((x) => <code key={x}>{x}</code>)}</dd>
              </>
            )}
            {(unit.outputs?.length ?? 0) > 0 && (
              <>
                <dt>{tp.outputs}</dt>
                <dd>{unit.outputs!.map((x) => <code key={x}>{x}</code>)}</dd>
              </>
            )}
            {(unit.scope?.length ?? 0) > 0 && (
              <>
                <dt>{tp.areas}</dt>
                <dd>{unit.scope!.map((x) => <code key={x}>{x}</code>)}</dd>
              </>
            )}
            {(unit.claims?.length ?? 0) > 0 && (
              <>
                <dt>{tp.claims}</dt>
                <dd>{unit.claims!.map((c, i) => <code key={i}>{c.kind}:{c.id}</code>)}</dd>
              </>
            )}
          </dl>
        </section>
      )}

      {/* Upstream / Downstream */}
      <section className="flow-drawer-sec">
        <h3>{tp.depsTitle}</h3>
        {(unit.deps?.length ?? 0) > 0 ? (
          <div className="flow-unit-tags">
            {unit.deps!.map((d) => (
              <button key={d} type="button" className="quiet" onClick={() => onSelectUnit(d)}>
                <code>{d}</code>
              </button>
            ))}
          </div>
        ) : (
          <span className="sub">{tp.none}</span>
        )}
      </section>

      <section className="flow-drawer-sec">
        <h3>{tp.dependentsTitle}</h3>
        {(unit.dependents?.length ?? 0) > 0 ? (
          <div className="flow-unit-tags">
            {unit.dependents!.map((d) => (
              <button key={d} type="button" className="quiet" onClick={() => onSelectUnit(d)}>
                <code>{d}</code>
              </button>
            ))}
          </div>
        ) : (
          <span className="sub">{tp.none}</span>
        )}
      </section>

      {/* Drawer amend staging actions: no frontend state guessing; kernel validates on submit */}
      {canAmend && (
        <section className="flow-drawer-sec flow-drawer-ops">
          <h3>{tp.drawerActions}</h3>
          <div className="actions">
            <button
              type="button"
              onClick={() => onStage({ op: "hold_unit", unit: unit.id, held: !unit.held })}
            >
              {unit.held ? tp.releaseBtn : tp.holdBtn}
            </button>
            <button
              type="button"
              className="danger"
              onClick={() => onStage({
                op: "abandon_unit",
                unit: unit.id,
                ...(satisfies ? { satisfies_dependents: true } : {}),
              })}
            >
              {tp.abandonBtn}
            </button>
          </div>
          <label className="flow-amend-check">
            <input type="checkbox" checked={satisfies} onChange={(e) => setSatisfies(e.target.checked)} />
            <span>{tp.satisfiesCheck}</span>
          </label>
          {availableDeps.length > 0 && (
            <div className="flow-steer-row">
              <select aria-label={tp.addDepLabel} value={newDep} onChange={(e) => setNewDep(e.target.value)}>
                <option value="">{tp.pickUpstream}</option>
                {availableDeps.map((id) => <option key={id} value={id}>{id}</option>)}
              </select>
              <button
                type="button"
                disabled={!newDep}
                onClick={() => {
                  if (!newDep) return;
                  onStage({ op: "add_dep", from: newDep, to: unit.id });
                  setNewDep("");
                }}
              >
                {tp.addDepBtn}
              </button>
            </div>
          )}
        </section>
      )}
    </div>
  );
}

function PlanRevisionHistory({ flowId, reloadKey }: { flowId: string; reloadKey: number }) {
  const tp = useT(strings).plan;
  const { api } = useSession();
  const [revs, setRevs] = useState<PlanRevision[] | null>(null);
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined);
  const [err, setErr] = useState<unknown>(null);
  const [moreBusy, setMoreBusy] = useState(false);

  useEffect(() => {
    let live = true;
    api.get<{ revisions: PlanRevision[]; next_cursor?: string }>("/flows/" + encodeURIComponent(flowId) + "/plan/revisions").then(
      (res) => {
        if (!live) return;
        setRevs(res.revisions ?? []);
        setNextCursor(res.next_cursor);
        setErr(null);
      },
      (e) => { if (live) setErr(e); },
    );
    return () => { live = false; };
  }, [api, flowId, reloadKey]);

  const loadMore = async () => {
    if (!nextCursor || moreBusy) return;
    setMoreBusy(true);
    try {
      const res = await api.get<{ revisions: PlanRevision[]; next_cursor?: string }>(
        "/flows/" + encodeURIComponent(flowId) + "/plan/revisions?cursor=" + encodeURIComponent(nextCursor),
      );
      setRevs((prev) => [...(prev ?? []), ...(res.revisions ?? [])]);
      setNextCursor(res.next_cursor);
    } catch (e) {
      setErr(e);
    } finally {
      setMoreBusy(false);
    }
  };

  if (err != null) return <ErrorNote error={err} />;
  if (!revs) return <Skeleton label={tp.loading} />;
  if (revs.length === 0) return <p className="sub">{tp.revisionsEmpty}</p>;

  return (
    <div className="flow-rev-wrap">
      <ol className="flow-rev-list">
        {revs.map((r) => {
          const revNo = r.payload?.rev ?? (r.type === "flow.plan_set" ? 1 : undefined);
          const via = r.payload?.via ? (tp.revVia[r.payload.via] ?? r.payload.via) : "";
          const reason = r.payload?.reason || r.reason;
          const handled = r.payload?.handled?.length ?? 0;
          return (
            <li key={r.seq} className="flow-rev-row">
              <div className="flow-rev-head">
                {revNo != null && <span className="badge plain">{tp.rev(revNo)}</span>}
                <strong><Val k="event" id={r.type} /></strong>
                {via && <span className="badge plain">{via}</span>}
                {r.by && <span className="sub">{r.by}</span>}
                <time className="sub" dateTime={r.at}>{new Date(r.at).toLocaleString(locale())}</time>
              </div>
              {r.type === "flow.plan_set" && r.payload?.units != null && (
                <div className="sub">{tp.revSummary(r.payload.units, r.payload.edges ?? 0)}</div>
              )}
              {r.payload?.ops && <div><code>{r.payload.ops}</code></div>}
              {reason && <div className="sub">{reason}</div>}
              {handled > 0 && <div className="sub">{tp.revHandled(handled)}</div>}
            </li>
          );
        })}
      </ol>
      {nextCursor && (
        <button type="button" disabled={moreBusy} onClick={() => void loadMore()}>
          {tp.loadMore}
        </button>
      )}
    </div>
  );
}
