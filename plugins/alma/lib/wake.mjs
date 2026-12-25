/**
 * Opt-in APA wake & proactive notice poller for Alma.
 *
 * Flow (Appendix A.1, design §7.4, §13.6):
 * 1. Readiness check: needs Alma's APA key (`apa login --as <agentName>`) and an explicit delivery choice in the plugin settings
 *    (`wakeMode` = thread | inbound | off, `wakeThreadId`). Unchosen is never a silent default: the
 *    declaration reports it, startup warns, and the first wake is failed with the reason and a warning.
 * 2. Polls `GET /v1/deliveries/next?wait=30` with that key.
 * 3. For `class: "wake"` deliveries carrying a `run` id:
 *    - Routes the kernel-rendered `delivery.text` into Alma via:
 *      a) `POST /api/threads/<wakeThreadId>/send` for `wakeMode: thread` (full text reaches the main thread), OR
 *      b) `POST /api/personal/inbound` (`source: "apa"`) for `wakeMode: inbound`; Alma's triage model
 *         decides what the main conversation sees, so it may get only a summary.
 *    - Acks (`POST /v1/deliveries/{id}/ack`) on success, or fails (`POST /v1/deliveries/{id}/fail`)
 *      on any error so the kernel retries with backoff. A refused ack raises an error (logged by the poll loop)
 *      and a refused fail is logged; neither is dropped silently.
 *    The kernel-rendered text names the run and the item; the woken turn writes back with Alma's own key
 *    (plugin tools or a terminal `apa`), and the run ends when the item leaves `open`.
 * 4. For run-less notices (reminders, briefs, decisions, delegation results):
 *    - When the delivery carries `origin_session` (the conversation the kernel chose: the originating chat or the
 *      project's notify session), tries `POST /api/threads/<origin_session>/send` first, falling back to the
 *      configured wake route only when the thread is permanently gone (404/410) or invalid, and telling the
 *      owner so (Alma warning, not only the log); transient errors fail back to
 *      the kernel for retry. Without `origin_session`, delivers to the configured `wakeMode` (`wakeThreadId`
 *      or `personal/inbound`).
 *    - Deduplicates by delivery id within the process so a lost ack never double-injects.
 */
import { apaHttp, keyProblem } from "./apa.mjs";

export const LONG_POLL_SECS = 30;
export const BACKOFF_MS = 5000;
export const IDLE_MS = 10000;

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
  const keyMissing = keyProblem(config, env);
  if (keyMissing) {
    missing.push({
      zh: "Alma 的 APA 钥匙不可用",
      en: "Alma's APA key is not usable",
      how: { zh: `${keyMissing}（插件 README 第 1 步）。`, en: `${keyMissing} (plugin README, step 1).` },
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

function isSafeThreadId(id) {
  if (!id || id === "." || id === "..") return false;
  return !/[/\\\x00-\x1f\x7f]/.test(id);
}

async function postToThread(apiBase, threadId, text, fetchFn) {
  const resp = await fetchFn(`${apiBase}/api/threads/${encodeURIComponent(threadId)}/send`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ text }),
  });
  if (!resp.ok) {
    const detail = await resp.text().catch(() => "");
    const err = new Error(`POST /api/threads/${threadId}/send failed (${resp.status}): ${detail.slice(0, 200)}`);
    err.status = resp.status;
    throw err;
  }
  return { target: "thread", threadId };
}

export async function deliverToAlma(text, { env = process.env, config = null, fetchFn = fetch, originSession = "", logger = console, notify = null } = {}) {
  const apiBase = String(env.ALMA_API_URL || "http://127.0.0.1:23001").replace(/\/+$/, "");
  const { mode, threadId, threadOk } = wakeChoice(config);
  const origin = String(originSession || "").trim();

  if (mode !== "thread" && mode !== "inbound") {
    throw new Error(`wake delivery mode is ${mode}: choose thread or inbound in the apa-alma plugin settings`);
  }
  if (mode === "thread" && !threadOk) {
    throw new Error("wakeMode is thread but wakeThreadId is not set");
  }

  // When the kernel specifies an origin_session distinct from wakeThreadId, deliver there first.
  // Only invalid ids or permanently missing threads (404/410) fall back to the default wake route;
  // transient errors (409 busy, 5xx, network errors) propagate so the kernel retries with backoff.
  let gone = null; // why the target cannot be used, for the owner: [zh, en]
  if (origin && (mode !== "thread" || origin !== threadId)) {
    if (!isSafeThreadId(origin)) {
      gone = ["的 ID 无效", "is not a valid chat ID"];
      logger.warn?.(`[apa-alma] invalid origin_session ${JSON.stringify(origin)}, falling back to configured wake route (${mode})`);
    } else {
      try {
        const res = await postToThread(apiBase, origin, text, fetchFn);
        return { ...res, target: "origin-thread" };
      } catch (err) {
        if (err?.status === 404 || err?.status === 410) {
          gone = ["已不存在", "no longer exists"];
          logger.warn?.(`[apa-alma] origin thread ${origin} gone (${err.status}), falling back to configured wake route (${mode}): ${err?.message || err}`);
        } else {
          throw err;
        }
      }
    }
  }

  const res = mode === "thread" ? await postToThread(apiBase, threadId, text, fetchFn) : await postToInbound(apiBase, text, fetchFn);
  if (gone) {
    notify?.(
      `APA 通知要送的对话 ${origin} ${gone[0]}，这条改发到了默认对话。如果它是某个项目的「收件会话」，请到 APA 的项目设置里改掉。 / The chat ${origin} an APA notice was meant for ${gone[1]}; the notice went to the default chat. If it is a project's notice chat, change it in that project's settings in APA.`,
    );
  }
  return res;
}

async function postToInbound(apiBase, text, fetchFn) {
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

export function createWakeService({ apaHttpFn = apaHttp, deliverFn = deliverToAlma, baseEnv = process.env, config = null, notify = null, logger = console, onTurnPosted = null, onTurnWithdrawn = null } = {}) {
  const injectedNotices = new Map();
  let stopped = false;
  let loopPromise = null;
  let warnedUnchosen = false;
  const http = (method, apiPath, opts = {}) => apaHttpFn(method, apiPath, { ...opts, config, env: baseEnv });

  // POST /deliveries/{id}/ack or /fail; a refused report throws, so the kernel's answer is never dropped silently.
  async function report(id, kind, body) {
    const res = await http("POST", `/deliveries/${encodeURIComponent(id)}/${kind}`, { body });
    if (!res?.ok) {
      const detail = typeof res?.body === "string" ? res.body : JSON.stringify(res?.body ?? null);
      throw new Error(`POST /deliveries/${id}/${kind} returned ${res?.status}: ${String(detail).slice(0, 200)}`);
    }
    return res;
  }
  // A failure report is best effort beside the error being raised, but its own failure is logged.
  const reportFail = (id, body) =>
    report(id, "fail", body).catch((err) => logger.warn?.(`[apa-alma] ${err?.message || err}`));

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
      await reportFail(delivery?.id, { version: delivery?.version, reason: `wake_mode_unset: ${m.en}`.slice(0, 200) });
      throw new Error(msg);
    }
    if (!text.trim()) {
      throw new Error(`delivery ${delivery?.id} carries no text to inject`);
    }
    const version = delivery.version;
    const originSession = String(delivery?.origin_session || "").trim();
    const isNotice = !delivery.run && delivery.class !== "wake";

    if (isNotice) {
      let ref = injectedNotices.get(delivery.id);
      if (!ref) {
        try {
          const res = await deliverFn(text, { env: baseEnv, config, originSession, logger, notify });
          ref = res?.target === "origin-thread" && res?.threadId ? res.threadId : "main-session";
        } catch (err) {
          await reportFail(delivery.id, { version, reason: String(err.message || err).slice(0, 200) });
          throw err;
        }
        injectedNotices.set(delivery.id, ref);
      }
      await report(delivery.id, "ack", { version, external_ref: ref });
      return;
    }

    if (!delivery.run) {
      throw new Error(`wake delivery ${delivery.id} carries no run id`);
    }
    // A flow turn (delivery.turn): the turn-end tracker reports when this thread's answer ends (lib/turn_end.mjs). A
    // thread known before sending is registered before the post, so an answer that ends before deliverFn returns is
    // not missed; a failed post withdraws it, and a post that landed on another thread moves it there. Only thread mode
    // knows its thread: a wakeThreadId left over from an earlier choice is not where an inbound post goes.
    const turn = delivery.turn && onTurnPosted ? delivery.turn : "";
    const wc = wakeChoice(config);
    const known = turn && wc.mode === "thread" ? wc.threadId : "";
    if (known) onTurnPosted(known, turn, delivery.id);
    try {
      const res = await deliverFn(text, { env: baseEnv, config, originSession, logger, notify });
      const landed = res?.threadId || known;
      if (turn && landed !== known) {
        if (known) onTurnWithdrawn?.(known, turn);
        if (landed) onTurnPosted(landed, turn, delivery.id);
      }
    } catch (err) {
      if (known) onTurnWithdrawn?.(known, turn);
      await reportFail(delivery.id, { version, reason: String(err.message || err).slice(0, 200) });
      throw err;
    }
    await report(delivery.id, "ack", { version, external_ref: delivery.run });
  }

  async function pollOnce(waitSecs = LONG_POLL_SECS) {
    const res = await http("GET", `/deliveries/next?wait=${waitSecs}`, {
      timeoutMs: (waitSecs + 10) * 1000,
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
    const keyMissing = keyProblem(config, baseEnv);
    if (keyMissing) {
      logger.info?.("[apa-alma] wake poller inactive:", keyMissing);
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

  return {
    readiness: () => wakeReadiness(baseEnv, config),
    pollOnce,
    handleDelivery,
    start,
    stop,
    get loopPromise() {
      return loopPromise;
    },
  };
}
