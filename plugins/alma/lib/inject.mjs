/**
 * Standing instructions and per-turn incremental ledger injection
 * (`chat.message.willSend`) for Alma.
 *
 * Conventions (Appendix A.1):
 * - Standing instructions come verbatim from `apa guide --template` (<= 2s timeout).
 * - Per-turn incremental context comes verbatim from
 *   `apa context --session <threadId> --scope cwd --format inject` (<= 2s timeout).
 *   On the first turn of an existing thread after plugin startup, `--in-flight`
 *   is included so uncompleted external dispatches are surfaced once.
 * - Any failure or timeout passes through silently and never blocks the user turn.
 * - Alma does not emit `chat.system.transform` to plugins (only shell hooks see it),
 *   so the first `chat.message.willSend` for a thread in this process prepends the
 *   standing instructions once.
 */
import { INJECT_TIMEOUT_MS, runApa } from "./apa.mjs";
import { DELEGATE_GUIDANCE, isPreferDelegateEnabled } from "./prefer_delegate.mjs";

export function createInjector({ runApaFn = runApa, timeoutMs = INJECT_TIMEOUT_MS, baseEnv = process.env, config = null, logger = console } = {}) {
  const seenThreads = new Set();
  const systemInjectedThreads = new Set();

  async function fetchGuide(threadId) {
    const res = await runApaFn(["guide", "--template"], {
      threadId,
      timeoutMs,
      baseEnv,
    });
    return res.ok && res.stdout ? res.stdout : "";
  }

  /**
   * Hook: `chat.message.willSend`
   * Prepends incremental ledger context (and the standing instructions once per thread)
   * to the outgoing user message.
   */
  async function onMessageWillSend(input, output) {
    try {
      const threadId = input?.threadId || "";
      if (!threadId) return;

      const blocks = [];

      // Standing instructions (and opt-in delegate guidance when enabled) once per thread.
      if (!systemInjectedThreads.has(threadId)) {
        let fallbackInjected = false;
        if (isPreferDelegateEnabled(baseEnv, config)) {
          blocks.push(DELEGATE_GUIDANCE);
          fallbackInjected = true;
        }
        const guide = await fetchGuide(threadId);
        if (guide) {
          blocks.push(guide);
          fallbackInjected = true;
        }
        if (fallbackInjected) {
          systemInjectedThreads.add(threadId);
        }
      }

      const args = ["context", "--session", String(threadId), "--scope", "cwd", "--format", "inject"];
      if (!seenThreads.has(threadId)) {
        args.push("--in-flight");
        seenThreads.add(threadId);
      }

      const ctxRes = await runApaFn(args, {
        threadId,
        timeoutMs,
        baseEnv,
      });
      if (ctxRes.ok && ctxRes.stdout) {
        blocks.push(ctxRes.stdout);
      }

      if (blocks.length === 0) return;

      const prefix = blocks.join("\n\n");
      const currentContent = output?.content ?? input?.content ?? "";
      if (currentContent) {
        output.content = `${prefix}\n\n${currentContent}`;
      } else if (Array.isArray(input?.parts)) {
        output.parts = [{ type: "text", text: prefix }, ...input.parts];
      }
    } catch (err) {
      logger.warn?.("[apa-alma] chat.message.willSend skipped:", err?.message || err);
    }
  }

  function clearThread(threadId) {
    seenThreads.delete(threadId);
    systemInjectedThreads.delete(threadId);
  }

  return {
    onMessageWillSend,
    clearThread,
    fetchGuide,
  };
}
