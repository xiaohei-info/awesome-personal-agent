// Flow turns woken in the main session report their end once (SPIKE-WAKE-TURN-END): the wake poller registers the
// thread it posted a flow turn to; the first final chat.message.didReceive on that thread calls apa flow turn-ended.
import assert from "node:assert/strict";
import test from "node:test";
import { createTurnEndTracker, isFinal } from "../lib/turn_end.mjs";
import { createWakeService } from "../lib/wake.mjs";

test("only a final answer ends a turn: a tool-call step does not", () => {
  assert.equal(isFinal({ response: { finishReason: "stop" } }), true);
  assert.equal(isFinal({ response: { finishReason: "end_turn", finishReasonNormalized: "stop" } }), true);
  assert.equal(isFinal({ response: { finishReasonNormalized: "tool-calls" } }), false);
  assert.equal(isFinal({ response: {} }), false);
  assert.equal(isFinal({}), false);
});

test("the first final answer on the turn's thread reports turn-ended once; other threads are ignored", async () => {
  const calls = [];
  const t = createTurnEndTracker({ runApaFn: async (args, opts) => { calls.push({ args, threadId: opts.threadId }); return { ok: true }; }, logger: {} });
  t.posted("th_main", "itm_turn1", "wake_run_1");
  await t.onMessageDidReceive({ threadId: "th_other", response: { finishReason: "stop" } });
  await t.onMessageDidReceive({ threadId: "th_main", response: { finishReasonNormalized: "tool-calls" } });
  assert.equal(calls.length, 0);
  await t.onMessageDidReceive({ threadId: "th_main", response: { finishReason: "stop" } });
  await t.onMessageDidReceive({ threadId: "th_main", response: { finishReason: "stop" } });
  assert.deepEqual(calls, [{ args: ["flow", "turn-ended", "itm_turn1"], threadId: "th_main" }]);
});

test("the wake poller registers a flow turn's thread after posting it, and only flow turns", async () => {
  const seen = [];
  const wake = createWakeService({
    config: { wakeMode: "thread", wakeThreadId: "th_main" },
    baseEnv: { APA_KEY_FILE: "/dev/null" },
    apaHttpFn: async () => ({ ok: true }),
    deliverFn: async () => ({ target: "thread", threadId: "th_main" }),
    onTurnPosted: (thread, turn, delivery) => seen.push([thread, turn, delivery]),
    logger: {},
  });
  await wake.handleDelivery({ id: "wake_run_1", class: "wake", run: "run_1", item: "itm_turn1", turn: "itm_turn1", flow: "itm_flow", version: 1, text: "turn" });
  await wake.handleDelivery({ id: "wake_run_2", class: "wake", run: "run_2", item: "itm_x", version: 1, text: "plain wake" });
  assert.deepEqual(seen, [["th_main", "itm_turn1", "wake_run_1"]]);
});
