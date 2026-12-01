/**
 * Tool and sub-agent dispatch / completion receipt capture for Alma.
 *
 * Hooks:
 * - `tool.didExecute`: captures dispatches made through Alma's `Task` tool or
 *   shell commands (`Bash` running `paseo run|send`, `alma herdr new|send`, etc.)
 *   and posts `apa dispatch add` / `apa report` using the calling thread's identity
 *   (`context.threadId` or `$ALMA_THREAD_ID`).
 * - `chat.subagent.didComplete`: records completion reports (`apa report`) for
 *   Alma sub-agents and rolls sub-agent token usage into `<run_dir>/usage.json`
 *   when the parent thread belongs to an APA background run.
 */
import crypto from "node:crypto";
import os from "node:os";
import { CLI_TIMEOUT_MS, runApa } from "./apa.mjs";
import { recordRunUsage } from "./capture.mjs";

const ITEM_ID_RE = /\b(it_[a-zA-Z0-9_-]{4,})\b/;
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
    return {
      kind: "dispatch",
      executorId: `alma.task.${agentId}.${host}`,
      itemId: itemMatch ? itemMatch[1] : "",
      session: String(result?.taskId || result?.agentId || ""),
      resumable: false,
      handle: { mech: "alma_task", host, agent: agentId },
      summary: String(args?.description || prompt.slice(0, 120)),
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

export function createReceiptCapturer({ runApaFn = runApa, baseEnv = process.env, logger = console } = {}) {
  async function onToolDidExecute(input) {
    try {
      const threadId = String(input?.context?.threadId || baseEnv.ALMA_THREAD_ID || "");
      const info = extractDispatchFromTool(input?.tool, input?.args, input?.result);
      if (!info) return;

      const idem = crypto
        .createHash("sha1")
        .update(`${threadId}|${info.executorId}|${info.itemId}|${info.session}|${info.summary}`)
        .digest("hex")
        .slice(0, 16);

      const args = [
        "dispatch",
        "add",
        "--executor",
        info.executorId,
        "--handle",
        JSON.stringify(info.handle),
        "--idempotency-key",
        `alma-disp-${idem}`,
      ];
      if (info.itemId) {
        args.push("--item", info.itemId);
      }
      if (info.session) {
        args.push("--session", info.session);
      }
      if (info.resumable) {
        args.push("--resumable");
      }

      const res = await runApaFn(args, {
        threadId,
        timeoutMs: CLI_TIMEOUT_MS,
        baseEnv,
      });
      if (!res.ok) {
        logger.warn?.("[apa-alma] receipt dispatch add failed:", res.stderr || res.stdout);
      }
    } catch (err) {
      logger.warn?.("[apa-alma] tool.didExecute receipt skipped:", err?.message || err);
    }
  }

  async function onSubagentDidComplete(input) {
    try {
      const threadId = String(input?.threadId || input?.parent?.threadId || baseEnv.ALMA_THREAD_ID || "");

      // Accumulate sub-agent token usage into parent run's usage.json if bound.
      if (threadId && input?.response?.usage) {
        try {
          recordRunUsage(threadId, { usage: input.response.usage, model: input.model }, baseEnv);
        } catch (err) {
          logger.warn?.("[apa-alma] subagent usage record failed:", err?.message || err);
        }
      }

      const content = String(input?.response?.content || input?.message || "").trim();
      const itemMatch = content.match(ITEM_ID_RE);
      const outcome = input?.success === false ? "failed" : "done";
      const summary = content.slice(0, 1000) || `Subagent ${input?.taskId || ""} finished (${outcome})`;

      const args = [
        "report",
        "--outcome",
        outcome,
        "--summary",
        summary,
      ];
      if (itemMatch) {
        args.push("--item", itemMatch[1]);
      }
      if (input?.taskId) {
        args.push("--session", `subagent:${input.taskId}`);
      }

      const res = await runApaFn(args, {
        threadId,
        timeoutMs: CLI_TIMEOUT_MS,
        baseEnv,
      });
      if (!res.ok) {
        logger.warn?.("[apa-alma] subagent receipt report failed:", res.stderr || res.stdout);
      }
    } catch (err) {
      logger.warn?.("[apa-alma] chat.subagent.didComplete receipt skipped:", err?.message || err);
    }
  }

  return {
    onToolDidExecute,
    onSubagentDidComplete,
  };
}
