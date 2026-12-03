/**
 * Dispatch capture for external executors started from Alma, and sub-agent usage rollup.
 *
 * Hooks:
 * - `tool.didExecute`: captures dispatches made through shell commands (`Bash` running
 *   `paseo run|send`, `alma herdr new|send`) and runs `apa dispatch add` under the calling
 *   thread's identity (`context.threadId`; no thread, no call).
 * - `chat.subagent.didComplete`: rolls sub-agent token usage into `<run_dir>/usage.json`
 *   when the parent thread belongs to an APA background run.
 *
 * Alma's own `Task` sub-agents are not captured: the standing instructions tell the parent and the
 * sub-agent to record tracked work themselves (`apa_delegate`, `apa_dispatch`, `apa report`).
 *
 * Argument shapes follow `cli/delegation`: the item id is positional (or `--assignee`
 * with an `--executor` enrollment JSON for a dispatch not yet on an item).
 */
import crypto from "node:crypto";
import { CLI_TIMEOUT_MS, runApa } from "./apa.mjs";
import { recordRunUsage } from "./capture.mjs";
import { executor, localHost } from "./dispatch.mjs";

const ITEM_ID_RE = /\b(itm_[0-9a-f]+)\b/;
const PASEO_AGENT_RE = /(?:AGENT ID\s*:\s*|"agentId"\s*:\s*")([a-zA-Z0-9._:-]+)/i;
const HERDR_PANE_RE = /Herdr chat(?:\s+started)?:\s*([a-zA-Z0-9._:-]+)/i;

const HANDLE_RE = /^[a-zA-Z0-9][a-zA-Z0-9._:-]*$/;

// Split a shell command line into simple commands (quote-aware; splits on ; & | newline) and words.
function shellCommands(cmd) {
  const cmds = [];
  let words = [];
  let cur = "";
  let has = false;
  let quote = "";
  const endWord = () => {
    if (has) words.push(cur);
    cur = "";
    has = false;
  };
  const endCmd = () => {
    endWord();
    if (words.length) cmds.push(words);
    words = [];
  };
  for (let i = 0; i < cmd.length; i++) {
    const c = cmd[i];
    if (quote) {
      if (c === quote) quote = "";
      else if (c === "\\" && quote === '"' && i + 1 < cmd.length) cur += cmd[++i];
      else cur += c;
    } else if (c === "'" || c === '"') {
      quote = c;
      has = true;
    } else if (c === "\\" && i + 1 < cmd.length) {
      cur += cmd[++i];
      has = true;
    } else if (c === ";" || c === "&" || c === "|" || c === "\n") endCmd();
    else if (/\s/.test(c)) endWord();
    else {
      cur += c;
      has = true;
    }
  }
  endCmd();
  return cmds;
}

// The only recognized shapes: `alma herdr new|send ...` and `paseo run|send ...` (also `paseo-profile-run`)
// as the command actually executed, optionally behind VAR=value prefixes or `command`/`env`.
function dispatchShape(argv) {
  let i = 0;
  while (i < argv.length && (/^[A-Za-z_][A-Za-z0-9_]*=/.test(argv[i]) || argv[i] === "command" || argv[i] === "env")) i++;
  const w = argv.slice(i);
  const positional = (from) => w.slice(from).find((x) => !x.startsWith("-")) || "";
  if (w[0] === "alma" && w[1] === "herdr" && (w[2] === "new" || w[2] === "send")) {
    return { mech: "herdr", target: w[2] === "send" ? positional(3) : "" };
  }
  if (w[0] === "paseo-profile-run") return { mech: "paseo", target: "" };
  if (w[0] === "paseo" && (w[1] === "run" || w[1] === "send")) {
    return { mech: "paseo", target: w[1] === "send" ? positional(2) : "" };
  }
  return null;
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

/** A Bash command whose shape is a known dispatch and that yields a handle; otherwise null (not recorded). */
export function extractDispatchFromTool(toolName, args, result) {
  const tool = String(toolName || "");
  const out = resultText(result);
  const host = localHost();

  if (tool === "Bash") {
    const cmd = String(args?.command || "");
    for (const argv of shellCommands(cmd)) {
      const shape = dispatchShape(argv);
      if (!shape) continue;
      // A dispatch needs a handle to look up later: from the output (new/run) or the target argument (send).
      const found = out.match(shape.mech === "paseo" ? PASEO_AGENT_RE : HERDR_PANE_RE);
      const handleId = (found && found[1]) || shape.target;
      if (!handleId || !HANDLE_RE.test(handleId)) continue;
      const itemMatch = cmd.match(ITEM_ID_RE);
      const label = shape.mech === "paseo" ? "Paseo" : "Herdr";
      return {
        executorId: executor(shape.mech).id,
        executor: { kind: "remote-agent", host, label: `${label} @ ${host}` },
        itemId: itemMatch ? itemMatch[1] : "",
        session: handleId,
        resumable: true,
        handle: { mech: shape.mech, host, ...(shape.mech === "paseo" ? { agent_id: handleId } : { pane: handleId }) },
        summary: cmd.slice(0, 160),
      };
    }
  }

  return null;
}

function key(prefix, parts) {
  return `${prefix}-${crypto.createHash("sha1").update(parts.join("|")).digest("hex").slice(0, 16)}`;
}

export function createReceiptCapturer({ runApaFn = runApa, baseEnv = process.env, config = null, logger = console } = {}) {
  async function apa(args, threadId, what) {
    const res = await runApaFn(args, { threadId, timeoutMs: CLI_TIMEOUT_MS, config, baseEnv });
    if (!res.ok) {
      logger.warn?.(`[apa-alma] receipt ${what} failed:`, res.stderr || res.stdout);
    }
    return res;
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

      await apa(args, threadId, "dispatch add");
    } catch (err) {
      logger.warn?.("[apa-alma] tool.didExecute receipt skipped:", err?.message || err);
    }
  }

  /** Sub-agent token usage goes into the parent run's usage.json when the parent thread is bound; nothing is reported. */
  function onSubagentDidComplete(input) {
    const threadId = String(input?.threadId || input?.parent?.threadId || "");
    if (!threadId || !input?.response?.usage) return;
    try {
      recordRunUsage(threadId, { usage: input.response.usage, model: input.model }, baseEnv);
    } catch (err) {
      logger.warn?.("[apa-alma] subagent usage record failed:", err?.message || err);
    }
  }

  return {
    onToolDidExecute,
    onSubagentDidComplete,
  };
}
