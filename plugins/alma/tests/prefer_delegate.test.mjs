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
} from "../lib/prefer_delegate.mjs";
import { createToolbox } from "../lib/tools.mjs";

// Keep binding lookups away from the real ~/.config/alma state.
const ROOT = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-pd-"));
const STATE = { APA_ALMA_STATE_DIR: path.join(ROOT, "state") };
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
