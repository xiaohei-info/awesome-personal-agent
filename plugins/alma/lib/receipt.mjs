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
 * delegated child item. A send to an existing session carries only `--session` (no item, no assignee), as in Hermes: the
 * kernel continues the session on the item its earlier dispatch is on, and refuses (logged, nothing recorded) a session
 * that is on no item.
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

// Options of these commands that take no value (`paseo <verb> --help`); every other option takes the next word as its
// value unless written `--name=value` (`--host <H>`, `--provider <P>`, `--cwd <D>`, `--pane <P>`, `-o <F>`, ...).
const NO_VALUE = new Set(["--no-wait", "--json", "--no-headers", "--no-color", "--quiet", "-q", "--version", "-v", "--help", "-h"]);

// One pass over a command's words: its options (`{"--host": "box1"}`) and its positionals, an option's value never
// counted as a positional.
function parseArgs(words) {
  const opts = {};
  const pos = [];
  for (let j = 0; j < words.length; j++) {
    const a = words[j];
    if (a === "--") {
      pos.push(...words.slice(j + 1));
      break;
    }
    if (!a.startsWith("-") || a === "-") {
      pos.push(a);
      continue;
    }
    const eq = a.indexOf("=");
    if (a.startsWith("--") && eq > 0) opts[a.slice(0, eq)] = a.slice(eq + 1);
    else if (NO_VALUE.has(a)) opts[a] = true;
    else opts[a] = words[++j] ?? "";
  }
  return { opts, pos };
}

// The paseo parameters that make up the executor id, as `apa_delegate` takes them.
function paseoParams(opts) {
  const p = {};
  for (const k of ["host", "profile", "provider", "model"]) if (typeof opts[`--${k}`] === "string") p[k] = opts[`--${k}`];
  return p;
}

// The only recognized shapes, as the command actually executed (optionally behind VAR=value prefixes or `command`/`env`):
// `alma herdr new ...`, `alma herdr send --pane P ...`, `paseo [opts] run|send [opts] ...` and
// `paseo-profile-run [opts] <profile> ...`; options (global ones before the verb too) are read by `parseArgs`.
function dispatchShape(argv) {
  let i = 0;
  while (i < argv.length && (/^[A-Za-z_][A-Za-z0-9_]*=/.test(argv[i]) || argv[i] === "command" || argv[i] === "env")) i++;
  const w = argv.slice(i);
  if (w[0] === "alma" && w[1] === "herdr" && (w[2] === "new" || w[2] === "send")) {
    const { opts } = parseArgs(w.slice(3));
    if (w[2] === "new") return { mech: "herdr", target: "", params: {} };
    // `alma herdr send` takes the pane only as --pane / -p (a send without one fails in Alma)
    const pane = opts["--pane"] ?? opts["-p"];
    return typeof pane === "string" && pane ? { mech: "herdr", target: pane, params: {} } : null;
  }
  if (w[0] === "paseo-profile-run") {
    const { opts, pos } = parseArgs(w.slice(1));
    return { mech: "paseo", target: "", params: { ...paseoParams(opts), profile: pos[0] || "" } };
  }
  if (w[0] === "paseo") {
    const { opts, pos } = parseArgs(w.slice(1));
    if (pos[0] === "run") return { mech: "paseo", target: "", params: paseoParams(opts) };
    if (pos[0] === "send") return pos[1] ? { mech: "paseo", target: pos[1], params: paseoParams(opts) } : null;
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
        continue; // parameters Alma's shapes do not allow: not recorded (as in Hermes), never guessed as another executor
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
          // A send carries only its session, like Hermes: the executor a send's own arguments give (no --profile/--provider)
          // need not be the one that started the session, and the kernel finds that session's item by --session alone.
          ...(info.fresh ? [...(info.itemId ? [info.itemId] : []), "--assignee", info.executorId, "--executor", JSON.stringify(info.executor)] : []),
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
