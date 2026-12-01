/**
 * APA native tools and `tool.willExecute` access-tier gating for Alma.
 *
 * Registers the `apa_*` toolset via Alma's `context.tools.register(name, def)`:
 * - Core ledger tools: `apa_propose`, `apa_ask`, `apa_decide`, `apa_accept`,
 *   `apa_dismiss`, `apa_executors`, `apa_delegate`, `apa_report`, `apa_attach`,
 *   `apa_proposals_apply`, `apa_item_comment`, `apa_item_thread`, `apa_dispatch`,
 *   `apa_item_history`.
 * - Read-tier confined tools (usable even when `Bash`/`Write`/`Edit` are blocked
 *   in `read` tier): `apa_read_file`, `apa_list_dir`, `apa_item_update`,
 *   `apa_material_commit`.
 * - Harness management tool: `apa_declare_headless`.
 *
 * Thread identity propagation:
 * Alma's plugin tool wrapper passes `threadId: ""` to `tool.execute(args, ctx)`,
 * whereas `tool.willExecute` receives the real `context.threadId`. We track active
 * calls in a per-tool FIFO queue populated in `tool.willExecute` (and drained in
 * `execute` / cleaned in `tool.didExecute` & `tool.onError`) so every `apa_*` tool
 * resolves the exact calling `threadId` for per-thread `APA_RUN_CONTEXT` isolation.
 */
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { CLI_TIMEOUT_MS, runApa } from "./apa.mjs";
import { checkHerdrInterception } from "./prefer_delegate.mjs";
import { checkToolAccess, loadRunContext } from "./run_context.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const PLUGIN_ROOT = path.resolve(__dirname, "..");
const DECLARATION_PATH = path.join(PLUGIN_ROOT, "headless", "declaration.json");
const HEADLESS_BIN_PATH = path.join(PLUGIN_ROOT, "headless", "alma-headless-run");

const DEFAULT_PAGE_BYTES = 30000;
const MAX_PAGE_BYTES = 60000;
const LEGACY_MAX_BYTES = 200000;

function isInside(candidate, root) {
  const rel = path.relative(root, candidate);
  return rel === "" || (!rel.startsWith("..") && !path.isAbsolute(rel));
}

function resolveConfinedPath(rawPath, runCtx) {
  const workDir = fs.realpathSync(runCtx.work_dir);
  const runDir = fs.realpathSync(runCtx.run_dir);
  const base = rawPath ? (path.isAbsolute(rawPath) ? rawPath : path.resolve(workDir, rawPath)) : workDir;
  const resolved = fs.realpathSync(base);
  if (!isInside(resolved, workDir) && !isInside(resolved, runDir)) {
    throw new Error(`path outside run_dir and work_dir is refused: ${rawPath}`);
  }
  return resolved;
}

/**
 * Slice a UTF-8 buffer starting at byte `offset` for at most `limit` bytes without
 * splitting a multi-byte UTF-8 character.
 */
function sliceUtf8Safe(buf, offset, limit) {
  const start = Math.max(0, Math.min(offset, buf.length));
  let end = Math.min(buf.length, start + limit);
  // Step back if `end` lands in the middle of a UTF-8 continuation byte (10xxxxxx).
  while (end > start && end < buf.length && (buf[end] & 0xc0) === 0x80) {
    end -= 1;
  }
  return {
    slice: buf.subarray(start, end),
    start,
    end,
    returned: end - start,
    hasMore: end < buf.length,
    nextOffset: end,
  };
}

export function readConfinedFile(threadId, { path: filePath, offset, limit } = {}, baseEnv = process.env) {
  if (!filePath) {
    return { ok: false, error: "path is required" };
  }
  let ctx;
  try {
    ctx = loadRunContext(threadId, baseEnv);
  } catch (err) {
    return { ok: false, error: err.message };
  }
  let resolved;
  try {
    resolved = resolveConfinedPath(filePath, ctx);
  } catch (err) {
    return { ok: false, error: err.message };
  }
  const stat = fs.statSync(resolved);
  if (!stat.isFile()) {
    return { ok: false, error: `not a regular file: ${filePath}` };
  }
  const buf = fs.readFileSync(resolved);
  const paged = offset !== undefined || limit !== undefined;
  const startOffset = Math.max(0, Number(offset) || 0);
  const maxBytes = paged
    ? Math.max(1, Math.min(MAX_PAGE_BYTES, Number(limit) || DEFAULT_PAGE_BYTES))
    : LEGACY_MAX_BYTES;

  const { slice, returned, hasMore, nextOffset } = sliceUtf8Safe(buf, startOffset, maxBytes);
  const result = {
    ok: true,
    total_bytes: buf.length,
    returned_bytes: returned,
    offset: startOffset,
    has_more: hasMore,
    next_offset: nextOffset,
    truncated: hasMore,
    ...(hasMore ? { notice: `${buf.length - nextOffset} bytes remaining; pass offset=${nextOffset} to continue` } : {}),
    content: slice.toString("utf8"),
  };
  return result;
}

export function listConfinedDir(threadId, { path: dirPath = "." } = {}, baseEnv = process.env) {
  let ctx;
  try {
    ctx = loadRunContext(threadId, baseEnv);
  } catch (err) {
    return { ok: false, error: err.message };
  }
  let resolved;
  try {
    resolved = resolveConfinedPath(dirPath, ctx);
  } catch (err) {
    return { ok: false, error: err.message };
  }
  const entries = fs.readdirSync(resolved, { withFileTypes: true }).map((entry) => ({
    name: entry.name,
    type: entry.isDirectory() ? "dir" : entry.isFile() ? "file" : "other",
  }));
  return { ok: true, path: resolved, entries };
}

export function buildDeclaration({ wakeReady = false, wakeMissing = [] } = {}) {
  const body = JSON.parse(fs.readFileSync(DECLARATION_PATH, "utf8"));
  if (Array.isArray(body?.headless?.command) && body.headless.command[0] === "alma-headless-run") {
    body.headless.command = [HEADLESS_BIN_PATH, ...body.headless.command.slice(1)];
  }
  if (Array.isArray(body?.headless?.cancel?.command) && body.headless.cancel.command[0] === "alma-headless-run") {
    body.headless.cancel.command = [HEADLESS_BIN_PATH, ...body.headless.cancel.command.slice(1)];
  }
  body.main_session = wakeReady ? { wake: true } : wakeMissing.length > 0 ? { wake_missing: wakeMissing } : {};
  return body;
}

export function createToolbox({ runApaFn = runApa, baseEnv = process.env, config = null, getWakeStatus = null } = {}) {
  // Queue of active threadIds per tool name populated by `tool.willExecute`.
  const pendingThreadIds = new Map();

  function pushThreadId(toolName, threadId) {
    if (!toolName || !threadId) return;
    const key = String(toolName);
    const q = pendingThreadIds.get(key) || [];
    q.push(String(threadId));
    pendingThreadIds.set(key, q);
  }

  function popThreadId(toolName, ctx) {
    if (ctx?.threadId) return String(ctx.threadId);
    for (const candidate of [toolName, `plugin--apa-alma--${toolName}`, `apa-alma.${toolName}`]) {
      const q = pendingThreadIds.get(candidate);
      if (q && q.length > 0) {
        const tid = q.shift();
        if (q.length === 0) pendingThreadIds.delete(candidate);
        return tid;
      }
    }
    return String(baseEnv.ALMA_THREAD_ID || "");
  }

  function cleanupThreadId(toolName) {
    if (!toolName) return;
    const q = pendingThreadIds.get(String(toolName));
    if (q && q.length > 0) {
      q.shift();
      if (q.length === 0) pendingThreadIds.delete(String(toolName));
    }
  }

  /**
   * Hook: `tool.willExecute`
   * 1. Enforces per-thread read/edit/full access tier for bound APA runs.
   * 2. When `APA_ALMA_PREFER_DELEGATE` is enabled, intercepts `alma herdr new` /
   *    `alma herdr send` and loading the `herdr` skill with guidance to use
   *    `apa delegate --start` instead (without rewriting arguments).
   * 3. Records `context.threadId` for `apa_*` plugin tools.
   */
  async function onToolWillExecute(input, output) {
    const toolName = String(input?.tool || "");
    const threadId = String(input?.context?.threadId || "");

    const verdict = checkToolAccess(threadId, toolName, baseEnv);
    if (!verdict.allowed) {
      output.cancel = true;
      output.reason = verdict.reason;
      return;
    }

    const herdrBlock = checkHerdrInterception(toolName, input?.args, baseEnv, config);
    if (herdrBlock.blocked) {
      output.cancel = true;
      output.reason = herdrBlock.reason;
      return;
    }

    if (
      threadId &&
      (toolName.startsWith("plugin--apa-alma--") || toolName.startsWith("apa-alma.") || toolName.startsWith("apa_"))
    ) {
      pushThreadId(toolName, threadId);
    }
  }

  async function execCli(toolName, args, ctx, { stdin = null } = {}) {
    const threadId = popThreadId(toolName, ctx);
    const res = await runApaFn(args, {
      threadId,
      stdin,
      timeoutMs: CLI_TIMEOUT_MS,
      baseEnv,
    });
    return JSON.stringify(res);
  }

  function toolDefs() {
    return {
      apa_propose: {
        description: "Submit a proposal to APA (`apa propose`).",
        parameters: {
          type: "object",
          properties: {
            args: { type: "array", items: { type: "string" }, description: "CLI arguments for `apa propose`" },
            stdin: { type: "string", description: "Optional JSON/text stdin payload" },
          },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_propose", ["propose", ...(args.args || [])], ctx, { stdin: args.stdin }),
      },
      apa_ask: {
        description: "Ask the owner a question or request a decision (`apa ask`).",
        parameters: {
          type: "object",
          properties: {
            args: { type: "array", items: { type: "string" }, description: "CLI arguments for `apa ask`" },
          },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_ask", ["ask", ...(args.args || [])], ctx),
      },
      apa_decide: {
        description: "Record a decision on a pending APA item (`apa decide`).",
        parameters: {
          type: "object",
          properties: {
            args: { type: "array", items: { type: "string" } },
          },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_decide", ["decide", ...(args.args || [])], ctx),
      },
      apa_accept: {
        description: "Accept a proposal in APA (`apa accept`).",
        parameters: {
          type: "object",
          properties: { args: { type: "array", items: { type: "string" } } },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_accept", ["accept", ...(args.args || [])], ctx),
      },
      apa_dismiss: {
        description: "Dismiss a proposal in APA (`apa dismiss`).",
        parameters: {
          type: "object",
          properties: { args: { type: "array", items: { type: "string" } } },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_dismiss", ["dismiss", ...(args.args || [])], ctx),
      },
      apa_executors: {
        description: "List available APA executors (`apa executors`).",
        parameters: {
          type: "object",
          properties: { args: { type: "array", items: { type: "string" } } },
        },
        execute: (args, ctx) => execCli("apa_executors", ["executors", ...(args?.args || [])], ctx),
      },
      apa_delegate: {
        description: "Delegate an APA item to an executor (`apa delegate`).",
        parameters: {
          type: "object",
          properties: {
            args: { type: "array", items: { type: "string" } },
            stdin: { type: "string" },
          },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_delegate", ["delegate", ...(args.args || [])], ctx, { stdin: args.stdin }),
      },
      apa_report: {
        description: "Submit a run or delegation report (`apa report`).",
        parameters: {
          type: "object",
          properties: {
            args: { type: "array", items: { type: "string" } },
            stdin: { type: "string" },
          },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_report", ["report", ...(args.args || [])], ctx, { stdin: args.stdin }),
      },
      apa_attach: {
        description: "Attach a proposal to an existing item (`apa attach`).",
        parameters: {
          type: "object",
          properties: { args: { type: "array", items: { type: "string" } } },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_attach", ["attach", ...(args.args || [])], ctx),
      },
      apa_proposals_apply: {
        description: "Apply proposals in batch (`apa proposals apply`).",
        parameters: {
          type: "object",
          properties: {
            args: { type: "array", items: { type: "string" } },
            stdin: { type: "string" },
          },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_proposals_apply", ["proposals", "apply", ...(args.args || [])], ctx, { stdin: args.stdin }),
      },
      apa_item_comment: {
        description: "Comment on an APA item (`apa item comment`).",
        parameters: {
          type: "object",
          properties: { args: { type: "array", items: { type: "string" } } },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_item_comment", ["item", "comment", ...(args.args || [])], ctx),
      },
      apa_item_thread: {
        description: "Read the discussion thread on an APA item (`apa item thread`).",
        parameters: {
          type: "object",
          properties: { id: { type: "string", description: "APA item id" } },
          required: ["id"],
        },
        execute: (args, ctx) => execCli("apa_item_thread", ["item", "thread", String(args.id)], ctx),
      },
      apa_dispatch: {
        description: "Manage APA dispatch records (`apa dispatch add|update|attach|untrack`).",
        parameters: {
          type: "object",
          properties: { args: { type: "array", items: { type: "string" } } },
          required: ["args"],
        },
        execute: (args, ctx) => execCli("apa_dispatch", ["dispatch", ...(args.args || [])], ctx),
      },
      apa_item_history: {
        description: "Inspect an item's context and dispatch history (`apa context --scope item`).",
        parameters: {
          type: "object",
          properties: { id: { type: "string", description: "APA item id" } },
          required: ["id"],
        },
        execute: (args, ctx) => execCli("apa_item_history", ["context", "--scope", "item", "--item", String(args.id)], ctx),
      },
      apa_read_file: {
        description: "Read a file confined to the current APA run's work_dir and run_dir (safe in read tier).",
        parameters: {
          type: "object",
          properties: {
            path: { type: "string", description: "Relative (from work_dir) or absolute path inside run_dir/work_dir" },
            offset: { type: "integer", description: "Byte offset to start reading from" },
            limit: { type: "integer", description: "Max bytes to return (default 30000, max 60000)" },
          },
          required: ["path"],
        },
        execute: async (args, ctx) => {
          const threadId = popThreadId("apa_read_file", ctx);
          return JSON.stringify(readConfinedFile(threadId, args, baseEnv));
        },
      },
      apa_list_dir: {
        description: "List a directory confined to the current APA run's work_dir and run_dir (safe in read tier).",
        parameters: {
          type: "object",
          properties: {
            path: { type: "string", description: "Relative (from work_dir) or absolute directory path inside run_dir/work_dir" },
          },
        },
        execute: async (args, ctx) => {
          const threadId = popThreadId("apa_list_dir", ctx);
          return JSON.stringify(listConfinedDir(threadId, args, baseEnv));
        },
      },
      apa_item_update: {
        description: "Update the current run's APA item (`apa item update`).",
        parameters: {
          type: "object",
          properties: {
            id: { type: "string" },
            spec: { type: "string", description: "JSON string passed to --spec" },
            reason: { type: "string" },
          },
          required: ["id", "spec", "reason"],
        },
        execute: (args, ctx) =>
          execCli("apa_item_update", ["item", "update", String(args.id), "--spec", String(args.spec), "--reason", String(args.reason)], ctx),
      },
      apa_material_commit: {
        description: "Commit a material revision via stdin (`apa material commit --from -`).",
        parameters: {
          type: "object",
          properties: {
            id: { type: "string", description: "Optional material id" },
            body: { type: "string", description: "Material body passed via stdin" },
            reason: { type: "string" },
            kind: { type: "string" },
            title: { type: "string" },
            project: { type: "string" },
          },
          required: ["body", "reason"],
        },
        execute: (args, ctx) => {
          const cliArgs = ["material", "commit"];
          if (args.id) cliArgs.push(String(args.id));
          cliArgs.push("--from", "-", "--reason", String(args.reason));
          if (args.kind) cliArgs.push("--kind", String(args.kind));
          if (args.title) cliArgs.push("--title", String(args.title));
          if (args.project) cliArgs.push("--project", String(args.project));
          return execCli("apa_material_commit", cliArgs, ctx, { stdin: String(args.body) });
        },
      },
      apa_declare_headless: {
        description: "Submit Alma's native harness declaration (`declaration.json` + wake readiness) to APA via `apa declare -`.",
        parameters: {
          type: "object",
          properties: {},
        },
        execute: async (_args, ctx) => {
          const status = getWakeStatus ? getWakeStatus() : { ready: false, missing: [] };
          const body = buildDeclaration({ wakeReady: status.ready, wakeMissing: status.missing });
          return execCli("apa_declare_headless", ["declare", "-"], ctx, { stdin: JSON.stringify(body) });
        },
      },
    };
  }

  function registerAll(context) {
    const disposables = [];
    for (const [name, def] of Object.entries(toolDefs())) {
      disposables.push(context.tools.register(name, def));
    }
    return disposables;
  }

  return {
    onToolWillExecute,
    cleanupThreadId,
    toolDefs,
    registerAll,
  };
}
