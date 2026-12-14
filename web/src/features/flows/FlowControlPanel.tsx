import { useState } from "react";
import { Link } from "react-router-dom";
import { refreshCounts } from "../../app/attention";
import { ErrorNote } from "../../app/errors";
import { useFlows } from "../../app/flows";
import { useLang, useT } from "../../app/i18n";
import type { RunLiveness } from "../../app/liveness";
import { useNames } from "../../app/names";
import { useRunning } from "../../app/running";
import { useSession } from "../../app/session";
import { ConfirmInline, PreText, toast } from "../../app/ui";
import { Val } from "../../app/values";
import { ExecutorLink, modelName } from "../executors/RunBits";
import { computeUnitSteps, elapsed } from "./steps";
import { strings } from "./strings";
import type { FlowView, UnitView } from "./types";

interface Props {
  view: FlowView;
  selectedUnit: UnitView | null;
  liveness: Record<string, RunLiveness>;
  silentAfterSec: number;
  now: number;
  onChanged: () => Promise<void>;
  onClose?: () => void;
  mobile?: boolean;
}

export function FlowControlPanel({ view, selectedUnit, liveness, silentAfterSec, now, onChanged, onClose, mobile }: Props) {
  const t = useT(strings);
  const lang = useLang();
  const { api } = useSession();
  const { reload: reloadRunning } = useRunning();
  const { reload: reloadFlows } = useFlows();
  const executorName = useNames("executor");

  const [steerText, setSteerText] = useState("");
  const [steerOpen, setSteerOpen] = useState(!mobile);
  const [steerNote, setSteerNote] = useState<{ ok: boolean; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  const [confirmStopTurn, setConfirmStopTurn] = useState(false);
  const [confirmStopFlow, setConfirmStopFlow] = useState(false);

  // Target is either the selected unit subflow (if started) or the top-level flow itself.
  const isUnit = Boolean(selectedUnit && selectedUnit.item);
  const targetFlowId = isUnit ? selectedUnit!.item! : view.id;
  const targetPhase = isUnit ? (selectedUnit!.phase ?? view.phase) : view.phase;
  const ended = targetPhase === "done" || targetPhase === "dropped";
  const paused = isUnit ? selectedUnit!.wait === "hold" : view.flow.state.wait?.kind === "hold";

  const stepId = isUnit ? (selectedUnit!.step ?? "") : view.flow.state.step;
  const stepLabel = stepId ? (t.steps[stepId] ?? stepId) : t.coordinatorPlaybook;
  const turnNo = isUnit ? (selectedUnit!.turn_no ?? 0) : (view.flow.state.turn?.no ?? 0);
  const turnId = isUnit ? selectedUnit!.turn_id : view.flow.state.turn?.id;
  const executor = isUnit ? selectedUnit!.executor : (view.flow.state.turn?.executor ?? view.flow.coordinator);
  const run = isUnit ? selectedUnit!.run : view.current_run;
  const live = run?.id ? liveness[run.id] : undefined;
  const silent = Boolean(live?.silent);
  const failover = isUnit ? selectedUnit!.failover : view.failover;
  const blockers = isUnit ? (selectedUnit!.blockers ?? []) : (view.blockers ?? []);
  const ask = isUnit ? selectedUnit!.ask : view.ask;

  const turnsUsed = isUnit ? (selectedUnit!.turns ?? 0) : view.flow.state.turns;
  const maxTurns = isUnit ? (selectedUnit!.max_turns ?? 0) : view.flow.budget.max_turns + (view.flow.state.granted_turns ?? 0);
  const rework = isUnit ? (selectedUnit!.rework ?? 0) : (view.flow.state.again?.[view.flow.state.step] ?? 0);
  const maxRework = isUnit ? (selectedUnit!.max_rework ?? 0) : view.flow.budget.max_again;
  const idle = isUnit ? (selectedUnit!.idle ?? 0) : view.flow.state.idle;
  const maxIdle = isUnit ? (selectedUnit!.max_idle ?? 0) : view.flow.budget.max_idle;

  const syncAll = async () => {
    await onChanged();
    reloadRunning();
    void reloadFlows();
    refreshCounts();
  };

  const postAction = async (path: string, body: object = {}, message?: string) => {
    setErr(null);
    setBusy(true);
    try {
      await api.post(path, body);
      if (message) toast(message);
      await syncAll();
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  };

  const sendSteer = async () => {
    if (!run?.id || !steerText.trim()) return;
    setErr(null);
    setBusy(true);
    try {
      const out = await api.post<{ delivered: boolean; queued?: boolean }>("/runs/" + encodeURIComponent(run.id) + "/steer", {
        text: steerText.trim(),
      });
      setSteerText("");
      setSteerNote({
        ok: out.delivered || Boolean(out.queued),
        text: out.delivered ? t.steerSent : out.queued ? t.steerQueued : t.steerFailed,
      });
      if (mobile) setSteerOpen(false);
      await syncAll();
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  };

  const unitMiniSteps = isUnit ? computeUnitSteps(selectedUnit!) : [];
  const base = "/flows/" + encodeURIComponent(targetFlowId);
  const threshMin = Math.max(1, Math.round(silentAfterSec / 60));

  return (
    <div className="flow-panel" aria-label={isUnit ? t.viewingUnit(selectedUnit!.id) : t.viewingFlow}>
      <div className="flow-panel-head">
        <span className="sub">
          {isUnit ? t.viewingUnit(selectedUnit!.id) : t.viewingFlow}
        </span>
        <div className="actions" style={{ margin: 0 }}>
          {silent && <span className="badge bad">{t.silentBadge}</span>}
          {onClose && (
            <button type="button" className="flow-drawer-close" aria-label={t.closeDrawer} onClick={onClose}>
              ×
            </button>
          )}
        </div>
      </div>

      <div>
        {isUnit && <span className="sub">{t.unitTargetTitle(selectedUnit!.id, selectedUnit!.title)}</span>}
        <h3 className="flow-panel-title">
          {stepLabel}
          {turnNo > 0 ? `（${t.turnNo(turnNo)}）` : ""}
        </h3>
      </div>

      {isUnit && unitMiniSteps.length > 0 && (
        <div className="flow-stepper-box" style={{ margin: 0, padding: "8px 10px" }}>
          <ol className="flow-stepper" aria-label={t.stepsLabel}>
            {unitMiniSteps.map((ms, idx) => (
              <li key={ms.id} className="flow-step-item">
                {idx > 0 && <span className="flow-step-arrow" aria-hidden="true">→</span>}
                <span className="flow-step-pill" data-status={ms.status} data-healthy={!silent ? "true" : undefined}>
                  {ms.status === "done" ? "✓" : ms.status === "skipped" ? "⊘" : ms.status === "current" ? "●" : "○"}{" "}
                  {t.steps[ms.id] ?? ms.id}
                </span>
              </li>
            ))}
          </ol>
        </div>
      )}

      {executor && (
        <div className="sub">
          <b><ExecutorLink id={executor} /></b>
          {run?.model ? ` · ${modelName(run.model)}` : ""}
          {run?.thinking ? ` · ${run.thinking}` : ""}
          {run?.started_at ? ` · ${t.ranFor(elapsed(run.started_at, now, lang))}` : ""}
        </div>
      )}

      {/* Liveness silent alert */}
      {silent && (
        <div className="flow-silent-box" role="status">
          <b>⚠ {t.silentDetailTitle(elapsed(live?.last_activity_at ?? run?.started_at, now, lang))}</b>
          {live?.last_action && <PreText>{live.last_action}</PreText>}
          <span className="sub">
            {t.silentDetailMeta(elapsed(live?.last_activity_at ?? run?.started_at, now, lang), threshMin)}
          </span>
          <span className="sub">{t.silentNoAutoStop}</span>
        </div>
      )}

      {/* Pending decision or review CTA */}
      {!ended && (targetPhase === "needs_input" || targetPhase === "review") && (
        <div className="flow-strip" data-tone="bad">
          <span className="flow-strip-text line-1">
            ⚑ {ask?.question || (targetPhase === "review" ? t.needsReview : t.stuckAskAlert)}
          </span>
          <Link className="btn" to={"/items/" + encodeURIComponent(targetFlowId)}>
            {targetPhase === "review" ? t.reviewAction : t.answerAction}
          </Link>
        </div>
      )}

      {/* Open blockers */}
      {blockers.length > 0 && (
        <div className="flow-blockers">
          {blockers.map((b, i) => (
            <div key={b.id || i} className="flow-blocker-row">
              <span className="flow-blocker-tag">{t.blockerPrefix(i + 1)}</span>
              <span>{b.evidence || b.id}</span>
            </div>
          ))}
        </div>
      )}

      {/* Steer active run */}
      {!ended && run?.id && run.steerable && (
        steerOpen ? (
          <form
            className="flow-steer-row"
            onSubmit={(e) => {
              e.preventDefault();
              void sendSteer();
            }}
          >
            <input
              type="text"
              aria-label={t.steerPlaceholder}
              placeholder={t.steerPlaceholder}
              value={steerText}
              onChange={(e) => setSteerText(e.target.value)}
            />
            <button type="submit" disabled={busy || !steerText.trim()}>
              {t.steerSend}
            </button>
          </form>
        ) : null
      )}
      {steerNote && (
        <span className={"sub steer-note" + (steerNote.ok ? "" : " bad")} role="status">
          {steerNote.text}
        </span>
      )}

      {/* Primary failover CTA (#704) */}
      {!ended && failover && (
        <div>
          <button
            type="button"
            className="primary flow-primary-btn"
            disabled={busy}
            onClick={() =>
              void postAction(
                base + "/failover",
                turnId ? { turn: turnId } : {},
                t.failoverDone(executorName(failover.to)),
              )
            }
          >
            {t.failoverBtn(executorName(failover.to))}
          </button>
          <p className="sub" style={{ margin: "6px 0 0" }}>{t.failoverNote}</p>
        </div>
      )}

      {/* Run-level actions: view log, steer toggle (mobile), stop turn */}
      {!ended && run?.id && (
        confirmStopTurn ? (
          <ConfirmInline
            consequence={t.stopTurnAsk}
            action={t.stopTurn}
            danger
            onCancel={() => setConfirmStopTurn(false)}
            onConfirm={() => {
              setConfirmStopTurn(false);
              void postAction("/runs/" + encodeURIComponent(run.id) + "/stop", {});
            }}
          />
        ) : (
          <div className="flow-btn-grid">
            {mobile && run.steerable && !steerOpen ? (
              <button type="button" onClick={() => setSteerOpen(true)}>
                {t.steerButton}
              </button>
            ) : (
              <Link className="btn" to={"/runs/" + encodeURIComponent(run.id)}>
                {t.viewRunLog}
              </Link>
            )}
            <button type="button" className="danger" disabled={busy} onClick={() => setConfirmStopTurn(true)}>
              {t.stopTurn}
            </button>
          </div>
        )
      )}

      {/* 3-cell human-readable metric strip (no kernel jargon!) */}
      <div className="flow-metrics">
        <div className="flow-metric">
          <small>{t.metricTurns}</small>
          <b>{maxTurns > 0 ? `${turnsUsed} / ${maxTurns}` : `${turnsUsed}`}</b>
        </div>
        <div className="flow-metric">
          <small>{t.metricRework}</small>
          <b className={rework > 0 ? "warn" : undefined}>
            {maxRework > 0 ? t.timesSuffix(rework, maxRework) : `${rework}`}
          </b>
        </div>
        {blockers.length > 0 ? (
          <div className="flow-metric">
            <small>{t.metricBlockers}</small>
            <b className="bad">{t.blockerCount(blockers.length)}</b>
          </div>
        ) : (
          <div className="flow-metric">
            <small>{t.metricIdle}</small>
            <b className={idle > 0 ? "warn" : undefined}>
              {maxIdle > 0 ? t.timesSuffix(idle, maxIdle) : `${idle} / ${t.noLimit}`}
            </b>
          </div>
        )}
      </div>

      {/* Flow controls: pause/resume, +5 turns, stop flow */}
      {!ended && (
        confirmStopFlow ? (
          <ConfirmInline
            consequence={t.stopFlowAsk}
            action={t.stopFlow}
            danger
            onCancel={() => setConfirmStopFlow(false)}
            onConfirm={() => {
              setConfirmStopFlow(false);
              void postAction(base + "/stop", {});
            }}
          />
        ) : (
          <div className="flow-btn-row3">
            {paused ? (
              <button type="button" className="primary" disabled={busy} onClick={() => void postAction(base + "/resume")}>
                {t.resume}
              </button>
            ) : (
              <button type="button" disabled={busy} onClick={() => void postAction(base + "/pause")}>
                {t.pause}
              </button>
            )}
            <button type="button" disabled={busy} onClick={() => void postAction(base + "/budget", { add_turns: 5 })}>
              {t.addTurns}
            </button>
            <button type="button" className="danger" disabled={busy} onClick={() => setConfirmStopFlow(true)}>
              {t.stopFlow}
            </button>
          </div>
        )
      )}

      {/* External approvals (formerly "效果许可") */}
      {view.permits.length > 0 && (
        <div className="flow-permits">
          <div className="flow-permits-head">
            <span>{t.permitsTitle}</span>
            <span className="sub">{t.permitsCount(view.permits.length)}</span>
          </div>
          <ul className="flow-permit-list">
            {view.permits.map((p) => (
              <li key={p.id} className="flow-permit-row">
                <span className="line-1">
                  <Val k="askClass" id={p.effect} />
                </span>
                <span className="actions" style={{ margin: 0 }}>
                  <span className={"badge " + (p.state === "asked" ? "bad" : p.state === "used" || p.state === "granted" ? "ok" : "plain")}>
                    {t.permitState[p.state] ?? p.state}
                  </span>
                  {(p.state === "granted" || p.state === "asked") && (
                    <button type="button" className="quiet" disabled={busy} onClick={() => void postAction("/permits/" + encodeURIComponent(p.id) + "/revoke")}>
                      {t.revoke}
                    </button>
                  )}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* Quick navigation links */}
      <div className="actions" style={{ margin: 0 }}>
        {isUnit && (
          <Link className="btn" to={"/flows/" + encodeURIComponent(selectedUnit!.item!)}>
            {t.openUnitFlow}
          </Link>
        )}
        <Link className="btn" to={"/items/" + encodeURIComponent(targetFlowId)}>
          {t.openItem}
        </Link>
      </div>

      {err != null && <ErrorNote error={err} />}
    </div>
  );
}
