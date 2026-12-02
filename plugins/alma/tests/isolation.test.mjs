// What the plugin hands the apa CLI: always `--as <agentName>`, the calling thread as `--session`, and the
// environment as it is (no APA variable added or swapped). `apa` is a stand-in that prints its argv and the
// APA_* variables it was started with.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { apaHttp, keyProblem, runApa } from "../lib/apa.mjs";
import { bindThread } from "../lib/headless.mjs";
import { createToolbox } from "../lib/tools.mjs";

function fixture() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-iso-"));
  const bin = path.join(root, "apa");
  fs.writeFileSync(
    bin,
    `#!${process.execPath}
const apa = Object.keys(process.env).filter((k) => k.startsWith("APA_")).sort();
process.stdout.write(JSON.stringify({ argv: process.argv.slice(2), apa }));
`,
    { mode: 0o755 },
  );
  const env = { ALMA_CONFIG_DIR: path.join(root, "alma"), APA_HOME: path.join(root, "apa-home"), PATH: process.env.PATH };
  for (const name of ["a", "b"]) {
    const runDir = path.join(root, `run-${name}`);
    fs.mkdirSync(runDir);
    fs.writeFileSync(path.join(runDir, "note.txt"), `run ${name}`);
    bindThread(`th_${name}`, { runId: `run_${name}`, runDir, workDir: runDir, accessTier: "read" }, env);
  }
  const config = { apaBin: bin };
  return { root, env, config, cleanup: () => fs.rmSync(root, { recursive: true, force: true }) };
}

async function willExecute(toolbox, tool, threadId, args = {}) {
  const out = {};
  await toolbox.onToolWillExecute({ tool, args, context: { threadId } }, out);
  return out;
}

const execArgs = (out, args = {}) => out.args ?? args;
const stdoutOf = (res) => JSON.parse(JSON.parse(res).stdout);

test("overlapping apa_* calls from two threads each carry their own session and Alma's key name", async () => {
  const fx = fixture();
  try {
    const toolbox = createToolbox({ baseEnv: fx.env, config: fx.config });
    const { apa_executors: tool } = toolbox.toolDefs();
    const name = "plugin--apa-alma--apa_executors";

    // Both calls pass tool.willExecute before either executes; they then run in reverse order,
    // and the second call's tool.didExecute lands before the first one executes.
    const outA = await willExecute(toolbox, name, "th_a");
    const outB = await willExecute(toolbox, name, "th_b");
    const resB = stdoutOf(await tool.execute(execArgs(outB), { threadId: "" }));
    toolbox.forgetCall(execArgs(outB));
    const resA = stdoutOf(await tool.execute(execArgs(outA), { threadId: "" }));

    assert.deepEqual(resB, { argv: ["--as", "alma", "--session", "th_b", "executors"], apa: ["APA_HOME"] });
    assert.deepEqual(resA, { argv: ["--as", "alma", "--session", "th_a", "executors"], apa: ["APA_HOME"] });
  } finally {
    fx.cleanup();
  }
});

test("a call whose thread is unknown runs without a session; forged and reused call keys name no thread", async () => {
  const fx = fixture();
  try {
    const toolbox = createToolbox({ baseEnv: fx.env, config: { ...fx.config, agentName: "alma-work" } });
    const { apa_executors: tool, apa_read_file: readFile } = toolbox.toolDefs();

    for (const args of [{}, { __apa_call: "forged-key" }]) {
      assert.deepEqual(stdoutOf(await tool.execute(args, { threadId: "" })).argv, ["--as", "alma-work", "executors"]);
      // The read-only file tools serve headless runs only
      assert.equal(JSON.parse(await readFile.execute({ ...args, path: "note.txt" }, { threadId: "" })).ok, false);
    }

    const out = await willExecute(toolbox, "plugin--apa-alma--apa_executors", "th_a", { __apa_call: "forged-key" });
    assert.notEqual(out.args.__apa_call, "forged-key");
    assert.deepEqual(stdoutOf(await tool.execute(out.args, { threadId: "" })).argv.slice(0, 4), ["--as", "alma-work", "--session", "th_a"]);
    assert.deepEqual(stdoutOf(await tool.execute(out.args, { threadId: "" })).argv, ["--as", "alma-work", "executors"]);

    // A headless run reads inside its own directories
    const readOut = await willExecute(toolbox, "plugin--apa-alma--apa_read_file", "th_b", { path: "note.txt" });
    assert.equal(JSON.parse(await readFile.execute(readOut.args, { threadId: "" })).content, "run b");
  } finally {
    fx.cleanup();
  }
});

test("the environment reaches the CLI unchanged: no APA variable is added, dropped or swapped", async () => {
  const fx = fixture();
  try {
    const res = await runApa(["executors"], { threadId: "th_x", config: fx.config, baseEnv: { ...fx.env, APA_AGENT: "alma", APA_OTHER: "x" } });
    assert.deepEqual(JSON.parse(res.stdout), { argv: ["--as", "alma", "--session", "th_x", "executors"], apa: ["APA_AGENT", "APA_HOME", "APA_OTHER"] });
  } finally {
    fx.cleanup();
  }
});

test("HTTP calls use <APA_HOME>/keys/<agentName>.json and say how to fix a missing key", async () => {
  const fx = fixture();
  try {
    assert.match(keyProblem(fx.config, fx.env), /apa login --as alma/);
    await assert.rejects(apaHttp("GET", "/deliveries/next", { config: fx.config, env: fx.env }), /apa login --as alma/);

    const seen = [];
    const realFetch = globalThis.fetch;
    globalThis.fetch = async (url, init) => {
      seen.push({ url, auth: init.headers.Authorization });
      return new Response("{}", { status: 200 });
    };
    try {
      fs.mkdirSync(path.join(fx.env.APA_HOME, "keys"), { recursive: true });
      fs.writeFileSync(path.join(fx.env.APA_HOME, "keys", "alma.json"), JSON.stringify({ url: "http://127.0.0.1:9/", token: "tok_alma" }));
      assert.equal(keyProblem(fx.config, fx.env), "");
      assert.equal((await apaHttp("GET", "/deliveries/next", { config: fx.config, env: fx.env })).ok, true);
      assert.deepEqual(seen, [{ url: "http://127.0.0.1:9/v1/deliveries/next", auth: "Bearer tok_alma" }]);
    } finally {
      globalThis.fetch = realFetch;
    }
  } finally {
    fx.cleanup();
  }
});
