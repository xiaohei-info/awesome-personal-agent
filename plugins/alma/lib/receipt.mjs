/**
 * Tool and sub-agent dispatch / completion receipt capture for Alma.
 *
 * Hooks:
 * - `tool.didExecute`: captures dispatches made through Alma's `Task` tool or
 *   shell commands (`Bash` running `paseo run|send`, `alma herdr new|send`, etc.)
 *   and runs `apa dispatch add` under the calling thread's identity (`context.threadId`;
 *   no thread, no call). A synchronous `Task` has already finished here (Alma fires
 *   `chat.subagent.didComplete` before `tool.didExecute`), so its report follows its
 *   dispatch record in the same hook.
 * - `chat.subagent.didComplete`: reports (`apa report --session <taskId>`) a background
 *   `Task` whose dispatch was recorded at launch, and rolls sub-agent token usage into
 *   `<run_dir>/usage.json` when the parent thread belongs to an APA background run.
 *
 * Argument shapes follow `cli/delegation`: the item id is positional (or `--assignee`
 * with an `--executor` enrollment JSON for a dispatch not yet on an item); `report` takes
 * the item id or `--session`, never both; outcome is `done` or `blocked`.
 */
import crypto from "node:crypto";
import os from "node:os";
import { CLI_TIMEOUT_MS, runApa } from "./apa.mjs";
import { recordRunUsage } from "./capture.mjs";

const ITEM_ID_RE = /\b(itm_[0-9a-f]+)\b/;
const SUMMARY_MAX = 1000;
// Result evidence in a report summary (same patterns as the Hermes receipt plugin).
const PR_URL = /https?:\/\/[^\s)>\]]+\/pull\/\d+/;
const PR_REF = /\bPR\s*(#\d+)/i;
const COMMIT = /\bcommit\s+`?((?=[0-9a-f]*\d)[0-9a-f]{7,40})\b/i;
const BRANCH = /\bbranch\s*(?::\s*|named\s+|\s)(?:[`'"]([\w./-]+)[`'"]|(?:(?<=:\s)|(?<=named\s))([\w][\w./-]*)|([\w.-]+\/[\w./-]*))/i;
const LINK = /https?:\/\/[^\s)>\]]+/g;
const PASEO_AGENT_RE = /(?:AGENT ID\s*:\s*|"agentId"\s*:\s*")([a-zA-Z0-9._:-]+)/i;
const HERDR_PANE_RE = /Herdr chat(?:\s+started)?:\s*([a-zA-Z0-9._:-]+)/i;

function slug(s) {
  return String(s || "")
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^-+|-+$/g, "") || "local";
}

function hostName() {
  return slug(os.hostname().split(".")[0] || "local");
}

function resultText(result) {
  if (typeof result === "string") return result;
  if (result && typeof result === "object") {
    if (typeof result.stdout === "string" || typeof result.stderr === "string") {
      return `${result.stdout || ""}\n${result.stderr || ""}`.trim();
    }
    try {
      return JSON.stringify(result);
    } catch {
      return String(result);
    }
  }
  return "";
}

export function extractDispatchFromTool(toolName, args, result) {
  const tool = String(toolName || "");
  const out = resultText(result);
  const host = hostName();

  if (tool === "Task") {
    const prompt = String(args?.prompt || args?.description || "");
    const itemMatch = prompt.match(ITEM_ID_RE);
    const agentId = slug(args?.agent_id || args?.subagent_type || "subagent");
    const status = String(result?.status || "");
    return {
      kind: "dispatch",
      executorId: `alma.task.${agentId}.${host}`,
      executor: { kind: "native-subagent", host, label: `Alma subagent ${agentId} @ ${host}` },
      itemId: itemMatch ? itemMatch[1] : "",
      session: String(result?.taskId || ""),
      resumable: false,
      handle: { mech: "alma_task", host, agent: agentId },
      summary: String(args?.description || prompt.slice(0, 120)),
      // A Task that ran to the end in this call (not run_in_background) carries its outcome here.
      finished: status === "completed" || status === "failed" ? { ok: status === "completed", text: String(result?.result || result?.error || "") } : null,
    };
  }

  if (tool === "Bash") {
    const cmd = String(args?.command || "");
    if (/\bpaseo(?:-profile-run|\s+(?:run|send))\b/.test(cmd)) {
      const itemMatch = cmd.match(ITEM_ID_RE);
      const agentMatch = out.match(PASEO_AGENT_RE);
      return {
        kind: "dispatch",
        executorId: `alma.paseo.${host}`,
        executor: { kind: "remote-agent", host, label: `Paseo @ ${host}` },
        itemId: itemMatch ? itemMatch[1] : "",
        session: agentMatch ? agentMatch[1] : "",
        resumable: Boolean(agentMatch),
        handle: { mech: "paseo", host, ...(agentMatch ? { agent_id: agentMatch[1] } : {}) },
        summary: cmd.slice(0, 160),
      };
    }
    if (/\balma\s+herdr\s+(?:new|send)\b/.test(cmd)) {
      const itemMatch = cmd.match(ITEM_ID_RE);
      const paneMatch = out.match(HERDR_PANE_RE);
      return {
        kind: "dispatch",
        executorId: `alma.herdr.${host}`,
        executor: { kind: "remote-agent", host, label: `Herdr @ ${host}` },
        itemId: itemMatch ? itemMatch[1] : "",
        session: paneMatch ? paneMatch[1] : "",
        resumable: Boolean(paneMatch),
        handle: { mech: "herdr", host, ...(paneMatch ? { pane: paneMatch[1] } : {}) },
        summary: cmd.slice(0, 160),
      };
    }
  }

  return null;
}

export function extractEvidence(text) {
  const ev = [];
  const pr = text.match(PR_URL) || text.match(PR_REF);
  if (pr) ev.push("--pr", pr[1] || pr[0]);
  const commit = text.match(COMMIT);
  if (commit) ev.push("--commit", commit[1]);
  const branch = text.match(BRANCH);
  if (branch) ev.push("--branch", (branch[1] || branch[2] || branch[3]).replace(/\.+$/, ""));
  const link = (text.match(LINK) || []).find((u) => !new RegExp(`^${PR_URL.source}$`).test(u));
  if (link) ev.push("--link", link);
  return ev;
}

function key(prefix, parts) {
  return `${prefix}-${crypto.createHash("sha1").update(parts.join("|")).digest("hex").slice(0, 16)}`;
}

export function createReceiptCapturer({ runApaFn = runApa, baseEnv = process.env, logger = console } = {}) {
  // Task sessions whose dispatch reached the kernel on an item: only these can be reported by session.
  const reportable = new Set();

  async function apa(args, threadId, what) {
    const res = await runApaFn(args, { threadId, timeoutMs: CLI_TIMEOUT_MS, baseEnv });
    if (!res.ok) {
      logger.warn?.(`[apa-alma] receipt ${what} failed:`, res.stderr || res.stdout);
    }
    return res;
  }

  function reportArgs(target, ok, text) {
    const outcome = ok ? "done" : "blocked";
    const summary = String(text || "").trim().slice(-SUMMARY_MAX) || (ok ? "Subagent finished" : "Subagent failed");
    return [
      "report",
      ...target,
      "--outcome",
      outcome,
      "--summary",
      summary,
      "--idempotency-key",
      key("alma-receipt", [...target, outcome, summary]),
      ...(ok ? extractEvidence(summary) : []),
    ];
  }

  async function onToolDidExecute(input) {
    try {
      const threadId = String(input?.context?.threadId || "");
      if (!threadId) return;
      const info = extractDispatchFromTool(input?.tool, input?.args, input?.result);
      if (!info) return;

      const args = [
        "dispatch",
        "add",
        ...(info.itemId ? [info.itemId] : ["--assignee", info.executorId, "--executor", JSON.stringify(info.executor)]),
        "--handle",
        JSON.stringify(info.handle),
        "--idempotency-key",
        key("alma-disp", [threadId, info.executorId, info.itemId, info.session, info.summary]),
      ];
      if (info.session) {
        args.push("--session", info.session);
      }
      if (info.resumable) {
        args.push("--resumable");
      }

      const res = await apa(args, threadId, "dispatch add");
      if (!res.ok || !info.itemId || !info.session) return;
      if (info.finished) {
        await apa(reportArgs(["--session", info.session], info.finished.ok, info.finished.text), threadId, "report");
      } else if (input?.tool === "Task") {
        reportable.add(info.session);
      }
    } catch (err) {
      logger.warn?.("[apa-alma] tool.didExecute receipt skipped:", err?.message || err);
    }
  }

  async function onSubagentDidComplete(input) {
    try {
      const threadId = String(input?.threadId || input?.parent?.threadId || "");

      // Accumulate sub-agent token usage into parent run's usage.json if bound.
      if (threadId && input?.response?.usage) {
        try {
          recordRunUsage(threadId, { usage: input.response.usage, model: input.model }, baseEnv);
        } catch (err) {
          logger.warn?.("[apa-alma] subagent usage record failed:", err?.message || err);
        }
      }

      // Only a background Task recorded at launch; a synchronous one is reported from tool.didExecute.
      const session = String(input?.taskId || "");
      if (!threadId || !reportable.has(session)) return;
      reportable.delete(session);
      const content = String(input?.response?.content || "");
      await apa(reportArgs(["--session", session], input?.success !== false, content), threadId, "report");
    } catch (err) {
      logger.warn?.("[apa-alma] chat.subagent.didComplete receipt skipped:", err?.message || err);
    }
  }

  return {
    onToolDidExecute,
    onSubagentDidComplete,
  };
}
