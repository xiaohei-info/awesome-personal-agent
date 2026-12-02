/**
 * Per-thread APA run context binding and credential isolation for Alma.
 *
 * Alma runs all threads inside one long-lived local server process (localhost:23001),
 * so process.env never belongs to any individual background run. Instead:
 *
 *   1. `alma-headless-run` creates (or resumes) an Alma thread and registers a
 *      binding file `<stateDir>/bindings/<threadId>.json` containing:
 *      { threadId, runContextPath, runId, accessTier, createdAt, pid }
 *      before sending the prompt, and removes it on exit.
 *   2. Inside the Alma server, every plugin hook (`chat.message.willSend`,
 *      `chat.message.didReceive`, `tool.willExecute`, `tool.didExecute`,
 *      `chat.subagent.didComplete`) receives `threadId` and looks up that thread's
 *      binding.
 *   3. Every `apa` CLI call for a bound thread receives `APA_RUN_CONTEXT=<path>`
 *      and `APA_HARNESS=alma` + `APA_SESSION=<threadId>`, never inheriting any
 *      ambient `APA_RUN` / `APA_TOKEN` from another run.
 *   4. If a thread is marked as an APA run (binding exists) but its run context
 *      file is gone or unreadable, it fails closed (throws RunContextError) and
 *      NEVER falls back to the Alma host's standing APA_TOKEN.
 */
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export const HARNESS = "alma";
export const VAR_RUN_CONTEXT = "APA_RUN_CONTEXT";
export const VAR_RUN = "APA_RUN";
export const RUN_MARK = ".apa-run";
export const VALID_TIERS = new Set(["read", "edit", "full"]);

// Tool names as Alma sees them: plugin tools are registered as `plugin--<pluginId>--<name>`.
export const PLUGIN_TOOL_PREFIX = "plugin--apa-alma--";

// APA tools a bound background run may call in every tier (mirrors the Hermes `apa` toolset). Host-level tools
// (`apa_wake_cli`, `apa_declare_headless`) are never available to a bound run.
export const RUN_APA_TOOLS = new Set([
  "apa_propose",
  "apa_ask",
  "apa_decide",
  "apa_accept",
  "apa_dismiss",
  "apa_executors",
  "apa_delegate",
  "apa_report",
  "apa_attach",
  "apa_proposals_apply",
  "apa_item_comment",
  "apa_item_thread",
  "apa_dispatch",
  "apa_item_history",
  "apa_read_file",
  "apa_list_dir",
  "apa_item_update",
  "apa_material_commit",
  "apa_item_transition",
  "apa_reminder_list",
  "apa_reminder_read",
  "apa_item_list",
  "apa_item_show",
  "apa_project_list",
  "apa_project_show",
  "apa_material_list",
  "apa_material_show",
  "apa_source_event",
  "apa_search",
  "apa_source_propose",
  "apa_source_ignore",
  "apa_source_remind",
  "apa_source_attach",
]);

// Alma built-ins every tier keeps: AttemptCompletion only returns the final answer text.
const ANY_TIER_TOOLS = new Set(["AttemptCompletion"]);
// `edit` and `full` add files and terminal (Hermes `-t apa,file,terminal,no_mcp`). Everything else (MCP, browser,
// send_file, Skill, Task, other plugins, ...) stays refused in every tier.
const FILE_TOOLS = ["Read", "Write", "Edit", "MultiEdit", "EditHashline", "NotebookEdit", "Glob", "Grep"];
const TERMINAL_TOOLS = ["Bash", "BashOutput", "KillShell", "run_script"];
export const TIER_BUILTIN_TOOLS = {
  read: ANY_TIER_TOOLS,
  edit: new Set([...ANY_TIER_TOOLS, ...FILE_TOOLS, ...TERMINAL_TOOLS]),
  full: new Set([...ANY_TIER_TOOLS, ...FILE_TOOLS, ...TERMINAL_TOOLS]),
};

export class RunContextError extends Error {
  constructor(message) {
    super(message);
    this.name = "RunContextError";
  }
}

export function stateDir(env = process.env) {
  if (env.APA_ALMA_STATE_DIR) {
    return env.APA_ALMA_STATE_DIR;
  }
  const configRoot = env.ALMA_CONFIG_DIR || path.join(os.homedir(), ".config", "alma");
  return path.join(configRoot, "apa-state");
}

export function bindingsDir(env = process.env) {
  return path.join(stateDir(env), "bindings");
}

function safeId(threadId) {
  return String(threadId || "").replace(/[^a-zA-Z0-9._-]/g, "_");
}

export function bindingPath(threadId, env = process.env) {
  if (!threadId) {
    throw new RunContextError("threadId is required");
  }
  return path.join(bindingsDir(env), `${safeId(threadId)}.json`);
}

/**
 * Bind an Alma threadId to an APA run context path and access tier.
 * Uses atomic write + 0600 mode so concurrent readers never observe partial JSON.
 */
export function bindThread(threadId, { runContextPath = "", runId = "", accessTier = "read", pid = process.pid } = {}, env = process.env) {
  const tier = VALID_TIERS.has(accessTier) ? accessTier : "read";
  const dir = bindingsDir(env);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  const target = bindingPath(threadId, env);
  const tmp = `${target}.${process.pid}.${Date.now()}.tmp`;
  const payload = {
    threadId: String(threadId),
    runContextPath: runContextPath ? String(runContextPath) : "",
    runId: runId ? String(runId) : "",
    accessTier: tier,
    pid,
    createdAt: new Date().toISOString(),
  };
  fs.writeFileSync(tmp, JSON.stringify(payload, null, 2), { mode: 0o600 });
  fs.renameSync(tmp, target);
  return payload;
}

export function unbindThread(threadId, env = process.env) {
  if (!threadId) return;
  const target = bindingPath(threadId, env);
  try {
    fs.unlinkSync(target);
  } catch (err) {
    if (err?.code !== "ENOENT") throw err;
  }
}

export function getBinding(threadId, env = process.env) {
  if (!threadId) return null;
  const target = bindingPath(threadId, env);
  try {
    const raw = fs.readFileSync(target, "utf8");
    const data = JSON.parse(raw);
    return data && typeof data === "object" ? data : null;
  } catch (err) {
    if (err?.code === "ENOENT") return null;
    throw new RunContextError(`cannot read thread binding for ${threadId}: ${err.message}`);
  }
}

/**
 * Load the APA run context JSON for a thread.
 * Throws RunContextError if the thread is not bound or if the run context file is missing/invalid.
 */
export function loadRunContext(threadId, env = process.env) {
  const binding = getBinding(threadId, env);
  if (!binding) {
    throw new RunContextError("no run context: this Alma thread is not bound to an APA background run");
  }
  if (!binding.runContextPath) {
    throw new RunContextError("no run context: this APA run binding has no APA_RUN_CONTEXT path (refusing to fall back to host credentials)");
  }
  let ctx;
  try {
    ctx = JSON.parse(fs.readFileSync(binding.runContextPath, "utf8"));
  } catch (err) {
    if (err?.code === "ENOENT") {
      throw new RunContextError("no run context: the APA run has ended");
    }
    throw new RunContextError(`no run context: cannot read the run context file (${err.code || err.name})`);
  }
  if (!ctx || typeof ctx !== "object" || !ctx.work_dir || !ctx.run_dir) {
    throw new RunContextError("no run context: the run context file names no directories");
  }
  return { ...ctx, accessTier: binding.accessTier || "read", runContextPath: binding.runContextPath };
}

/**
 * Host environment stripped of any accidental per-run variables inherited by the server process.
 */
export function hostEnv(extra = {}, baseEnv = process.env) {
  const env = { ...baseEnv };
  delete env[VAR_RUN_CONTEXT];
  if (env[VAR_RUN]) {
    delete env[VAR_RUN];
    delete env.APA_TOKEN;
    delete env.APA_PROJECT;
    delete env.APA_RUN_CREDENTIAL_FILE;
  }
  if (env.PATH) {
    env.PATH = env.PATH
      .split(path.delimiter)
      .filter((entry) => path.basename(entry) !== RUN_MARK)
      .join(path.delimiter);
  }
  return { ...env, ...extra };
}

/**
 * Build the subprocess environment for running `apa` on behalf of `threadId`.
 * - If `threadId` is bound to an APA run: passes `APA_RUN_CONTEXT` (fails closed if missing).
 * - If `threadId` is an ordinary user chat (not bound): uses host standing `APA_URL` / `APA_TOKEN`.
 * - Without a `threadId` the caller is unknown and the call is refused, unless `host` marks a deliberate
 *   host-level call (startup declaration, wake run with an explicit run credential).
 */
export function apaEnv(threadId, extra = {}, baseEnv = process.env, { host = false } = {}) {
  if (!threadId && !host) {
    throw new RunContextError("cannot tell which Alma thread made this call; refusing to run apa with host credentials");
  }
  const env = hostEnv(
    {
      APA_HARNESS: HARNESS,
      ...(threadId ? { APA_SESSION: String(threadId) } : {}),
      ...extra,
    },
    baseEnv,
  );
  if (!threadId) {
    return env;
  }
  const binding = getBinding(threadId, baseEnv);
  if (!binding) {
    return env;
  }
  if (!binding.runContextPath || !fs.existsSync(binding.runContextPath)) {
    throw new RunContextError(
      `APA run context for thread ${threadId} is missing or ended; refusing to run apa with host credentials`,
    );
  }
  env[VAR_RUN_CONTEXT] = binding.runContextPath;
  if (binding.runId) {
    env[VAR_RUN] = binding.runId;
  }
  // Ensure the host standing token does not shadow or leak when run context is active
  delete env.APA_TOKEN;
  return env;
}

const shq = (s) => `'${String(s).replaceAll("'", "'\\''")}'`;

/**
 * Shell prefix that gives a command run by Alma's `Bash` tool in a bound APA run thread the run's identity.
 * Alma starts `Bash` in the server's environment (the host's standing `APA_TOKEN`, `APA_SESSION`), so without it
 * a terminal `apa` call in a run would be written under the host key. The CLI lets `APA_RUN_CONTEXT` override
 * `APA_RUN`, `APA_URL` and `APA_TOKEN`, which are unset here to leave no other credential in reach.
 * Returns "" for an ordinary (unbound) thread; throws RunContextError (fail closed) for a bound one whose
 * context is gone.
 */
export function bashRunPrefix(threadId, env = process.env) {
  const binding = threadId ? getBinding(threadId, env) : null;
  if (!binding) return "";
  if (!binding.runContextPath || !fs.existsSync(binding.runContextPath)) {
    throw new RunContextError(`APA run context for thread ${threadId} is missing or ended; refusing to run a command that could use host credentials`);
  }
  const vars = { APA_RUN_CONTEXT: binding.runContextPath, APA_HARNESS: HARNESS, APA_SESSION: String(threadId), ...(binding.runId ? { APA_RUN: binding.runId } : {}) };
  const exported = Object.entries(vars).map(([k, v]) => `${k}=${shq(v)}`).join(" ");
  return `unset APA_TOKEN APA_URL APA_PROJECT APA_RUN_CREDENTIAL_FILE; export ${exported}; `;
}

function hasBindings(env) {
  try {
    return fs.readdirSync(bindingsDir(env)).some((name) => name.endsWith(".json"));
  } catch (err) {
    if (err?.code === "ENOENT") return false;
    throw err;
  }
}

/**
 * Check whether a tool call is allowed under the thread's access tier.
 * Bound runs get an allowlist per tier; anything not listed is refused. Returns { allowed: true } or
 * { allowed: false, reason: string } (Alma does not show the reason to the model, only that a hook cancelled it).
 */
export function checkToolAccess(threadId, toolName, env = process.env) {
  const name = String(toolName || "");
  if (!threadId) {
    // An unknown caller may be a bound run: refuse while any run is bound.
    return hasBindings(env)
      ? { allowed: false, reason: `Tool "${name}" refused: the calling Alma thread is unknown while APA runs are active.` }
      : { allowed: true };
  }
  const binding = getBinding(threadId, env);
  if (!binding) return { allowed: true }; // Ordinary user chat

  const tier = VALID_TIERS.has(binding.accessTier) ? binding.accessTier : "read";
  const apaTool = name.startsWith(PLUGIN_TOOL_PREFIX) ? name.slice(PLUGIN_TOOL_PREFIX.length) : "";
  if (apaTool ? RUN_APA_TOOLS.has(apaTool) : TIER_BUILTIN_TOOLS[tier].has(name)) {
    return { allowed: true };
  }
  return {
    allowed: false,
    reason: `Tool "${name}" is not available in an APA ${tier}-tier run.`,
  };
}
