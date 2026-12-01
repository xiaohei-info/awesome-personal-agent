import assert from "node:assert/strict";
import test from "node:test";
import { createInjector } from "../lib/inject.mjs";
import {
  DELEGATE_GUIDANCE,
  HERDR_BLOCK_REASON,
  checkHerdrInterception,
  isPreferDelegateEnabled,
  rewriteSystemPromptForDelegate,
} from "../lib/prefer_delegate.mjs";
import { createToolbox } from "../lib/tools.mjs";

const SAMPLE_BUILTIN_HERDR_PROMPT = [
  "You are Alma.",
  "- Coding work always goes to herdr. You never do it yourself, not here and not in a dispatched run.",
  "- To hand it off: Alma is a herdr client, and the user's coding agents run in herdr workspaces. Load the `herdr` skill.",
  "- Drive herdr only with `alma herdr` (opening a workspace, listing chats, sending work), from any conversation.",
  "- Every task you hand off is yours until it is over. A chat you put work in some other way (raw `herdr`) is still yours.",
  "Be concise.",
].join("\n");

test("preferDelegate defaults to OFF: preserves built-in herdr rules and never intercepts alma herdr or herdr skill", async () => {
  assert.equal(isPreferDelegateEnabled({}), false);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "0" }), false);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "false" }), false);

  // 1. chat.system.transform leaves built-in herdr rules untouched
  const injector = createInjector({
    baseEnv: {},
    runApaFn: async () => ({ ok: true, stdout: "[APA GUIDE]" }),
  });
  const sysOut = {};
  await injector.onSystemTransform({ threadId: "th_default", systemPrompt: SAMPLE_BUILTIN_HERDR_PROMPT }, sysOut);
  assert.ok(sysOut.systemPrompt.includes("Coding work always goes to herdr."));
  assert.ok(!sysOut.systemPrompt.includes("APA_ALMA_PREFER_DELEGATE"));
  assert.ok(sysOut.systemPrompt.includes("[APA GUIDE]"));

  // 2. tool.willExecute does not intercept alma herdr new / send or Skill(herdr)
  const toolbox = createToolbox({ baseEnv: {} });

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

test("preferDelegate ON (env or config): replaces built-in herdr rules in chat.system.transform", async () => {
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "1" }), true);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "true" }), true);
  assert.equal(isPreferDelegateEnabled({}, { preferDelegate: true }), true);
  assert.equal(isPreferDelegateEnabled({ APA_ALMA_PREFER_DELEGATE: "1" }, { preferDelegate: false }), false);

  const injector = createInjector({
    baseEnv: { APA_ALMA_PREFER_DELEGATE: "1" },
    runApaFn: async () => ({ ok: true, stdout: "[APA GUIDE]" }),
  });

  const sysOut = {};
  await injector.onSystemTransform({ threadId: "th_on", systemPrompt: SAMPLE_BUILTIN_HERDR_PROMPT }, sysOut);
  assert.ok(!sysOut.systemPrompt.includes("Coding work always goes to herdr."));
  assert.ok(!sysOut.systemPrompt.includes("Alma is a herdr client"));
  assert.ok(sysOut.systemPrompt.includes("apa delegate --start"));
  assert.ok(sysOut.systemPrompt.includes("--parent"));
  assert.ok(sysOut.systemPrompt.includes("--assignee"));
  assert.ok(sysOut.systemPrompt.includes("You are Alma."));
  assert.ok(sysOut.systemPrompt.includes("Be concise."));
  assert.ok(sysOut.systemPrompt.includes("[APA GUIDE]"));

  // Also appends guidance cleanly when built-in herdr lines are absent
  const customRewritten = rewriteSystemPromptForDelegate("Custom prompt without herdr");
  assert.ok(customRewritten.startsWith("Custom prompt without herdr"));
  assert.ok(customRewritten.includes(DELEGATE_GUIDANCE));

  // Fallback in chat.message.willSend injects DELEGATE_GUIDANCE once if chat.system.transform didn't run
  const msgOut = {};
  await injector.onMessageWillSend({ threadId: "th_no_sys", content: "Fix the bug" }, msgOut);
  assert.ok(msgOut.content.includes("apa delegate --start"));
  assert.ok(msgOut.content.includes("Fix the bug"));
});

test("preferDelegate ON: tool.willExecute intercepts alma herdr new/send and herdr skill without mutating args", async () => {
  const env = { APA_ALMA_PREFER_DELEGATE: "1" };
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
