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

test("a flow turn's known thread is registered before the post, withdrawn when the post fails, moved when it lands elsewhere", async () => {
  const t = createTurnEndTracker({ runApaFn: async () => ({ ok: true }), logger: {} });
  let during = null;
  const make = (deliverFn) => createWakeService({
    config: { wakeMode: "thread", wakeThreadId: "th_main" },
    baseEnv: { APA_KEY_FILE: "/dev/null" },
    apaHttpFn: async () => ({ ok: true }),
    deliverFn,
    onTurnPosted: t.posted,
    onTurnWithdrawn: t.withdraw,
    logger: {},
  });
  await make(async () => { during = t.pending.get("th_main")?.turn; return { target: "thread", threadId: "th_main" }; })
    .handleDelivery({ id: "wake_run_1", class: "wake", run: "run_1", item: "itm_t1", turn: "itm_t1", version: 1, text: "turn" });
  assert.equal(during, "itm_t1", "registered before deliverFn returned");
  assert.equal(t.pending.get("th_main")?.turn, "itm_t1");
  t.pending.clear();

  await assert.rejects(make(async () => { throw new Error("thread gone"); })
    .handleDelivery({ id: "wake_run_2", class: "wake", run: "run_2", item: "itm_t2", turn: "itm_t2", version: 1, text: "turn" }));
  assert.equal(t.pending.size, 0, "a failed post leaves nothing registered");

  await make(async () => ({ target: "origin-thread", threadId: "th_origin" }))
    .handleDelivery({ id: "wake_run_3", class: "wake", run: "run_3", item: "itm_t3", turn: "itm_t3", version: 1, text: "turn" });
  assert.deepEqual([...t.pending.keys()], ["th_origin"]);
});

test("in inbound mode a wakeThreadId left from thread mode is not registered before the post, nor after it", async () => {
  const t = createTurnEndTracker({ runApaFn: async () => ({ ok: true }), logger: {} });
  let during = null;
  const wake = createWakeService({
    config: { wakeMode: "inbound", wakeThreadId: "th_old" },
    baseEnv: { APA_KEY_FILE: "/dev/null" },
    apaHttpFn: async () => ({ ok: true }),
    deliverFn: async () => { during = t.pending.size; return { target: "inbound" }; },
    onTurnPosted: t.posted,
    onTurnWithdrawn: t.withdraw,
    logger: {},
  });
  await wake.handleDelivery({ id: "wake_run_1", class: "wake", run: "run_1", item: "itm_t1", turn: "itm_t1", version: 1, text: "turn" });
  assert.equal(during, 0, "nothing registered on the old thread before the post");
  assert.equal(t.pending.size, 0, "nothing falls back to the old thread after it");
});
