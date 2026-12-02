/**
 * Opt-in APA wake & proactive notice poller for Alma.
 *
 * Flow (Appendix A.1, design §7.4, §13.6):
 * 1. Readiness check: needs `APA_URL`, `APA_TOKEN` and an explicit delivery choice in the plugin settings
 *    (`wakeMode` = thread | inbound | off, `wakeThreadId`). Unchosen is never a silent default: the
 *    declaration reports it, startup warns, and the first wake is failed with the reason and a warning.
 * 2. Polls `GET /v1/deliveries/next?wait=30` with the host's standing token.
 * 3. For `class: "wake"` deliveries carrying a `run` id:
 *    - Exchanges the run id for a short-lived run credential (`POST /v1/runs/{id}/credential`),
 *      kept in memory only (never injected into message text or host env).
 *    - Routes the kernel-rendered `delivery.text` into Alma via:
 *      a) `POST /api/threads/<wakeThreadId>/send` for `wakeMode: thread` (full text reaches the main thread), OR
 *      b) `POST /api/personal/inbound` (`source: "apa"`) for `wakeMode: inbound`; Alma's triage model
 *         decides what the main conversation sees, so it may get only a summary.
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
export const IDLE_MS = 10000;
export const REFRESH_MARGIN_MS = 30000;

export const WAKE_THREAD_PLACEHOLDER = "<主会话线程ID>";
export const WAKE_MODES = ["choose", "thread", "inbound", "off"];

const TRADEOFF = {
  zh: "三选一：thread（推荐）把正文直推你填的主会话线程，主会话一定收到全文；inbound 走 Alma personal inbound，要先经 Alma 的分拣小模型，判成 notify 时只给你发一句摘要，主会话收不到正文，wake 的后续动作会丢；off 不接收 APA 主动推送。",
  en: "Pick one: thread (recommended) sends the full text straight to the main thread you name, so the main session always gets it; inbound goes through Alma personal inbound, whose triage model may judge it notify and send you only a one-line summary, so the main session never sees the text and a wake's follow-up is lost; off turns APA pushes off.",
};

/** The user's explicit choice from the plugin settings (`wakeMode`, `wakeThreadId`); there is no environment fallback. */
export function wakeChoice(config) {
  const mode = WAKE_MODES.includes(config?.wakeMode) ? config.wakeMode : "choose";
  const threadId = String(config?.wakeThreadId ?? "").trim();
  const threadOk = Boolean(threadId) && !threadId.startsWith("<");
  return { mode, threadId: threadOk ? threadId : "", threadOk };
}

export function wakeReadiness(env = process.env, config = null) {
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
  const { mode, threadOk } = wakeChoice(config);
  if (mode === "choose") {
    missing.push({
      zh: "未选择 APA 主动唤醒的投递方式，当前不会接收 wake 与主动提醒",
      en: "No wake delivery mode is chosen, so APA wakes and proactive notices are not received",
      how: {
        zh: `在 Alma 的 apa-alma 插件设置里选 wakeMode，并（推荐）填 wakeThreadId 为主会话线程 ID，设为 thread。${TRADEOFF.zh}`,
        en: `In Alma's apa-alma plugin settings set wakeMode and (recommended) put the main thread's ID in wakeThreadId with mode thread. ${TRADEOFF.en}`,
      },
    });
  } else if (mode === "thread" && !threadOk) {
    missing.push({
      zh: `wakeMode 为 thread，但 wakeThreadId 还是占位值或为空（${WAKE_THREAD_PLACEHOLDER}）`,
      en: `wakeMode is thread but wakeThreadId is still the placeholder or empty (${WAKE_THREAD_PLACEHOLDER})`,
      how: { zh: "把 wakeThreadId 改成主会话的线程 ID。", en: "Set wakeThreadId to the main thread's ID." },
    });
  }
  return { ready: missing.length === 0 && mode !== "off", missing, mode };
}

export async function deliverToAlma(text, { env = process.env, config = null, fetchFn = fetch } = {}) {
  const apiBase = String(env.ALMA_API_URL || "http://127.0.0.1:23001").replace(/\/+$/, "");
  const { mode, threadId, threadOk } = wakeChoice(config);

  if (mode === "thread") {
    if (!threadOk) throw new Error("wakeMode is thread but wakeThreadId is not set");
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
  if (mode !== "inbound") throw new Error(`wake delivery mode is ${mode}: choose thread or inbound in the apa-alma plugin settings`);

  // Alma Personal Agent inbound API (same endpoint as `alma personal inbound --source apa`); Alma triages it first.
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

export function createWakeService({ apaHttpFn = apaHttp, deliverFn = deliverToAlma, runApaFn = runApa, baseEnv = process.env, config = null, notify = null, logger = console } = {}) {
  const runs = new Map(); // runId -> { token, expiresMs, threadId } (threadId: the woken thread, "" when Alma did not name it)
  const injectedNotices = new Set();
  let stopped = false;
  let loopPromise = null;
  let warnedUnchosen = false;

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
    const status = wakeReadiness(baseEnv, config);
    if (status.mode === "choose" || (status.mode === "thread" && status.missing.length)) {
      const m = status.missing.at(-1);
      const msg = `${m.en}. ${m.how.en}`;
      if (!warnedUnchosen) {
        warnedUnchosen = true;
        logger.warn?.(`[apa-alma] ${msg}`);
        notify?.(`APA 推送未送达 / APA push not delivered：${m.zh}。${m.how.zh}`);
      }
      await apaHttpFn("POST", `/deliveries/${encodeURIComponent(delivery?.id)}/fail`, {
        body: { version: delivery?.version, reason: `wake_mode_unset: ${m.en}`.slice(0, 200) },
        env: baseEnv,
      }).catch(() => {});
      throw new Error(msg);
    }
    if (!text.trim()) {
      throw new Error(`delivery ${delivery?.id} carries no text to inject`);
    }
    const version = delivery.version;
    const isNotice = !delivery.run && delivery.class !== "wake";

    if (isNotice) {
      if (!injectedNotices.has(delivery.id)) {
        try {
          await deliverFn(text, { env: baseEnv, config });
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
      const { mode, threadId } = wakeChoice(config);
      await exchangeCredential(delivery.run, mode === "thread" ? threadId : "");
      const delivered = await deliverFn(text, { env: baseEnv, config });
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
    const status = wakeReadiness(baseEnv, config);
    if (!baseEnv.APA_URL || !baseEnv.APA_TOKEN) {
      logger.info?.("[apa-alma] wake poller inactive:", status.missing.map((m) => m.en).join("; "));
      return false;
    }
    stopped = false;
    // The mode is a live setting: `off` idles the loop, any other value (including not chosen, so the
    // first wake can say what to set) polls.
    loopPromise = (async () => {
      while (!stopped) {
        try {
          if (wakeChoice(config).mode === "off") {
            await new Promise((r) => setTimeout(r, IDLE_MS));
            continue;
          }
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
    readiness: () => wakeReadiness(baseEnv, config),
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
