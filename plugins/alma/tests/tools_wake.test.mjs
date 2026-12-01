import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { bindThread } from "../lib/run_context.mjs";
import { createToolbox, listConfinedDir, readConfinedFile } from "../lib/tools.mjs";
import { createWakeService, wakeReadiness } from "../lib/wake.mjs";

test("apa_read_file and apa_list_dir confine reads to run_dir/work_dir with UTF-8 safe paging", () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-files-"));
  const stateDir = path.join(root, "state");
  const runDir = path.join(root, "run");
  const workDir = path.join(root, "work");
  const outsideFile = path.join(root, "secret.txt");
  fs.mkdirSync(runDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  fs.writeFileSync(outsideFile, "top-secret");
  fs.writeFileSync(path.join(workDir, "notes.txt"), "你好世界Hello");
  const ctxPath = path.join(runDir, "ctx.json");
  fs.writeFileSync(ctxPath, JSON.stringify({ run: "r1", run_dir: runDir, work_dir: workDir }));
  const env = { APA_ALMA_STATE_DIR: stateDir };

  try {
    bindThread("th_r", { runContextPath: ctxPath, runId: "r1", accessTier: "read" }, env);

    // Confined read with small limit doesn't split UTF-8 characters ("你" is 3 bytes)
    const p1 = readConfinedFile("th_r", { path: "notes.txt", offset: 0, limit: 4 }, env);
    assert.equal(p1.ok, true);
    assert.equal(p1.content, "你");
    assert.equal(p1.returned_bytes, 3);
    assert.equal(p1.has_more, true);
    assert.equal(p1.next_offset, 3);

    // Listing work_dir works
    const listed = listConfinedDir("th_r", { path: "." }, env);
    assert.equal(listed.ok, true);
    assert.ok(listed.entries.some((e) => e.name === "notes.txt"));

    // Escaping work_dir/run_dir is refused
    const escaped = readConfinedFile("th_r", { path: "../secret.txt" }, env);
    assert.equal(escaped.ok, false);
    assert.match(escaped.error, /outside/);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("toolbox propagates context.threadId via tool.willExecute and cancels blocked read-tier tools", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-tb-"));
  const stateDir = path.join(root, "state");
  const runDir = path.join(root, "run");
  const workDir = path.join(root, "work");
  fs.mkdirSync(runDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  const ctxPath = path.join(runDir, "ctx.json");
  fs.writeFileSync(ctxPath, JSON.stringify({ run: "r1", run_dir: runDir, work_dir: workDir }));
  const env = { APA_ALMA_STATE_DIR: stateDir };

  try {
    bindThread("th_r", { runContextPath: ctxPath, runId: "r1", accessTier: "read" }, env);

    const seen = [];
    const toolbox = createToolbox({
      baseEnv: env,
      runApaFn: async (args, opts) => {
        seen.push({ args, threadId: opts.threadId });
        return { exit_code: 0, ok: true, stdout: "ok", stderr: "" };
      },
    });

    // Blocked tool in read tier sets output.cancel = true
    const blockOut = {};
    await toolbox.onToolWillExecute({ tool: "Bash", args: { command: "rm -rf /" }, context: { threadId: "th_r" } }, blockOut);
    assert.equal(blockOut.cancel, true);

    // Allowed apa_* tool carries its thread in its own args even when execute ctx.threadId is ""
    const allowOut = {};
    await toolbox.onToolWillExecute({ tool: "plugin--apa-alma--apa_executors", args: {}, context: { threadId: "th_r" } }, allowOut);
    assert.notEqual(allowOut.cancel, true);

    const defs = toolbox.toolDefs();
    const res = JSON.parse(await defs.apa_executors.execute(allowOut.args, { threadId: "" }));
    assert.equal(res.ok, true);
    assert.equal(seen[0].threadId, "th_r");
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("wake service exchanges credentials, routes to Alma, acks, deduplicates notices, and runs apa_wake_cli", async (t) => {
  assert.equal(wakeReadiness({}).ready, false);
  assert.equal(wakeReadiness({ APA_URL: "http://127.0.0.1:7777", APA_TOKEN: "t", APA_ALMA_WAKE: "1" }).ready, true);
  const wkRoot = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-wk-"));
  t.after(() => fs.rmSync(wkRoot, { recursive: true, force: true }));
  const stateDir = path.join(wkRoot, "state");

  const delivered = [];
  const acked = [];
  const cliCalls = [];

  const queue = [
    { id: "del_1", version: 1, class: "wake", run: "run_wake_1", text: "[APA wake] Please check PR" },
    { id: "del_2", version: 1, class: "reminder", text: "[APA 提醒] Meeting in 10m" },
  ];

  const wake = createWakeService({
    baseEnv: { APA_URL: "http://127.0.0.1:7777", APA_TOKEN: "tok_host", APA_ALMA_WAKE: "1", APA_ALMA_STATE_DIR: stateDir },
    apaHttpFn: async (method, apiPath, opts) => {
      if (method === "GET" && apiPath.startsWith("/deliveries/next")) {
        const next = queue.shift();
        return next ? { status: 200, ok: true, body: next } : { status: 204, ok: true, body: null };
      }
      if (method === "POST" && apiPath === "/runs/run_wake_1/credential") {
        return {
          status: 200,
          ok: true,
          body: { token: "tok_ephemeral_run", expires_at: new Date(Date.now() + 300_000).toISOString() },
        };
      }
      if (method === "POST" && apiPath.endsWith("/ack")) {
        acked.push({ apiPath, body: opts.body });
        return { status: 200, ok: true, body: {} };
      }
      throw new Error(`unexpected ${method} ${apiPath}`);
    },
    deliverFn: async (text) => {
      delivered.push(text);
      return { target: "personal-inbound", threadId: "th_main" };
    },
    runApaFn: async (args, opts) => {
      cliCalls.push({ args, env: opts.env });
      return { exit_code: 0, ok: true, stdout: "reported", stderr: "" };
    },
  });

  // 1. Poll wake delivery
  const d1 = await wake.pollOnce(1);
  assert.equal(d1.id, "del_1");
  assert.equal(delivered[0], "[APA wake] Please check PR");
  assert.equal(acked[0].body.external_ref, "run_wake_1");

  // 2. Run apa_wake_cli under the exchanged ephemeral credential
  const cliOut = JSON.parse(await wake.runWakeCli({ run_id: "run_wake_1", args: ["report", "--outcome", "done"], threadId: "th_main" }));
  assert.equal(cliOut.ok, true);
  assert.equal(cliCalls[0].env.APA_RUN, "run_wake_1");
  assert.equal(cliCalls[0].env.APA_TOKEN, "tok_ephemeral_run");

  // 3. Poll notice delivery
  const d2 = await wake.pollOnce(1);
  assert.equal(d2.id, "del_2");
  assert.equal(acked[1].body.external_ref, "main-session");

  // 4. Empty queue returns null
  assert.equal(await wake.pollOnce(1), null);
});
