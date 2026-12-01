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
 * - Soft guidance: the first turn of each thread carries guidance that overrides
 *   Alma's built-in "Coding work always goes to herdr" rule, instructing the model to
 *   prefer `apa delegate --start` (picking or creating the right `--parent` item and
 *   startable `--assignee` executor first). Alma does not let plugins rewrite the
 *   system prompt (`chat.system.transform` is not emitted to plugins).
 * - Hard interception (`tool.willExecute`): cancels `Bash` calls that actually
 *   execute `alma herdr new` / `alma herdr send` and `Skill` calls loading `herdr`,
 *   returning a clear guidance reason without rewriting command arguments.
 *   The Bash command is shell-tokenized and split into simple commands
 *   (`;` `&&` `||` `|` `&` newline, `( )` subshells, `$( )` and backticks);
 *   only a simple command whose leading words are `alma herdr new|send` matches,
 *   after leading `NAME=value` assignments and `env` / `command` / `sudo` /
 *   `exec` / `nohup` prefixes. Strings passed to `bash|sh|zsh -c` and `eval`
 *   are parsed the same way, recursively. Text inside quoted arguments, heredoc
 *   bodies and comments never matches. A command that cannot be parsed
 *   (unbalanced quotes etc.) is let through rather than blocked.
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
    if (runsHerdrDispatch(cmd)) {
      return { blocked: true, reason: HERDR_BLOCK_REASON };
    }
  }

  return { blocked: false };
}

// ---- Bash command scanning -------------------------------------------------

/**
 * Split a Bash command into the simple commands the shell would execute, each
 * as its list of words (quotes removed, redirections dropped). Commands inside
 * `( )`, `$( )`, `<( )` and backticks are returned as their own entries.
 * Quoted text stays inside its word, and heredoc bodies and comments are
 * skipped, so they never form command words. Not a full shell parser: enough
 * to tell a real `alma herdr new` from one merely mentioned in text.
 */
export function simpleCommands(src) {
  const out = [];
  try {
    scan(String(src ?? ""), 0, null, out);
  } catch (err) {
    if (err instanceof ShellParseError) return null;
    throw err;
  }
  return out;
}

class ShellParseError extends Error {}

const MAX_NESTING = 8;

/**
 * True when running `src` would execute `alma herdr new|send`, including via
 * `bash|sh|zsh -c '<string>'` and `eval`. Unparseable input returns false.
 */
export function runsHerdrDispatch(src, depth = 0) {
  if (depth > MAX_NESTING) return false;
  const cmds = simpleCommands(src);
  if (!cmds) return false;
  return cmds.some((words) => {
    const k = commandStart(words);
    if (k < 0) return false;
    if (isAlmaHerdr(words, k)) return true;
    const nested = nestedScript(words, k);
    return nested !== null && runsHerdrDispatch(nested, depth + 1);
  });
}

function scan(s, i, stop, out) {
  let words = [];
  let word = null; // null = between words
  let dropNext = false; // next word is a redirection target
  let heredocs = [];
  const endWord = () => {
    if (word === null) return;
    if (dropNext) dropNext = false;
    else words.push(word);
    word = null;
  };
  const endCmd = () => {
    endWord();
    if (words.length) out.push(words);
    words = [];
    dropNext = false;
  };

  while (i < s.length) {
    const c = s[i];
    if (c === stop) {
      endCmd();
      return i + 1;
    }
    switch (c) {
      case " ":
      case "\t":
        endWord();
        i++;
        break;
      case "\n":
        endCmd();
        i = skipHeredocs(s, i + 1, heredocs);
        heredocs = [];
        break;
      case ";":
      case "|":
      case ")":
        endCmd();
        i++;
        break;
      case "&":
        if (s[i + 1] === ">") {
          endWord();
          i = redirect(s, i + 1);
          dropNext = true;
        } else {
          endCmd();
          i++;
        }
        break;
      case "(":
        endCmd();
        i = scan(s, i + 1, ")", out);
        break;
      case "<":
      case ">": {
        if (word !== null && /^\d+$/.test(word)) word = null; // fd number: 2>, 0<
        else endWord();
        if (s[i + 1] === "(") {
          // process substitution runs its command
          i = scan(s, i + 2, ")", out);
          break;
        }
        if (c === "<" && s[i + 1] === "<" && s[i + 2] !== "<") {
          const doc = readHeredocDelimiter(s, i + 2);
          if (doc.delim !== null) heredocs.push(doc);
          i = doc.end;
          break;
        }
        i = redirect(s, i);
        dropNext = true;
        break;
      }
      case "#":
        if (word === null) {
          while (i < s.length && s[i] !== "\n") i++;
        } else {
          word += c;
          i++;
        }
        break;
      case "\\":
        if (s[i + 1] === "\n") {
          i += 2;
        } else {
          word = (word ?? "") + (s[i + 1] ?? "");
          i += 2;
        }
        break;
      case "'": {
        const end = s.indexOf("'", i + 1);
        if (end === -1) throw new ShellParseError("missing '");
        word = (word ?? "") + s.slice(i + 1, end);
        i = end + 1;
        break;
      }
      case '"': {
        const r = readDoubleQuoted(s, i + 1, out);
        word = (word ?? "") + r.text;
        i = r.end;
        break;
      }
      case "`":
        word = word ?? "";
        i = scan(s, i + 1, "`", out);
        break;
      case "$": {
        const r = readDollar(s, i, out);
        word = (word ?? "") + r.text;
        i = r.end;
        break;
      }
      default:
        word = (word ?? "") + c;
        i++;
    }
  }
  if (stop !== null) throw new ShellParseError(`missing ${stop}`);
  endCmd();
  return i;
}

// Consume a redirection operator starting at i (`>`, `>>`, `>&`, `>|`, `<`, `<&`, `<>`, `<<<`).
function redirect(s, i) {
  i++;
  while (i < s.length && "<>&|".includes(s[i])) i++;
  return i;
}

function readDoubleQuoted(s, i, out) {
  let text = "";
  while (i < s.length && s[i] !== '"') {
    const c = s[i];
    if (c === "\\") {
      text += s[i + 1] ?? "";
      i += 2;
    } else if (c === "`") {
      i = scan(s, i + 1, "`", out);
    } else if (c === "$") {
      const r = readDollar(s, i, out);
      text += r.text;
      i = r.end;
    } else {
      text += c;
      i++;
    }
  }
  if (i >= s.length) throw new ShellParseError('missing "');
  return { text, end: i + 1 };
}

// `$( )` runs a command; `$(( ))` and `${ }` are skipped as part of the word.
function readDollar(s, i, out) {
  if (s[i + 1] === "(" && s[i + 2] === "(") return { text: "", end: skipBalanced(s, i + 3, "(", ")", 2) };
  if (s[i + 1] === "(") return { text: "", end: scan(s, i + 2, ")", out) };
  if (s[i + 1] === "{") return { text: "", end: skipBalanced(s, i + 2, "{", "}", 1) };
  return { text: "$", end: i + 1 };
}

function skipBalanced(s, i, open, close, depth) {
  while (i < s.length && depth > 0) {
    if (s[i] === open) depth++;
    else if (s[i] === close) depth--;
    i++;
  }
  if (depth > 0) throw new ShellParseError(`missing ${close}`);
  return i;
}

// After `<<`: optional `-`, blanks, then the (possibly quoted) delimiter word.
function readHeredocDelimiter(s, i) {
  let stripTabs = false;
  if (s[i] === "-") {
    stripTabs = true;
    i++;
  }
  while (s[i] === " " || s[i] === "\t") i++;
  let delim = "";
  while (i < s.length && !" \t\n;&|<>()".includes(s[i])) {
    const c = s[i];
    if (c === "'" || c === '"') {
      const end = s.indexOf(c, i + 1);
      const stopAt = end === -1 ? s.length : end;
      delim += s.slice(i + 1, stopAt);
      i = stopAt + 1;
    } else if (c === "\\") {
      delim += s[i + 1] ?? "";
      i += 2;
    } else {
      delim += c;
      i++;
    }
  }
  return { delim: delim === "" ? null : delim, stripTabs, end: i };
}

// Skip heredoc bodies that start on the line after their `<<` operator.
function skipHeredocs(s, i, heredocs) {
  for (const { delim, stripTabs } of heredocs) {
    while (i < s.length) {
      let end = s.indexOf("\n", i);
      if (end === -1) end = s.length;
      let line = s.slice(i, end);
      if (stripTabs) line = line.replace(/^\t+/, "");
      i = end + 1;
      if (line === delim) break;
    }
  }
  return Math.min(i, s.length);
}

const ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*\+?=/;
const RESERVED = new Set(["!", "{", "}", "if", "then", "else", "elif", "do", "while", "until", "time"]);
const ENV_ARG_OPTS = new Set(["-u", "-C", "-S", "-P", "--unset", "--chdir", "--split-string"]);
const SUDO_ARG_OPTS = new Set(["-u", "-g", "-p", "-C", "-r", "-t", "-U", "-T", "-D"]);
const NO_ARG_OPTS = new Set(["-a"]); // exec -a <name>
const PREFIXES = new Set(["env", "command", "sudo", "exec", "nohup"]);

function base(word) {
  return String(word ?? "").split("/").pop().toLowerCase();
}

// Index of the word that names the program after assignments, reserved words
// and `env` / `command` / `sudo` / `exec` / `nohup` prefixes; -1 when nothing runs.
function commandStart(words) {
  let k = 0;
  for (;;) {
    while (k < words.length && ASSIGN_RE.test(words[k])) k++;
    const w = words[k];
    if (w === undefined) return -1;
    if (RESERVED.has(w)) {
      k++;
      continue;
    }
    const name = base(w);
    if (PREFIXES.has(name)) {
      const argOpts = name === "env" ? ENV_ARG_OPTS : name === "sudo" ? SUDO_ARG_OPTS : NO_ARG_OPTS;
      k++;
      while (k < words.length && words[k].startsWith("-")) {
        const opt = words[k++];
        if (opt === "--") break;
        if (name === "command" && /[vV]/.test(opt)) return -1; // lookup only, does not run
        if (argOpts.has(opt)) k++;
      }
      continue;
    }
    return k;
  }
}

function isAlmaHerdr(words, k) {
  return (
    base(words[k]) === "alma" &&
    String(words[k + 1] ?? "").toLowerCase() === "herdr" &&
    ["new", "send"].includes(String(words[k + 2] ?? "").toLowerCase())
  );
}

const SHELLS = new Set(["bash", "sh", "zsh", "dash", "ksh"]);
const SHELL_ARG_OPTS = new Set(["-o", "+o", "-O", "+O", "--rcfile", "--init-file"]);

// The script a simple command runs as code: `eval <args>` or `<shell> ... -c <string>`.
function nestedScript(words, k) {
  const name = base(words[k]);
  if (name === "eval") return words.slice(k + 1).join(" ");
  if (!SHELLS.has(name)) return null;
  let j = k + 1;
  let hasC = false;
  while (j < words.length && /^[-+]/.test(words[j])) {
    const opt = words[j++];
    if (opt === "--" || opt === "-") break;
    if (SHELL_ARG_OPTS.has(opt)) j++;
    else if (/^-[A-Za-z]+$/.test(opt) && opt.includes("c")) hasC = true;
  }
  return hasC && j < words.length ? words[j] : null;
}

/** True when a simple command's leading words execute `alma herdr new|send` directly. */
export function isHerdrDispatch(words) {
  const k = commandStart(words);
  return k >= 0 && isAlmaHerdr(words, k);
}
