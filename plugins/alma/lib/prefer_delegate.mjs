/**
 * Opt-in switch (default OFF) that steers Alma coding work from `herdr` to APA's `apa delegate --start`
 * by prompt guidance only. No tool call is ever intercepted.
 *
 * Activation:
 * - Environment variable: `APA_ALMA_PREFER_DELEGATE=1` (or `true` / `yes` / `on`)
 * - Or the plugin setting `preferDelegate` (or `prefer_delegate`); a saved setting wins over the variable.
 *
 * When enabled, `DELEGATE_GUIDANCE` goes into the USER.md block (or onto a thread's first message). It tells the
 * model to prefer `apa delegate --start` over Alma's built-in "Coding work always goes to herdr" rule, whose text
 * itself stays (Alma does not let plugins rewrite its system prompt).
 */

export const ENV_PREFER_DELEGATE = "APA_ALMA_PREFER_DELEGATE";

export const DELEGATE_GUIDANCE = [
  "- Coding work prefers APA delegation (`apa delegate --start` or `apa_delegate` with `start: true`) instead of `alma herdr`.",
  "- Before delegating a coding task: list startable executors (`apa executors` / `apa_executors`), select or create an appropriate `--parent` item in APA, and pass `--parent <item_id>` and `--assignee <executor_id>` to `apa delegate --start`.",
].join("\n");

const TRUTHY = new Set(["1", "true", "yes", "on"]);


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
