/**
 * Opt-in switch (default OFF) to route Alma coding work from `herdr` to APA's
 * `apa delegate --start`.
 *
 * Activation:
 * - Environment variable: `APA_ALMA_PREFER_DELEGATE=1` (or `true` / `yes` / `on`)
 * - Or plugin config: `{ preferDelegate: true }` (or `{ prefer_delegate: true }`)
 *
 * When disabled (the default):
 * - System prompt herdr rules are left completely untouched.
 * - `alma herdr new`, `alma herdr send`, and the `herdr` skill are not intercepted.
 *
 * When enabled:
 * - Soft guidance (`chat.system.transform`): replaces/overrides Alma's built-in
 *   "Coding work always goes to herdr" rule, instructing the model to prefer
 *   `apa delegate --start` (picking or creating the right `--parent` item and
 *   startable `--assignee` executor first).
 * - Hard interception (`tool.willExecute`): cancels `Bash` calls invoking
 *   `alma herdr new` / `alma herdr send` and `Skill` calls loading `herdr`,
 *   returning a clear guidance reason without rewriting command arguments.
 */

export const ENV_PREFER_DELEGATE = "APA_ALMA_PREFER_DELEGATE";

export const DELEGATE_GUIDANCE = [
  "- Coding work prefers APA delegation (`apa delegate --start` or `apa_delegate` with `start: true`) instead of `alma herdr`.",
  "- Before delegating a coding task: list startable executors (`apa executors` / `apa_executors`), select or create an appropriate `--parent` item in APA, and pass `--parent <item_id>` and `--assignee <executor_id>` to `apa delegate --start`.",
  "- Do not invoke `alma herdr new`, `alma herdr send`, or load the `herdr` skill while `APA_ALMA_PREFER_DELEGATE` is enabled.",
].join("\n");

export const HERDR_BLOCK_REASON =
  "APA_ALMA_PREFER_DELEGATE is enabled: do not use `alma herdr new` / `alma herdr send` or load the `herdr` skill for coding work. " +
  "Use `apa delegate --start` (or `apa_delegate` with `start: true`) instead: first select or create an appropriate `--parent` APA item and choose a startable `--assignee` executor via `apa executors`.";

const TRUTHY = new Set(["1", "true", "yes", "on"]);

// Built-in Alma system prompt lines that force coding work to herdr.
const BUILTIN_HERDR_LINE_PATTERNS = [
  /^-\s*Coding work always goes to herdr\.[^\n]*$/gim,
  /^-\s*To hand it off:\s*Alma is a herdr client,[^\n]*$/gim,
  /^-\s*Drive herdr only with `alma herdr`[^\n]*$/gim,
  /^-\s*Every task you hand off is yours until it is over\.[^\n]*herdr[^\n]*$/gim,
];

const HERDR_CMD_RE = /(?:^|[;&|()\n`]\s*|\s)alma\s+herdr\s+(?:new|send)(?:\s|$|[;&|)`])/i;

export function isPreferDelegateEnabled(env = process.env, config = null) {
  if (config && typeof config === "object") {
    if (config.preferDelegate === true || config.prefer_delegate === true) {
      return true;
    }
    if (config.preferDelegate === false || config.prefer_delegate === false) {
      return false;
    }
  }
  const raw = env?.[ENV_PREFER_DELEGATE];
  if (typeof raw === "boolean") return raw;
  if (typeof raw === "string") {
    return TRUTHY.has(raw.trim().toLowerCase());
  }
  return false;
}

/**
 * Rewrite/override Alma's built-in herdr routing rules in `systemPrompt`.
 * Only call when `isPreferDelegateEnabled(...)` is true.
 */
export function rewriteSystemPromptForDelegate(systemPrompt) {
  const base = typeof systemPrompt === "string" ? systemPrompt : "";
  if (base.includes(DELEGATE_GUIDANCE)) {
    return base;
  }

  let matched = false;
  let replaced = base;
  for (const pattern of BUILTIN_HERDR_LINE_PATTERNS) {
    replaced = replaced.replace(pattern, () => {
      if (!matched) {
        matched = true;
        return DELEGATE_GUIDANCE;
      }
      return "";
    });
  }

  if (matched) {
    return replaced.replace(/\n{3,}/g, "\n\n").trim();
  }

  return base ? `${base}\n\n${DELEGATE_GUIDANCE}` : DELEGATE_GUIDANCE;
}

/**
 * Inspect a `tool.willExecute` invocation and block `alma herdr new`,
 * `alma herdr send`, and loading the `herdr` skill when enabled.
 * Never mutates `args`.
 */
export function checkHerdrInterception(toolName, args, env = process.env, config = null) {
  if (!isPreferDelegateEnabled(env, config)) {
    return { blocked: false };
  }

  const tool = String(toolName || "");
  if (tool === "Skill" || tool.endsWith("_Skill")) {
    const skillName = String(args?.skill || args?.name || "").trim().toLowerCase();
    if (skillName === "herdr") {
      return { blocked: true, reason: HERDR_BLOCK_REASON };
    }
  }

  if (tool === "Bash" || tool.endsWith("_Bash")) {
    const cmd = String(args?.command || "");
    if (HERDR_CMD_RE.test(cmd)) {
      return { blocked: true, reason: HERDR_BLOCK_REASON };
    }
  }

  return { blocked: false };
}
