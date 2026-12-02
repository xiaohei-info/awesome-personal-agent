// Credential isolation between Alma threads that share one plugin process (Blocker 1) and
// apa_wake_cli misuse (Blocker 2). `apa` is a stand-in that prints the identity it was started with,
// so these tests see exactly what the real runApa would hand the CLI.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { bindThread } from "../lib/run_context.mjs";
import { createToolbox } from "../lib/tools.mjs";
import { createWakeService } from "../lib/wake.mjs";

function fixture() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-iso-"));
  const bin = path.join(root, "apa");
  fs.writeFileSync(
    bin,
    `#!${process.execPath}
const e = process.env;
process.stdout.write(JSON.stringify({ ctx: e.APA_RUN_CONTEXT || "", run: e.APA_RUN || "", token: e.APA_TOKEN || "", session: e.APA_SESSION || "" }));
`,
    { mode: 0o755 },
  );
  const env = {
    APA_ALMA_STATE_DIR: path.join(root, "state"),
    APA_BIN: bin,
    APA_URL: "http://127.0.0.1:7777",
    APA_TOKEN: "tok_host_standing",
    PATH: process.env.PATH,
  };
  const ctx = {};
  for (const name of ["a", "b"]) {
    const runDir = path.join(root, `run-${name}`);
    fs.mkdirSync(runDir);
    ctx[name] = path.join(runDir, "run-context.json");
    fs.writeFileSync(ctx[name], JSON.stringify({ run: `run_${name}`, run_dir: runDir, work_dir: runDir }));
    bindThread(`th_${name}`, { runContextPath: ctx[name], runId: `run_${name}`, accessTier: "read" }, env);
  }
  return { root, env, ctx, cleanup: () => fs.rmSync(root, { recursive: true, force: true }) };
}

async function willExecute(toolbox, tool, threadId, args = {}) {
  const out = {};
  await toolbox.onToolWillExecute({ tool, args, context: { threadId } }, out);
  return out;
}

// What Alma hands execute: the args a hook replaced, else the model's own.
const execArgs = (out, args = {}) => out.args ?? args;

test("overlapping apa_* calls from two bound threads each run under their own run context", async () => {
  const fx = fixture();
  try {
    const toolbox = createToolbox({ baseEnv: fx.env });
    const { apa_executors: tool } = toolbox.toolDefs();
    const name = "plugin--apa-alma--apa_executors";

    // Both calls pass tool.willExecute before either executes; they then run in reverse order,
    // and the first call's tool.didExecute lands before the second one executes.
    const outA = await willExecute(toolbox, name, "th_a");
    const outB = await willExecute(toolbox, name, "th_b");
    const resB = JSON.parse(JSON.parse(await tool.execute(execArgs(outB), { threadId: "" })).stdout);
    toolbox.forgetCall(execArgs(outB));
    const resA = JSON.parse(JSON.parse(await tool.execute(execArgs(outA), { threadId: "" })).stdout);

    assert.deepEqual(resB, { ctx: fx.ctx.b, run: "run_b", token: "", session: "th_b" });
    assert.deepEqual(resA, { ctx: fx.ctx.a, run: "run_a", token: "", session: "th_a" });

    // Same again with a didExecute between the two executes (the old queue dropped the second thread here)
    const outA2 = await willExecute(toolbox, name, "th_a");
    const outB2 = await willExecute(toolbox, name, "th_b");
    JSON.parse(await tool.execute(execArgs(outA2), { threadId: "" }));
    toolbox.forgetCall(execArgs(outA2));
    const resB2 = JSON.parse(JSON.parse(await tool.execute(execArgs(outB2), { threadId: "" })).stdout);
    assert.deepEqual(resB2, { ctx: fx.ctx.b, run: "run_b", token: "", session: "th_b" });
  } finally {
    fx.cleanup();
  }
});

test("an apa_* call whose thread is unknown is refused and never gets the host token", async () => {
  const fx = fixture();
  try {
    const toolbox = createToolbox({ baseEnv: fx.env });
    const { apa_executors: tool, apa_read_file: readFile } = toolbox.toolDefs();

    for (const args of [{}, { __apa_call: "forged-key" }]) {
      const res = JSON.parse(await tool.execute(args, { threadId: "" }));
      assert.equal(res.ok, false);
      assert.doesNotMatch(res.stdout, /tok_host_standing/);
      assert.match(res.stderr, /refusing/);
      assert.equal(JSON.parse(await readFile.execute({ ...args, path: "run-context.json" }, { threadId: "" })).ok, false);
    }

    // A key the model wrote itself is dropped by tool.willExecute; a key is used once
    const out = await willExecute(toolbox, "plugin--apa-alma--apa_executors", "th_a", { __apa_call: "forged-key" });
    assert.notEqual(out.args.__apa_call, "forged-key");
    JSON.parse(await tool.execute(out.args, { threadId: "" }));
    assert.equal(JSON.parse(await tool.execute(out.args, { threadId: "" })).ok, false);
  } finally {
    fx.cleanup();
  }
});

test("apa_wake_cli serves only a claimed run, from the thread it woke, never from a bound run", async () => {
  const fx = fixture();
  try {
    const exchanged = [];
    const wake = createWakeService({
      baseEnv: fx.env,
      config: { wakeMode: "inbound" },
      logger: { info() {}, warn() {} },
      apaHttpFn: async (method, apiPath) => {
        if (apiPath.startsWith("/deliveries/next")) {
          return { status: 200, ok: true, body: { id: "del_1", version: 1, class: "wake", run: "run_w", text: "[APA wake] go" } };
        }
        if (apiPath.endsWith("/credential")) {
          exchanged.push(apiPath);
          return { status: 200, ok: true, body: { token: "tok_run_w", expires_at: new Date(Date.now() + 300_000).toISOString() } };
        }
        return { status: 200, ok: true, body: {} };
      },
      deliverFn: async () => ({ target: "personal-inbound", threadId: "th_main" }),
    });
    const toolbox = createToolbox({ baseEnv: fx.env, wake });
    const { apa_wake_cli: tool } = toolbox.toolDefs();
    const call = async (threadId, runId) => {
      const out = await willExecute(toolbox, "plugin--apa-alma--apa_wake_cli", threadId, { run_id: runId, args: ["context"] });
      if (out.cancel) return { cancelled: true };
      return JSON.parse(await tool.execute(execArgs(out, { run_id: runId, args: ["context"] }), { threadId: "" }));
    };

    // A run nobody claimed: refused, and no credential is exchanged for it
    assert.equal((await call("th_main", "run_other")).ok, false);
    assert.deepEqual(exchanged, []);

    await wake.pollOnce(1);
    assert.deepEqual(exchanged, ["/runs/run_w/credential"]);

    // Bound background runs cannot reach it at all (cancelled by the tier check, refused by the service)
    assert.equal((await call("th_a", "run_w")).cancelled, true);
    assert.equal(JSON.parse(await wake.runWakeCli({ run_id: "run_w", args: ["context"], threadId: "th_a" })).ok, false);
    // Another ordinary thread, or no thread: refused
    assert.equal((await call("th_other", "run_w")).ok, false);
    assert.equal(JSON.parse(await wake.runWakeCli({ run_id: "run_w", args: ["context"] })).ok, false);

    // The woken thread runs as the wake run, not with the host token
    const res = await call("th_main", "run_w");
    assert.equal(res.ok, true);
    assert.deepEqual(JSON.parse(res.stdout), { ctx: "", run: "run_w", token: "tok_run_w", session: "" });
  } finally {
    fx.cleanup();
  }
});
