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
 * Argument shapes follow `cli/delegation`: one `apa dispatch add` with the item id positional and
 * always `--assignee` plus its `--executor` enrollment (the id derived from the command the way
 * `apa_delegate` derives it). The kernel decides where it lands: on the item when it is that
 * executor's open delegated child item, otherwise unattached with the item as `about`. A new session
 * that came back unattached with an `about` is then attached under that item, which creates the
 * delegated child item. A send to an existing session names no item: the kernel continues the
 * session where its earlier dispatch is (`--session`), and an item the message mentions is only `--about`.
 */
import crypto from "node:crypto";
import { CLI_TIMEOUT_MS, runApa } from "./apa.mjs";
import { recordRunUsage } from "./capture.mjs";
import { executor } from "./dispatch.mjs";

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
  // the paseo parameters that make up the executor id (`--name value` or `--name=value`), as `apa_delegate` takes them
  const params = (from) => {
    const p = {};
    for (let j = from; j < w.length; j++) {
      const m = w[j].match(/^--(host|profile|provider|model)(?:=(.*))?$/);
      if (m) p[m[1]] = m[2] ?? w[++j] ?? "";
    }
    return p;
  };
  if (w[0] === "alma" && w[1] === "herdr" && (w[2] === "new" || w[2] === "send")) {
    return { mech: "herdr", target: w[2] === "send" ? positional(3) : "", params: {} };
  }
  if (w[0] === "paseo-profile-run") return { mech: "paseo", target: "", params: { ...params(1), profile: positional(1) } };
  if (w[0] === "paseo" && (w[1] === "run" || w[1] === "send")) {
    return { mech: "paseo", target: w[1] === "send" ? positional(2) : "", params: params(2) };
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
      let ex;
      try {
        ex = executor(shape.mech, shape.params);
      } catch {
        ex = executor(shape.mech); // parameters Alma's shapes do not allow: the plain executor of that mech
      }
      const { host, target } = ex.enrollment.handle;
      return {
        executorId: ex.id,
        executor: ex.enrollment,
        itemId: itemMatch ? itemMatch[1] : "",
        session: handleId,
        resumable: true,
        // a send continues a session already recorded somewhere; only a new session gets a child item of its own
        fresh: !shape.target,
        handle: { mech: shape.mech, host, ...(target ? { target } : {}), ...(shape.mech === "paseo" ? { agent_id: handleId } : { pane: handleId }) },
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

      const res = await apa(
        [
          "dispatch",
          "add",
          ...(info.itemId && info.fresh ? [info.itemId] : []),
          "--assignee",
          info.executorId,
          "--executor",
          JSON.stringify(info.executor),
          ...(info.itemId && !info.fresh ? ["--about", info.itemId] : []),
          "--handle",
          JSON.stringify(info.handle),
          "--idempotency-key",
          key("alma-disp", [threadId, info.executorId, info.itemId, info.session, info.summary]),
          ...(info.session ? ["--session", info.session] : []),
          ...(info.resumable ? ["--resumable"] : []),
        ],
        threadId,
        "dispatch add",
      );
      if (!res.ok || !info.fresh) return;
      // A new session the kernel recorded unattached because the item it names is not this executor's delegated child
      // item: attach it with that item as parent, so the kernel creates the delegated child item and the session shows on it.
      const d = JSON.parse(res.stdout || "{}");
      if (d.id && !d.item && d.about) {
        await apa(["dispatch", "attach", d.id, "--parent", d.about], threadId, "dispatch attach");
      }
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
