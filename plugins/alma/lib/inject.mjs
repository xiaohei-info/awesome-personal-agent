/**
 * Standing instructions (`chat.system.transform`) and per-turn incremental
 * ledger injection (`chat.message.willSend`) for Alma.
 *
 * Conventions (Appendix A.1):
 * - Standing instructions come verbatim from `apa guide --template` (<= 2s timeout).
 * - Per-turn incremental context comes verbatim from
 *   `apa context --session <threadId> --scope cwd --format inject` (<= 2s timeout).
 *   On the first turn of an existing thread after plugin startup, `--in-flight`
 *   is included so uncompleted external dispatches are surfaced once.
 * - Any failure or timeout passes through silently and never blocks the user turn.
 * - Note: If Alma's runtime does not emit `chat.system.transform` for a thread,
 *   the first `chat.message.willSend` for that thread prepends the standing
 *   instructions once so the model still receives them.
 */
import { INJECT_TIMEOUT_MS, runApa } from "./apa.mjs";
import { DELEGATE_GUIDANCE, isPreferDelegateEnabled, rewriteSystemPromptForDelegate } from "./prefer_delegate.mjs";

export function createInjector({ runApaFn = runApa, timeoutMs = INJECT_TIMEOUT_MS, baseEnv = process.env, config = null, logger = console } = {}) {
  const seenThreads = new Set();
  const systemInjectedThreads = new Set();
  let cachedGuide = null;

  async function fetchGuide(threadId = "") {
    if (cachedGuide && !threadId) {
      return cachedGuide;
    }
    const res = await runApaFn(["guide", "--template"], {
      threadId,
      timeoutMs,
      baseEnv,
    });
    if (!res.ok || !res.stdout) {
      return "";
    }
    if (!threadId) {
      cachedGuide = res.stdout;
    }
    return res.stdout;
  }

  /**
   * Hook: `chat.system.transform`
   * 1. When `APA_ALMA_PREFER_DELEGATE` (or config `preferDelegate`) is enabled,
   *    replaces/overrides Alma's built-in herdr coding rule with `apa delegate --start` guidance.
   * 2. Appends APA standing instructions to `output.systemPrompt`.
   */
  async function onSystemTransform(input, output) {
    try {
      const threadId = input?.threadId || "";
      let currentPrompt = output?.systemPrompt ?? input?.systemPrompt ?? "";
      let modified = false;

      if (isPreferDelegateEnabled(baseEnv, config)) {
        const rewritten = rewriteSystemPromptForDelegate(currentPrompt);
        if (rewritten !== currentPrompt) {
          currentPrompt = rewritten;
          modified = true;
        }
      }

      const guide = await fetchGuide(threadId);
      if (guide && !currentPrompt.includes(guide)) {
        currentPrompt = currentPrompt ? `${currentPrompt}\n\n${guide}` : guide;
        modified = true;
      }

      if (modified) {
        output.systemPrompt = currentPrompt;
      }
      if (threadId && (guide || isPreferDelegateEnabled(baseEnv, config))) {
        systemInjectedThreads.add(threadId);
      }
    } catch (err) {
      logger.warn?.("[apa-alma] chat.system.transform skipped:", err?.message || err);
    }
  }

  /**
   * Hook: `chat.message.willSend`
   * Prepends incremental ledger context (and standing instructions once if
   * `chat.system.transform` did not run for this thread) to the outgoing user message.
   */
  async function onMessageWillSend(input, output) {
    try {
      const threadId = input?.threadId || "";
      if (!threadId) return;

      const blocks = [];

      // Fallback: if chat.system.transform was not invoked for this thread, inject guide
      // (and opt-in delegate guidance when enabled) once.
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
    onSystemTransform,
    onMessageWillSend,
    clearThread,
    fetchGuide,
  };
}
