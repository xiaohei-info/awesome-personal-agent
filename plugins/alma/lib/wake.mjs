/**
 * Opt-in APA wake & proactive notice poller for Alma.
 *
 * Flow (Appendix A.1, design §7.4, §13.6):
 * 1. Readiness check: enabled only when `APA_URL`, `APA_TOKEN`, and
 *    `APA_ALMA_WAKE=1` (or `APA_WAKE_THREAD_ID`) are configured.
 * 2. Polls `GET /v1/deliveries/next?wait=30` with the host's standing token.
 * 3. For `class: "wake"` deliveries carrying a `run` id:
 *    - Exchanges the run id for a short-lived run credential (`POST /v1/runs/{id}/credential`),
 *      kept in memory only (never injected into message text or host env).
 *    - Routes the kernel-rendered `delivery.text` into Alma via:
 *      a) `POST /api/threads/<APA_WAKE_THREAD_ID>/send` when an explicit thread id is configured, OR
 *      b) `POST /api/personal/inbound` (`source: "apa"`) / `alma personal inbound --source apa`
 *         so Alma routes it through the user's main personal conversation.
 *    - Acks (`POST /v1/deliveries/{id}/ack`) on success, or fails (`POST /v1/deliveries/{id}/fail`)
 *      on any error so the kernel retries with backoff.
 * 4. For run-less notices (reminders, briefs, decisions):
 *    - Routes `delivery.text` without credential exchange and deduplicates by delivery id
 *      within the process so a lost ack never double-injects.
 * 5. Exposes `apa_wake_cli` tool so the woken turn can run `apa` under the in-memory
 *    run credential (`APA_RUN` + `APA_TOKEN`), refreshing before expiry. Like the Hermes
 *    wake plugin it only serves runs this poller claimed; because every Alma thread shares
 *    this process it also refuses bound background runs and threads other than the one
 *    the wake was sent to (when Alma names it).
 */
import { CLI_TIMEOUT_MS, HTTP_TIMEOUT_MS, apaHttp, runApa } from "./apa.mjs";
import { getBinding } from "./run_context.mjs";

export const LONG_POLL_SECS = 30;
export const BACKOFF_MS = 5000;
export const REFRESH_MARGIN_MS = 30000;

export function wakeReadiness(env = process.env) {
  const missing = [];
  if (!env.APA_URL || !env.APA_TOKEN) {
    missing.push({
      zh: "未配置 APA_URL 或 APA_TOKEN",
      en: "APA_URL or APA_TOKEN is not set",
      how: {
        zh: "在 Alma 运行环境中设置 APA_URL 和 APA_TOKEN 后重启 Alma。",
        en: "Set APA_URL and APA_TOKEN in Alma's environment and restart Alma.",
      },
    });
  }
  const enabled = env.APA_ALMA_WAKE === "1" || env.APA_ALMA_WAKE === "true" || Boolean(env.APA_WAKE_THREAD_ID);
  if (!enabled) {
    missing.push({
      zh: "未开启 Alma 主动唤醒（APA_ALMA_WAKE=1 或 APA_WAKE_THREAD_ID）",
      en: "Alma wake is not enabled (set APA_ALMA_WAKE=1 or APA_WAKE_THREAD_ID)",
      how: {
        zh: "设置 APA_ALMA_WAKE=1（走 alma personal inbound）或设置 APA_WAKE_THREAD_ID=<主会话ID> 后重启 Alma。",
        en: "Set APA_ALMA_WAKE=1 (routes via personal inbound) or APA_WAKE_THREAD_ID=<threadId> and restart Alma.",
      },
    });
  }
  return { ready: missing.length === 0, missing };
}

export async function deliverToAlma(text, { env = process.env, fetchFn = fetch } = {}) {
  const apiBase = String(env.ALMA_API_URL || "http://127.0.0.1:23001").replace(/\/+$/, "");
  const threadId = env.APA_WAKE_THREAD_ID;

  if (threadId) {
    const resp = await fetchFn(`${apiBase}/api/threads/${encodeURIComponent(threadId)}/send`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ text }),
    });
    if (!resp.ok) {
      const detail = await resp.text().catch(() => "");
      throw new Error(`POST /api/threads/${threadId}/send failed (${resp.status}): ${detail.slice(0, 200)}`);
    }
    return { target: "thread", threadId };
  }

  // Default: route through Alma Personal Agent inbound API (same endpoint as `alma personal inbound --source apa`)
  const resp = await fetchFn(`${apiBase}/api/personal/inbound`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      source: "apa",
      from: "apa",
      subject: "APA wake",
      text,
    }),
  });
  if (!resp.ok) {
    const detail = await resp.text().catch(() => "");
    throw new Error(`POST /api/personal/inbound failed (${resp.status}): ${detail.slice(0, 200)}`);
  }
  const body = await resp.json().catch(() => null);
  return { target: "personal-inbound", threadId: typeof body?.threadId === "string" ? body.threadId : "" };
}

export function createWakeService({ apaHttpFn = apaHttp, deliverFn = deliverToAlma, runApaFn = runApa, baseEnv = process.env, logger = console } = {}) {
  const runs = new Map(); // runId -> { token, expiresMs, threadId } (threadId: the woken thread, "" when Alma did not name it)
  const injectedNotices = new Set();
  let stopped = false;
  let loopPromise = null;

  async function exchangeCredential(runId, threadId = "") {
    const res = await apaHttpFn("POST", `/runs/${encodeURIComponent(runId)}/credential`, {
      body: {},
      timeoutMs: HTTP_TIMEOUT_MS,
      env: baseEnv,
    });
    if (!res.ok || !res.body?.token) {
      throw new Error(`credential exchange for ${runId} failed (${res.status})`);
    }
    const expiresMs = res.body.expires_at ? Date.parse(res.body.expires_at) : Date.now() + 300_000;
    runs.set(runId, { token: res.body.token, expiresMs, threadId });
    return runs.get(runId);
  }

  async function handleDelivery(delivery) {
    const text = String(delivery?.text || "");
    if (!text.trim()) {
      throw new Error(`delivery ${delivery?.id} carries no text to inject`);
    }
    const version = delivery.version;
    const isNotice = !delivery.run && delivery.class !== "wake";

    if (isNotice) {
      if (!injectedNotices.has(delivery.id)) {
        try {
          await deliverFn(text, { env: baseEnv });
        } catch (err) {
          await apaHttpFn("POST", `/deliveries/${encodeURIComponent(delivery.id)}/fail`, {
            body: { version, reason: String(err.message || err).slice(0, 200) },
            env: baseEnv,
          }).catch(() => {});
          throw err;
        }
        injectedNotices.add(delivery.id);
      }
      await apaHttpFn("POST", `/deliveries/${encodeURIComponent(delivery.id)}/ack`, {
        body: { version, external_ref: "main-session" },
        env: baseEnv,
      });
      return;
    }

    if (!delivery.run) {
      throw new Error(`wake delivery ${delivery.id} carries no run id`);
    }
    try {
      await exchangeCredential(delivery.run, String(baseEnv.APA_WAKE_THREAD_ID || ""));
      const delivered = await deliverFn(text, { env: baseEnv });
      if (delivered?.threadId) runs.get(delivery.run).threadId = String(delivered.threadId);
    } catch (err) {
      runs.delete(delivery.run);
      await apaHttpFn("POST", `/deliveries/${encodeURIComponent(delivery.id)}/fail`, {
        body: { version, reason: String(err.message || err).slice(0, 200) },
        env: baseEnv,
      }).catch(() => {});
      throw err;
    }
    await apaHttpFn("POST", `/deliveries/${encodeURIComponent(delivery.id)}/ack`, {
      body: { version, external_ref: delivery.run },
      env: baseEnv,
    });
  }

  async function pollOnce(waitSecs = LONG_POLL_SECS) {
    const res = await apaHttpFn("GET", `/deliveries/next?wait=${waitSecs}`, {
      timeoutMs: (waitSecs + 10) * 1000,
      env: baseEnv,
    });
    if (res.status === 204 || !res.body) {
      return null;
    }
    if (!res.ok) {
      throw new Error(`GET /deliveries/next returned ${res.status}`);
    }
    await handleDelivery(res.body);
    return res.body;
  }

  function start() {
    const status = wakeReadiness(baseEnv);
    if (!status.ready) {
      logger.info?.("[apa-alma] wake poller inactive:", status.missing.map((m) => m.en).join("; "));
      return false;
    }
    stopped = false;
    loopPromise = (async () => {
      while (!stopped) {
        try {
          await pollOnce(LONG_POLL_SECS);
        } catch (err) {
          if (stopped) break;
          logger.warn?.("[apa-alma] wake poll error:", err?.message || err);
          await new Promise((r) => setTimeout(r, BACKOFF_MS));
        }
      }
    })();
    return true;
  }

  function stop() {
    stopped = true;
  }

  async function runWakeCli({ run_id: runId, args = [], stdin = null, threadId = "" } = {}) {
    const refuse = (error) => JSON.stringify({ ok: false, error });
    if (!Array.isArray(args) || !args.every((a) => typeof a === "string")) return refuse("args must be a list of strings");
    if (!threadId) return refuse("cannot tell which Alma thread made this call");
    try {
      if (getBinding(threadId, baseEnv)) return refuse("apa_wake_cli is not available in an APA background run");
    } catch (err) {
      return refuse(err.message);
    }
    if (!runId) {
      if (runs.size !== 1) return refuse(`pass run_id: ${runs.size ? `${runs.size} wake runs are active` : "no wake run is active"}`);
      runId = runs.keys().next().value;
    }
    let entry = runs.get(runId);
    if (!entry) return refuse(`no wake credential for run ${runId}: only runs this Alma wake poller claimed can be used`);
    if (entry.threadId && entry.threadId !== threadId) return refuse(`run ${runId} woke another Alma thread`);
    if (Date.now() + REFRESH_MARGIN_MS >= entry.expiresMs) {
      try {
        entry = await exchangeCredential(runId, entry.threadId);
      } catch (err) {
        return refuse(err.message);
      }
    }
    const res = await runApaFn(args, {
      host: true, // the identity is the explicit run credential below, never the host token
      stdin,
      timeoutMs: CLI_TIMEOUT_MS,
      env: { APA_RUN: String(runId), APA_TOKEN: entry.token },
      baseEnv,
    });
    return JSON.stringify(res);
  }

  const wakeCliToolDef = {
    description: "Run an apa CLI command under the identity of the APA wake run that woke this session.",
    parameters: {
      type: "object",
      properties: {
        args: { type: "array", items: { type: "string" }, description: 'apa arguments, e.g. ["context"]' },
        run_id: { type: "string", description: "the wake run id from the wake message" },
        stdin: { type: "string", description: "Optional stdin payload" },
      },
      required: ["args"],
    },
    execute: (args) => runWakeCli(args),
  };

  return {
    readiness: () => wakeReadiness(baseEnv),
    pollOnce,
    handleDelivery,
    exchangeCredential,
    runWakeCli,
    wakeCliToolDef,
    start,
    stop,
    get loopPromise() {
      return loopPromise;
    },
  };
}
