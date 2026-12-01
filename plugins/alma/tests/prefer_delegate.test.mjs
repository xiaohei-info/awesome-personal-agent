import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { createInjector } from "../lib/inject.mjs";
import { DELEGATE_GUIDANCE, isPreferDelegateEnabled } from "../lib/prefer_delegate.mjs";
import { createToolbox } from "../lib/tools.mjs";

// Keep binding lookups away from the real ~/.config/alma state.
const ROOT = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-pd-"));
const STATE = { APA_ALMA_STATE_DIR: path.join(ROOT, "state"), ALMA_CONFIG_DIR: path.join(ROOT, "alma") };
test.after(() => fs.rmSync(ROOT, { recursive: true, force: true }));

test("preferDelegate defaults to OFF: no guidance is added", async () => {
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

test("the switch never intercepts a tool call, and the guidance has no prohibition", async () => {
  assert.doesNotMatch(DELEGATE_GUIDANCE, /do not|never|must not/i);
  const toolbox = createToolbox({ baseEnv: { ...STATE, APA_ALMA_PREFER_DELEGATE: "1" }, config: { preferDelegate: true } });
  for (const [tool, args] of [
    ["Bash", { command: 'alma herdr new --workspace w1 "fix bug"' }],
    ["Bash", { command: 'alma herdr send w1:p1 "continue"' }],
    ["Skill", { skill: "herdr" }],
  ]) {
    const out = {};
    await toolbox.onToolWillExecute({ tool, args, context: { threadId: "th_on" } }, out);
    assert.deepEqual(out, {}, tool);
  }
});
