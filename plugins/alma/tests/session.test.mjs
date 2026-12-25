import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { createInjector, INSTRUCTION_VERSION, latestCompaction } from "../lib/inject.mjs";
import { TERMINAL_GUIDANCE } from "../lib/standing.mjs";

function sandbox(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-session-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const env = { ALMA_CONFIG_DIR: path.join(root, "alma") };
  const archive = (thread, name) => {
    const dir = path.join(env.ALMA_CONFIG_DIR, "compaction-archive", thread);
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(path.join(dir, name), "x");
  };
  return { root, env, archive };
}

/** One plugin process: returns a `send` that reports the injected text and the apa calls of that turn. */
function processOf(env, { config = null, standing = null, instructionVersion, context = () => ({ ok: true, exit_code: 0, stdout: "[APA CTX]" }) } = {}) {
  const calls = [];
  const injector = createInjector({
    baseEnv: env,
    config,
    standing,
    instructionVersion,
    logger: { warn() {} },
    runApaFn: async (args) => {
      calls.push(args);
      if (args[0] === "guide") return { ok: true, exit_code: 0, stdout: "[APA GUIDE]" };
      return args[0] === "context" ? context() : { ok: true, exit_code: 0, stdout: "agents check output" };
    },
  });
  const send = async (threadId = "th_1") => {
    calls.length = 0;
    const out = {};
    await injector.onMessageWillSend({ threadId, content: "hi" }, out);
    const ctx = calls.find((a) => a[0] === "context");
    const value = (flag) => (ctx.includes(flag) ? ctx[ctx.indexOf(flag) + 1] : undefined);
    return {
      text: out.content || "hi",
      key: value("--session"),
      instruction: value("--instruction"),
      inFlight: ctx.includes("--in-flight"),
      check: calls.some((a) => a.join(" ") === "agents check"),
      guide: calls.some((a) => a[0] === "guide"),
    };
  };
  return { send, injector };
}

test("a restart pulls the full workbench on a new cursor and does not repeat the standing instructions", async (t) => {
  const { env } = sandbox(t);
  const a = processOf(env);
  const first = await a.send();
  assert.equal(first.text, `[APA GUIDE]\n\n${TERMINAL_GUIDANCE}\n\n[APA CTX]\n\nhi`);
  assert.match(first.key, /^th_1~\d+$/);
  assert.deepEqual([first.instruction, first.inFlight, first.check], [String(INSTRUCTION_VERSION), true, true]);
  assert.ok(!first.text.includes("agents check output"));

  const second = await a.send();
  assert.deepEqual([second.key, second.instruction, second.inFlight, second.check, second.guide], [first.key, undefined, false, false, false]);

  await new Promise((r) => setTimeout(r, 5));
  const restarted = await processOf(env).send();
  assert.notEqual(restarted.key, first.key);
  assert.deepEqual([restarted.instruction, restarted.inFlight, restarted.check], [String(INSTRUCTION_VERSION), true, true]);
  assert.equal(restarted.text, "[APA CTX]\n\nhi", "standing instructions were recorded on disk");

  // A deleted thread forgets its record
  a.injector.clearThread("th_1");
  assert.equal((await processOf(env).send()).guide, true);
});

test("the instruction version can be overridden, and a failed fresh pull is retried as fresh", async (t) => {
  const { env } = sandbox(t);
  let up = false;
  const p = processOf(env, { instructionVersion: 3, context: () => (up ? { ok: true, exit_code: 0, stdout: "" } : { ok: false, exit_code: 7, stdout: "" }) });
  assert.equal((await p.send()).instruction, "3");
  up = true;
  const retried = await p.send();
  assert.deepEqual([retried.instruction, retried.inFlight], ["3", true]);
  assert.equal((await p.send()).instruction, undefined);
});

test("with the instructions in the system prompt no message carries them", async (t) => {
  const { env } = sandbox(t);
  const config = { preferDelegate: true };
  const p = processOf(env, { config, standing: { sync: async () => true } });
  const r = await p.send();
  assert.equal(r.text, "[APA CTX]\n\nhi");
  assert.equal(r.guide, false);
});

test("a new compaction archive brings the full workbench back once", async (t) => {
  const { env, archive } = sandbox(t);
  const p = processOf(env);
  const first = await p.send();
  assert.equal((await p.send()).key, first.key);

  archive("th_1", "0001-2026-01-01T00-00-00-000Z.md");
  const after = await p.send();
  assert.notEqual(after.key, first.key);
  assert.deepEqual([after.instruction, after.inFlight, after.check, after.guide], [String(INSTRUCTION_VERSION), false, true, true]);
  assert.equal((await p.send()).key, after.key);

  archive("th_1", "0002-2026-01-02T00-00-00-000Z.md");
  assert.notEqual((await p.send()).key, after.key);

  // another thread's archive, an id Alma sanitizes, and the setting switched off
  archive("a_b", "0007-x.md");
  assert.equal(latestCompaction("a:b", env), 7);
  const off = processOf(env, { config: { reinjectAfterCompaction: false } });
  const k = await off.send("th_off");
  archive("th_off", "0001-x.md");
  assert.equal((await off.send("th_off")).key, k.key);
});

test("a missing or changed archive directory is silently ignored", async (t) => {
  const { env, archive } = sandbox(t);
  const p = processOf(env);
  const first = await p.send(); // no directory at all
  assert.equal(first.text.endsWith("hi"), true);
  fs.mkdirSync(env.ALMA_CONFIG_DIR, { recursive: true });
  fs.writeFileSync(path.join(env.ALMA_CONFIG_DIR, "compaction-archive"), "now a file");
  assert.equal(latestCompaction("th_1", env), 0);
  assert.equal((await p.send()).key, first.key);
  fs.rmSync(path.join(env.ALMA_CONFIG_DIR, "compaction-archive"));
  archive("th_1", "renamed-layout.json");
  assert.equal((await p.send()).key, first.key);
});

test("a missing key or CLI is said once per thread", async (t) => {
  const { env } = sandbox(t);
  const p = processOf(env, { context: () => ({ ok: false, exit_code: 3, stdout: "", stderr: "unauthenticated" }) });
  const first = await p.send();
  assert.match(first.text, /^\[APA plugin\] APA is not connected.*key is missing.*apa login --as alma/);
  assert.equal(first.guide, false);
  assert.equal((await p.send()).text, "hi");
  const noCli = processOf(env, { context: () => ({ ok: false, exit_code: -1, stdout: "", stderr: "cannot run apa: spawn apa ENOENT" }) });
  assert.match((await noCli.send("th_2")).text, /apa CLI cannot be run/);
});
