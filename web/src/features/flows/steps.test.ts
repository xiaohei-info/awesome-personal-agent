import { describe, expect, it } from "vitest";
import { buildTimeline, computeStepStates, effectiveRisk, sortFlows } from "./steps";
import type { FlowSummary, FlowView } from "./types";

describe("flow step states and sorting", () => {
  it("marks untaken branch steps skipped with gate reason on pr-review (large change)", () => {
    const view: FlowView = {
      id: "f1",
      title: "PR #704",
      phase: "open",
      subjects: ["pr:704"],
      guaranteed: true,
      permits: [],
      units: [],
      turns: [
        { id: "t1", no: 1, gen: 1, step: "ack", executor: "e1", phase: "done", conclusion: "advance", summary: "acked", created_at: "2026-12-14T10:00:00Z" },
        { id: "t2", no: 2, gen: 1, step: "review", executor: "e2", phase: "open", created_at: "2026-12-14T10:02:00Z" },
      ],
      flow: {
        driver: "playbook",
        playbook: "pr-review",
        budget: { max_turns: 20, max_again: 3, max_idle: 2 },
        graph: {
          steps: [
            { id: "ack", role: "responder", on: { advance: "classify" } },
            { id: "classify", gate: "small_change", on: { pass: "review_light", fail: "review" } },
            { id: "review_light", role: "reviewer_light", on: { advance: "reply" } },
            { id: "review", role: "reviewer", on: { advance: "reply" } },
            { id: "reply", role: "responder" },
          ],
        },
        state: {
          step: "review",
          gen: 1,
          turns: 2,
          idle: 0,
          change: { files: 28, additions: 1420, deletions: 86 },
        },
      },
    };

    const states = computeStepStates(view);
    expect(states.map((s) => [s.step.id, s.status])).toEqual([
      ["ack", "done"],
      ["classify", "done"],
      ["review_light", "skipped"],
      ["review", "current"],
      ["reply", "pending"],
    ]);
    expect(states[1].gateResult).toBe("fail");
    expect(states[2].skipReason).toBe("small_change_large");

    const timeline = buildTimeline(view, states);
    expect(timeline.map((e) => e.kind)).toEqual(["turn", "gate", "turn"]);
    if (timeline[1].kind === "gate") {
      expect(timeline[1].skippedSteps).toEqual([{ id: "review_light", reason: "small_change_large" }]);
    }
  });

  it("marks review and fix skipped when small_change passes on change-delivery", () => {
    const view: FlowView = {
      id: "f2",
      title: "Small fix",
      phase: "open",
      subjects: [],
      guaranteed: true,
      permits: [],
      units: [],
      turns: [
        { id: "t1", no: 1, gen: 1, step: "implement", executor: "e1", phase: "done", conclusion: "advance", summary: "done", created_at: "2026-12-14T10:00:00Z" },
      ],
      flow: {
        driver: "playbook",
        playbook: "change-delivery",
        budget: { max_turns: 20, max_again: 3, max_idle: 2 },
        graph: {
          steps: [
            { id: "implement", role: "implementer", on: { advance: "classify" } },
            { id: "classify", gate: "small_change", on: { pass: "merge", fail: "review" } },
            { id: "review", role: "reviewer", on: { advance: "merge", again: "fix" } },
            { id: "fix", role: "implementer", on: { advance: "review" } },
            { id: "merge", role: "implementer", on: { advance: "train" } },
            { id: "train", wait: "release_train" },
          ],
        },
        state: { step: "merge", gen: 1, turns: 1, idle: 0 },
      },
    };

    const states = computeStepStates(view);
    expect(states.map((s) => [s.step.id, s.status])).toEqual([
      ["implement", "done"],
      ["classify", "done"],
      ["review", "skipped"],
      ["fix", "skipped"],
      ["merge", "current"],
      ["train", "pending"],
    ]);
  });

  it("promotes flows with silent liveness to stuck and orders stuck -> needs_you -> normal", () => {
    const base = { driver: "playbook", gen: 1, turns: 1, updated_at: "2026-12-14T10:00:00Z" };
    const list: FlowSummary[] = [
      { ...base, id: "normal", title: "Normal", phase: "open", risk: "normal", active_runs: [{ run: "r_ok" }] },
      { ...base, id: "needs", title: "Needs", phase: "needs_input", risk: "needs_you" },
      { ...base, id: "quiet", title: "Quiet", phase: "open", risk: "normal", active_runs: [{ run: "r_silent", unit: "u3", step: "fix" }] },
    ];
    const liveness = {
      r_ok: { state: "fresh" as const, silent: false },
      r_silent: { state: "fresh" as const, silent: true, last_action: "bash: go test" },
    };

    expect(effectiveRisk(list[2], liveness)).toBe("stuck");
    expect(sortFlows(list, liveness).map((f) => f.id)).toEqual(["quiet", "needs", "normal"]);
  });
});
