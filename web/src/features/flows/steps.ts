import type { Lang } from "../../app/i18n";
import type { RunLiveness } from "../../app/liveness";
import { strings } from "./strings";
import type { ActiveRunRef, FlowRisk, FlowStepDef, FlowSummary, FlowView, TurnView, UnitView } from "./types";

export type StepStatus = "done" | "skipped" | "current" | "pending";
export type SkipReason =
  | "small_change_large"
  | "small_change_small"
  | "no_rework"
  | "verify_passed"
  | "findings_clear"
  | "branch_not_taken";

export interface StepStatusInfo {
  step: FlowStepDef;
  index: number;
  status: StepStatus;
  turns: TurnView[];
  gateResult?: "pass" | "fail";
  skippedSteps?: { id: string; reason: SkipReason }[];
  skipReason?: SkipReason;
}

export type TimelineEntry =
  | { kind: "turn"; key: string; stepId: string; turn: TurnView; isCurrent: boolean }
  | { kind: "gate"; key: string; step: FlowStepDef; result: "pass" | "fail"; skippedSteps: { id: string; reason: SkipReason }[] }
  | { kind: "expand"; key: string; step: FlowStepDef; status: StepStatus; units: UnitView[] }
  | { kind: "wait"; key: string; step: FlowStepDef; status: StepStatus };

const RISK_ORDER: Record<FlowRisk, number> = { stuck: 0, needs_you: 1, normal: 2 };

/** Returns all active runs of a flow summary that liveness currently flags as silent. */
export function silentRunsOf(flow: FlowSummary, liveness: Record<string, RunLiveness>): ActiveRunRef[] {
  return (flow.active_runs ?? []).filter((r) => liveness[r.run]?.silent);
}

/** Effective risk bucket of a flow summary, promoting to "stuck" if any active run is silent. */
export function effectiveRisk(flow: FlowSummary, liveness: Record<string, RunLiveness>): FlowRisk {
  if (flow.risk === "stuck" || silentRunsOf(flow, liveness).length > 0) return "stuck";
  if (flow.risk === "needs_you" || flow.phase === "needs_input" || flow.phase === "review" || (flow.units?.needs_owner ?? 0) > 0) {
    return "needs_you";
  }
  return "normal";
}

/** Sorts top-level flows by risk priority (stuck -> needs_you -> normal), then most recently updated. */
export function sortFlows(flows: FlowSummary[], liveness: Record<string, RunLiveness>): FlowSummary[] {
  return [...flows].sort((a, b) => {
    const ra = RISK_ORDER[effectiveRisk(a, liveness)];
    const rb = RISK_ORDER[effectiveRisk(b, liveness)];
    if (ra !== rb) return ra - rb;
    return Date.parse(b.updated_at) - Date.parse(a.updated_at);
  });
}

/** Formats a duration in milliseconds concisely in Chinese or English. */
export function formatDuration(ms: number, lang: Lang): string {
  const t = strings[lang];
  const sec = Math.max(0, Math.floor(ms / 1000));
  if (sec < 60) return t.durSec(sec);
  const min = Math.floor(sec / 60);
  if (min < 60) return t.durMin(min);
  const hr = Math.floor(min / 60);
  if (hr < 24) return t.durHrMin(hr, min % 60);
  return t.durDayHr(Math.floor(hr / 24), hr % 24);
}

/** Elapsed duration from an ISO timestamp to `now` (epoch ms). */
export function elapsed(iso: string | undefined, now: number, lang: Lang): string {
  if (!iso) return "";
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "";
  return formatDuration(Math.max(0, now - t), lang);
}

/**
 * Derives each playbook step's status (done | skipped | current | pending), automatic gate outcomes,
 * and human-readable skip reasons directly from the flow's graph, state, turns and units.
 */
export function computeStepStates(view: FlowView): StepStatusInfo[] {
  const steps = view.flow.graph?.steps ?? [];
  if (steps.length === 0) return [];

  const ended = view.phase === "done" || view.phase === "dropped" || view.phase === "review";
  const curStep = view.flow.state.step;
  const curIdx = steps.findIndex((s) => s.id === curStep);

  // Prefer current generation turns; fall back to all turns when ended or when earlier gen turns are all we have.
  const gen = view.flow.state.gen;
  const turnsByStep = new Map<string, TurnView[]>();
  const allTurnsByStep = new Map<string, TurnView[]>();
  for (const tv of view.turns) {
    if (!tv.step) continue;
    const all = allTurnsByStep.get(tv.step) ?? [];
    all.push(tv);
    allTurnsByStep.set(tv.step, all);
    if (!tv.older || tv.gen === gen) {
      const cur = turnsByStep.get(tv.step) ?? [];
      cur.push(tv);
      turnsByStep.set(tv.step, cur);
    }
  }

  const reached = new Set<string>();
  for (const [id, list] of turnsByStep) {
    if (list.length > 0) reached.add(id);
  }
  if (curStep) reached.add(curStep);
  if (view.units.length > 0) {
    const exp = steps.find((s) => s.expand);
    if (exp) reached.add(exp.id);
  }

  const maxReachedIdx = steps.reduce((mx, s, idx) => (reached.has(s.id) ? Math.max(mx, idx) : mx), -1);
  const doneOrPassed = (idx: number) => (ended && view.phase !== "dropped") || idx < curIdx || idx < maxReachedIdx;

  // First pass: determine raw status & gate results.
  const infos: StepStatusInfo[] = steps.map((step, index) => ({
    step,
    index,
    status: "pending",
    turns: turnsByStep.get(step.id) ?? (ended ? (allTurnsByStep.get(step.id) ?? []) : []),
  }));

  const skippedByGate = new Map<string, SkipReason>();

  // Evaluate gates first so skipped branch targets get accurate reasons.
  for (let i = 0; i < infos.length; i++) {
    const info = infos[i];
    const s = info.step;
    if (!s.gate) continue;
    if (!ended && s.id === curStep) {
      info.status = "current";
      continue;
    }
    const passTarget = s.on?.pass;
    const failTarget = s.on?.fail;
    const passReached = passTarget ? reached.has(passTarget) || (passTarget === "done" && view.phase === "done") : false;
    const failReached = failTarget ? reached.has(failTarget) : false;

    if (passReached || failReached || doneOrPassed(i)) {
      info.status = "done";
      // Decide which branch won: if fail target ran and pass target didn't (or is later after fail), fail won.
      const passIdx = passTarget ? steps.findIndex((x) => x.id === passTarget) : -1;
      const failIdx = failTarget ? steps.findIndex((x) => x.id === failTarget) : -1;
      let result: "pass" | "fail";
      if (passReached && !failReached) {
        result = "pass";
      } else if (failReached && !passReached) {
        result = "fail";
      } else if (passIdx >= 0 && failIdx >= 0 && failIdx < passIdx) {
        // e.g. classify(small_change): pass -> merge, fail -> review -> ... -> merge; if review ran, fail won!
        result = failReached ? "fail" : "pass";
      } else {
        result = "pass";
      }
      info.gateResult = result;
      info.skippedSteps = [];

      // Identify steps skipped because of this gate decision.
      if (s.gate === "small_change") {
        if (result === "pass") {
          // Skipped everything between gate and passTarget that never ran (e.g. review, fix).
          for (let j = i + 1; j < (passIdx >= 0 ? passIdx : infos.length); j++) {
            if (!reached.has(steps[j].id) && !steps[j].gate) {
              skippedByGate.set(steps[j].id, "small_change_small");
              info.skippedSteps.push({ id: steps[j].id, reason: "small_change_small" });
            }
          }
          if (failTarget && failIdx > passIdx && !reached.has(failTarget)) {
            skippedByGate.set(failTarget, "small_change_small");
            info.skippedSteps.push({ id: failTarget, reason: "small_change_small" });
          }
        } else if (passTarget && passIdx >= 0 && !reached.has(passTarget) && passIdx < failIdx) {
          // e.g. pr-review: pass -> review_light, fail -> review; fail won so review_light was skipped!
          skippedByGate.set(passTarget, "small_change_large");
          info.skippedSteps.push({ id: passTarget, reason: "small_change_large" });
        }
      } else if (s.gate === "findings_clear") {
        if (result === "pass" && failTarget && !reached.has(failTarget)) {
          skippedByGate.set(failTarget, "findings_clear");
          info.skippedSteps.push({ id: failTarget, reason: "findings_clear" });
        }
      } else {
        const untaken = result === "pass" ? failTarget : passTarget;
        if (untaken && !reached.has(untaken) && steps.some((x) => x.id === untaken)) {
          skippedByGate.set(untaken, "branch_not_taken");
          info.skippedSteps.push({ id: untaken, reason: "branch_not_taken" });
        }
      }
    }
  }

  // Second pass: assign remaining step statuses.
  for (let i = 0; i < infos.length; i++) {
    const info = infos[i];
    const s = info.step;
    if (s.gate) continue;

    if (!ended && s.id === curStep) {
      info.status = "current";
      continue;
    }
    if (skippedByGate.has(s.id)) {
      info.status = "skipped";
      info.skipReason = skippedByGate.get(s.id);
      continue;
    }
    if (info.turns.length > 0) {
      info.status = "done";
      continue;
    }
    if (s.expand && view.units.length > 0) {
      const allSettled = view.units.every((u) => u.state === "done" || u.state === "dropped" || u.state === "skipped");
      info.status = !ended && s.id === curStep ? "current" : allSettled || doneOrPassed(i) ? "done" : "current";
      continue;
    }
    if (s.wait && doneOrPassed(i)) {
      info.status = "done";
      continue;
    }
    // Steps skipped without a gate (e.g. fix when review passed, rollback when verify passed).
    if (doneOrPassed(i)) {
      info.status = "skipped";
      if (s.id === "fix") info.skipReason = "no_rework";
      else if (s.id === "rollback") info.skipReason = "verify_passed";
      else if (s.id === "await_update") info.skipReason = "findings_clear";
      else info.skipReason = "branch_not_taken";
      continue;
    }
    // Also mark rollback skipped when publish was reached or completed in release playbook.
    if (s.id === "rollback" && (reached.has("publish") || view.phase === "done")) {
      info.status = "skipped";
      info.skipReason = "verify_passed";
      continue;
    }
    info.status = "pending";
  }

  return infos;
}

/** Derives inline mini step statuses for a unit subflow. */
export function computeUnitSteps(u: UnitView): { id: string; status: StepStatus }[] {
  const steps = u.steps ?? [];
  if (steps.length === 0) return [];
  const curIdx = u.step ? steps.indexOf(u.step) : -1;
  if (u.state === "done") {
    return steps.map((id) => ({
      id,
      status: id === "fix" && (u.rework ?? 0) === 0 ? "skipped" : "done",
    }));
  }
  return steps.map((id, i) => {
    if (i === curIdx && u.state === "running") return { id, status: "current" };
    if (curIdx >= 0 && i < curIdx) return { id, status: "done" };
    return { id, status: "pending" };
  });
}

/**
 * Builds the execution timeline ("经过") matching actual turns with automatic gates, skipped-step notes,
 * unit expansion blocks, and wait steps in execution order.
 */
export function buildTimeline(view: FlowView, stepStates: StepStatusInfo[]): TimelineEntry[] {
  const entries: TimelineEntry[] = [];
  const steps = view.flow.graph?.steps ?? [];
  const ended = view.phase === "done" || view.phase === "dropped";
  const activeTurnId = !ended ? view.flow.state.turn?.id : undefined;

  // Coordinator flows (no playbook graph): list turns directly.
  if (steps.length === 0) {
    for (const tv of view.turns) {
      entries.push({ kind: "turn", key: tv.id, stepId: tv.step || "turn", turn: tv, isCurrent: tv.id === activeTurnId });
    }
    return entries;
  }

  const emittedGates = new Set<string>();
  const emittedExpand = new Set<string>();
  const emittedWaits = new Set<string>();
  const stepById = new Map(stepStates.map((s) => [s.step.id, s]));

  // Walk turns chronologically, inserting any completed gates/expands that sit right after a step!
  const currentGenTurns = view.turns.filter((t) => !t.older);
  const olderTurns = view.turns.filter((t) => t.older);
  const orderedTurns = [...olderTurns, ...currentGenTurns];

  for (const tv of orderedTurns) {
    entries.push({
      kind: "turn",
      key: tv.id,
      stepId: tv.step || "turn",
      turn: tv,
      isCurrent: tv.id === activeTurnId,
    });
    if (tv.older) continue;
    // Check if the next step in the graph after tv.step is a completed gate or expand step.
    const stInfo = tv.step ? stepById.get(tv.step) : undefined;
    if (!stInfo) continue;
    let nextIdx = stInfo.index + 1;
    while (nextIdx < stepStates.length) {
      const next = stepStates[nextIdx];
      if (next.step.gate && next.status === "done" && !emittedGates.has(next.step.id)) {
        emittedGates.add(next.step.id);
        entries.push({
          kind: "gate",
          key: "gate:" + next.step.id,
          step: next.step,
          result: next.gateResult ?? "pass",
          skippedSteps: next.skippedSteps ?? [],
        });
        nextIdx++;
        continue;
      }
      if (next.step.expand && (next.status === "current" || next.status === "done") && !emittedExpand.has(next.step.id)) {
        emittedExpand.add(next.step.id);
        entries.push({
          kind: "expand",
          key: "expand:" + next.step.id,
          step: next.step,
          status: next.status,
          units: view.units,
        });
        nextIdx++;
        continue;
      }
      break;
    }
  }

  // Emit any remaining done/current gate, expand, or wait steps that weren't triggered after a turn.
  for (const info of stepStates) {
    if (info.step.gate && info.status === "done" && !emittedGates.has(info.step.id)) {
      emittedGates.add(info.step.id);
      entries.push({
        kind: "gate",
        key: "gate:" + info.step.id,
        step: info.step,
        result: info.gateResult ?? "pass",
        skippedSteps: info.skippedSteps ?? [],
      });
    } else if (info.step.expand && (info.status === "current" || info.status === "done") && !emittedExpand.has(info.step.id)) {
      emittedExpand.add(info.step.id);
      entries.push({
        kind: "expand",
        key: "expand:" + info.step.id,
        step: info.step,
        status: info.status,
        units: view.units,
      });
    } else if (info.step.wait && info.status === "current" && !emittedWaits.has(info.step.id)) {
      emittedWaits.add(info.step.id);
      entries.push({
        kind: "wait",
        key: "wait:" + info.step.id,
        step: info.step,
        status: info.status,
      });
    }
  }

  return entries;
}
