/**
 * Turn-end tracker for flow turns run in the main session by wake (Appendix A.4, design §7.3, W29).
 *
 * When the wake poller posts a delivery that carries `turn` (a flow turn) into a thread, it registers it here. Alma fires
 * `chat.message.didReceive` once per generation, after the whole tool loop, with `response.finishReason` (raw) and
 * `response.finishReasonNormalized` (verified against Alma's bundled server, SPIKE-WAKE-TURN-END). The first final
 * response on that thread ends the turn: the tracker calls `apa flow turn-ended <turn>` once. When the turn already
 * reported its result the kernel answers `{"noop": true}`; when it did not, the flow engine closes the turn and starts
 * one supplementary turn. The tracker only reports; every decision is the kernel's.
 *
 * Known limit: the registry lives in memory. After a plugin restart a pending turn falls back to the turn's time limit.
 */
import { CLI_TIMEOUT_MS, runApa } from "./apa.mjs";

/** Finish reasons that mean the model stopped to call tools, not that the turn ended. */
const NOT_FINAL = new Set(["tool-calls", "tool_calls", "tool_use", "tool-use"]);

/** Whether a didReceive input is the final answer of a turn. */
export function isFinal(input) {
  const r = input?.response;
  const reason = r?.finishReasonNormalized ?? r?.finishReason;
  return typeof reason === "string" && reason !== "" && !NOT_FINAL.has(reason);
}

export function createTurnEndTracker({ runApaFn = runApa, config = null, baseEnv = process.env, logger = console } = {}) {
  /** threadId → { turn, delivery, postedAt }; one per thread, the latest wins. */
  const pending = new Map();

  function posted(threadId, turn, delivery = "") {
    const t = String(threadId || "").trim();
    if (!t || !turn) return;
    pending.set(t, { turn: String(turn), delivery: String(delivery || ""), postedAt: Date.now() });
  }

  async function onMessageDidReceive(input) {
    const threadId = String(input?.threadId || "");
    const p = pending.get(threadId);
    if (!p || !isFinal(input)) return;
    pending.delete(threadId);
    try {
      const res = await runApaFn(["flow", "turn-ended", p.turn], { threadId, config, baseEnv, timeoutMs: CLI_TIMEOUT_MS });
      if (res && res.ok === false) logger.warn?.(`[apa-alma] flow turn-ended ${p.turn}: exit ${res.exit_code} ${String(res.stderr || "").slice(0, 200)}`);
    } catch (err) {
      logger.warn?.(`[apa-alma] flow turn-ended ${p.turn} failed: ${err?.message || err}`);
    }
  }

  return { posted, onMessageDidReceive, pending };
}
