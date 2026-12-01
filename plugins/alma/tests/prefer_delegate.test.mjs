import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { createInjector } from "../lib/inject.mjs";
import {
  DELEGATE_GUIDANCE,
  HERDR_BLOCK_REASON,
  checkHerdrInterception,
  isPreferDelegateEnabled,
  runsHerdrDispatch,
  simpleCommands,
} from "../lib/prefer_delegate.mjs";
import { createToolbox } from "../lib/tools.mjs";

// Keep binding lookups away from the real ~/.config/alma state.
const ROOT = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-pd-"));
const STATE = { APA_ALMA_STATE_DIR: path.join(ROOT, "state"), ALMA_CONFIG_DIR: path.join(ROOT, "alma") };
test.after(() => fs.rmSync(ROOT, { recursive: true, force: true }));

test("preferDelegate defaults to OFF: preserves built-in herdr rules and never intercepts alma herdr or herdr skill", async () => {
  assert.equal(isPreferDelegateEnabled({}), false);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "0" }), false);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "false" }), false);

  // 1. The first turn carries the guide but no delegate guidance
  const injector = createInjector({
    baseEnv: STATE,
    runApaFn: async () => ({ ok: true, stdout: "[APA GUIDE]" }),
  });
  const msgOut = {};
  await injector.onMessageWillSend({ threadId: "th_default", content: "Fix the bug" }, msgOut);
  assert.ok(msgOut.content.includes("[APA GUIDE]"));
  assert.ok(!msgOut.content.includes(DELEGATE_GUIDANCE));

  // 2. tool.willExecute does not intercept alma herdr new / send or Skill(herdr)
  const toolbox = createToolbox({ baseEnv: STATE });

  const outNew = {};
  await toolbox.onToolWillExecute(
    { tool: "Bash", args: { command: 'alma herdr new --workspace w1 "fix bug"' }, context: { threadId: "th_default" } },
    outNew,
  );
  assert.notEqual(outNew.cancel, true);

  const outSend = {};
  await toolbox.onToolWillExecute(
    { tool: "Bash", args: { command: 'alma herdr send w1:p1 "continue"' }, context: { threadId: "th_default" } },
    outSend,
  );
  assert.notEqual(outSend.cancel, true);

  const outSkill = {};
  await toolbox.onToolWillExecute(
    { tool: "Skill", args: { skill: "herdr" }, context: { threadId: "th_default" } },
    outSkill,
  );
  assert.notEqual(outSkill.cancel, true);
});

test("preferDelegate ON (env or config): the first turn of a thread carries the delegate guidance once", async () => {
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "1" }), true);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "true" }), true);
  assert.equal(isPreferDelegateEnabled({}, { preferDelegate: true }), true);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "1" }, { preferDelegate: false }), false);

  const injector = createInjector({
    baseEnv: { ...STATE, APA_ALMA_PREFER_DELEGATE: "1" },
    runApaFn: async () => ({ ok: true, stdout: "[APA GUIDE]" }),
  });

  const msgOut = {};
  await injector.onMessageWillSend({ threadId: "th_on", content: "Fix the bug" }, msgOut);
  assert.ok(msgOut.content.includes(DELEGATE_GUIDANCE));
  assert.ok(msgOut.content.includes("[APA GUIDE]"));
  assert.ok(msgOut.content.endsWith("Fix the bug"));

  const msgOut2 = {};
  await injector.onMessageWillSend({ threadId: "th_on", content: "Again" }, msgOut2);
  assert.ok(!msgOut2.content.includes(DELEGATE_GUIDANCE));
});

test("preferDelegate ON: tool.willExecute intercepts alma herdr new/send and herdr skill without mutating args", async () => {
  const env = { ...STATE, APA_ALMA_PREFER_DELEGATE: "1" };
  const toolbox = createToolbox({ baseEnv: env });

  // 1. Intercepts `alma herdr new`
  const newArgs = { command: 'cd ~/repo && alma herdr new --workspace w1 "implement feature"' };
  const outNew = {};
  await toolbox.onToolWillExecute({ tool: "Bash", args: newArgs, context: { threadId: "th_1" } }, outNew);
  assert.equal(outNew.cancel, true);
  assert.equal(outNew.reason, HERDR_BLOCK_REASON);
  assert.match(outNew.reason, /apa delegate --start/);
  assert.match(outNew.reason, /--parent/);
  assert.match(outNew.reason, /--assignee/);
  assert.equal(outNew.args, undefined);
  assert.equal(newArgs.command, 'cd ~/repo && alma herdr new --workspace w1 "implement feature"');

  // 2. Intercepts `alma herdr send`
  const sendArgs = { command: 'alma herdr send w1:p2 "run tests"' };
  const outSend = {};
  await toolbox.onToolWillExecute({ tool: "Bash", args: sendArgs, context: { threadId: "th_1" } }, outSend);
  assert.equal(outSend.cancel, true);
  assert.match(outSend.reason, /apa delegate --start/);
  assert.equal(outSend.args, undefined);

  // 3. Intercepts loading `herdr` skill
  const skillArgs = { skill: "herdr" };
  const outSkill = {};
  await toolbox.onToolWillExecute({ tool: "Skill", args: skillArgs, context: { threadId: "th_1" } }, outSkill);
  assert.equal(outSkill.cancel, true);
  assert.match(outSkill.reason, /apa delegate --start/);

  // 4. Allows non-herdr skills and read-only inspection commands
  const outOtherSkill = {};
  await toolbox.onToolWillExecute({ tool: "Skill", args: { skill: "presentations" }, context: { threadId: "th_1" } }, outOtherSkill);
  assert.notEqual(outOtherSkill.cancel, true);

  assert.equal(checkHerdrInterception("Bash", { command: "alma herdr workspaces" }, env).blocked, false);
  assert.equal(checkHerdrInterception("Bash", { command: "git status" }, env).blocked, false);
});

const ON = { APA_ALMA_PREFER_DELEGATE: "1" };
const blocked = (command) => checkHerdrInterception("Bash", { command }, ON).blocked;

test("preferDelegate ON: text that only mentions alma herdr new/send is never blocked", () => {
  const mentions = [
    // quoted arguments to other commands
    'echo "next: alma herdr new --workspace w1"',
    "echo 'alma herdr send w1:p1 go'",
    'alma personal dispatch "please run alma herdr new for the fix"',
    'apa item add --title t --body "hand off via alma herdr send w1:p1 later"',
    'apa item comment itm_x --text "do not use alma herdr new; use apa delegate"',
    'git commit -m "docs: explain alma herdr new and alma herdr send"',
    "git commit -m 'feat: wrap alma herdr send'",
    'grep -rn "alma herdr new" plugins/',
    'printf "%s\\n" "alma herdr new" "alma herdr send"',
    // unquoted words that are arguments, not the program
    "echo alma herdr new",
    "man alma herdr new",
    // comments
    "git status # then alma herdr new",
    "# alma herdr send w1:p1 hi\ngit status",
    // heredoc bodies (quoted and unquoted delimiters, <<-)
    "cat > task.md <<'EOF'\nalma herdr new --workspace w1 \"x\"\nalma herdr send w1:p1 go\nEOF\ngit add task.md",
    "apa item add --body - <<EOF\n  step 1: alma herdr new\nEOF",
    "cat <<-END\n\talma herdr send w1 x\n\tEND\necho done",
    "python3 - <<'PY'\nimport os\nos.system('alma herdr new')\nPY",
    // lookups and other herdr subcommands
    "command -v alma && alma herdr workspaces",
    "alma herdr list",
    "alma herdr read w1:p1",
    // documented gaps: only run indirectly
    "bash <<EOF\nalma herdr new --workspace w1 x\nEOF",
    "bash run.sh",
  ];
  for (const command of mentions) {
    assert.equal(blocked(command), false, command);
  }
});

test("preferDelegate ON: real alma herdr new/send invocations are blocked, including nested forms", () => {
  const real = [
    'alma herdr new --workspace w1 "fix bug"',
    "alma herdr send w1:p1 continue",
    "cd ~/repo && alma herdr new --workspace w1 x",
    "git pull || alma herdr send w1:p1 retry",
    "git status; alma herdr new --workspace w1 x",
    "git status\nalma herdr send w1:p1 x",
    "echo hi | alma herdr send w1:p1 -",
    "sleep 1 & alma herdr new --workspace w1 x",
    "(cd repo && alma herdr new --workspace w1 x)",
    "{ alma herdr send w1:p1 x; }",
    "if true; then alma herdr new --workspace w1 x; fi",
    "echo $(alma herdr new --workspace w1 x)",
    'echo "id=$(alma herdr new --workspace w1 x)"',
    "echo `alma herdr send w1:p1 x`",
    "FOO=1 BAR='a b' alma herdr new --workspace w1 x",
    "env FOO=1 alma herdr new --workspace w1 x",
    "env -u HOME alma herdr send w1:p1 x",
    "command alma herdr send w1:p1 x",
    "sudo -u me alma herdr new --workspace w1 x",
    "nohup alma herdr new --workspace w1 x &",
    "exec alma herdr send w1:p1 x",
    "time alma herdr new --workspace w1 x",
    "! alma herdr send w1:p1 x",
    "/usr/local/bin/alma herdr new --workspace w1 x",
    "alma herdr new --workspace w1 x 2>&1 >/tmp/log",
    "cat <<EOF | alma herdr send w1:p1 -\nbody mentions nothing\nEOF",
    "cat <<'EOF'\ntext\nEOF\nalma herdr new --workspace w1 x",
    'bash -c "alma herdr new --workspace w1 x"',
    "sh -c 'cd repo && alma herdr send w1:p1 x'",
    "zsh -lc 'alma herdr new --workspace w1 x'",
    "bash -o pipefail -c 'git status; alma herdr send w1:p1 x'",
    "sudo bash -c 'alma herdr new --workspace w1 x'",
    'bash -c "sh -c \'alma herdr send w1:p1 x\'"',
    "eval alma herdr new --workspace w1 x",
    'eval "alma herdr send w1:p1 x"',
  ];
  for (const command of real) {
    assert.equal(blocked(command), true, command);
  }
});

test("preferDelegate ON: -c / eval strings that only mention herdr are not blocked", () => {
  assert.equal(blocked("bash -c 'echo \"alma herdr new\"'"), false);
  assert.equal(blocked(`eval "echo 'alma herdr send w1:p1 x'"`), false);
  assert.equal(blocked("bash script.sh -c 'alma herdr new'"), false); // -c after the script is the script's own arg
});

test("preferDelegate ON: unparseable commands are let through, never blocked", () => {
  const broken = [
    'alma herdr new --workspace w1 "unterminated',
    "alma herdr send w1:p1 'unterminated",
    "echo $(alma herdr new --workspace w1 x",
    "echo `alma herdr send w1:p1 x",
    "(alma herdr new --workspace w1 x",
  ];
  for (const command of broken) {
    assert.equal(simpleCommands(command), null, command);
    assert.equal(blocked(command), false, command);
  }
  assert.equal(runsHerdrDispatch("bash -c 'alma herdr new \"x'"), false);
});

test("simpleCommands splits like the shell and drops quoting, redirections and heredoc bodies", () => {
  assert.deepEqual(simpleCommands('a "b c" d && e f>g 2>&1 | h <<X\nbody\nX\ni # c'), [
    ["a", "b c", "d"],
    ["e", "f"],
    ["h"],
    ["i"],
  ]);
  assert.deepEqual(simpleCommands("x $(y z) `w`"), [["y", "z"], ["w"], ["x", "", ""]]);
});
