/**
 * Per-run token usage for Alma (`<run_dir>/usage.json`, matching declaration.json headless.usage).
 *
 * Hooked into `chat.message.didReceive`: when the thread is bound to an APA background run, the model's
 * `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens` and `model` are added up in the run's
 * directory. Conversations are not sent to APA from here: the daily review reads them afterwards through the
 * exporter (`export/alma-apa-export`).
 */
import fs from "node:fs";
import path from "node:path";
import { getBinding, runDirs } from "./headless.mjs";

export const USAGE_FILE = "usage.json";

/**
 * Add usage from one Alma model response (or subagent completion) into `<run_dir>/usage.json`.
 */
export function recordRunUsage(threadId, { usage, model } = {}, env = process.env) {
  if (!threadId || !usage || typeof usage !== "object") return false;
  let ctx;
  try {
    ctx = runDirs(threadId, env);
  } catch {
    return false;
  }
  const usagePath = path.join(ctx.run_dir, USAGE_FILE);
  let total = {};
  try {
    total = JSON.parse(fs.readFileSync(usagePath, "utf8"));
  } catch {
    total = {};
  }
  const inputTokens = Number(usage.promptTokens ?? usage.inputTokens ?? usage.input_tokens ?? 0) || 0;
  const outputTokens = Number(usage.completionTokens ?? usage.outputTokens ?? usage.output_tokens ?? 0) || 0;
  const cacheReadTokens = Number(usage.cachedInputTokens ?? usage.cacheReadTokens ?? usage.cache_read_tokens ?? 0) || 0;
  const cacheWriteTokens = Number(usage.cacheWriteInputTokens ?? usage.cacheWriteTokens ?? usage.cache_write_tokens ?? 0) || 0;

  total.input_tokens = (Number(total.input_tokens) || 0) + inputTokens;
  total.output_tokens = (Number(total.output_tokens) || 0) + outputTokens;
  total.cache_read_tokens = (Number(total.cache_read_tokens) || 0) + cacheReadTokens;
  total.cache_write_tokens = (Number(total.cache_write_tokens) || 0) + cacheWriteTokens;
  if (model) {
    total.model = String(model);
  }

  fs.mkdirSync(path.dirname(usagePath), { recursive: true });
  const tmp = `${usagePath}.${process.pid}.${Date.now()}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(total, null, 2), "utf8");
  fs.renameSync(tmp, usagePath);
  return true;
}

/** The `chat.message.didReceive` handler: record usage when the thread is a bound APA run. */
export function createUsageRecorder({ baseEnv = process.env, logger = console } = {}) {
  return {
    onMessageDidReceive(input) {
      const threadId = String(input?.threadId || "");
      const usage = input?.response?.usage;
      if (!threadId || !usage) return;
      let bound = false;
      try {
        bound = Boolean(getBinding(threadId, baseEnv));
      } catch {
        bound = false;
      }
      if (!bound) return;
      try {
        recordRunUsage(threadId, { usage, model: input?.model || input?.message?.model || "" }, baseEnv);
      } catch (err) {
        logger.warn?.("[apa-alma] failed to write usage.json:", err?.message || err);
      }
    },
  };
}
