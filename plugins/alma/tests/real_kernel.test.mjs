// Contract tests against a real kernel and the real `apa` CLI built from this repo (Blockers 4 and 5):
// what the plugin sends must be accepted as is, not just look right to a mock.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { apaHttp, runApa } from "../lib/apa.mjs";
import { createCapturer } from "../lib/capture.mjs";
import { createInjector, setupProblem } from "../lib/inject.mjs";
import { createStanding, userMdPath } from "../lib/standing.mjs";
import { CLI_TOOLS } from "../lib/tool_defs.mjs";
import { createToolbox } from "../lib/tools.mjs";
import { createReceiptCapturer } from "../lib/receipt.mjs";
import { cleanEnv, startKernel } from "./kernel.mjs";

let kernel;
let stateRoot;
let baseEnv;
let config;

test.before(async () => {
  kernel = await startKernel();
  stateRoot = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-rk-"));
  baseEnv = cleanEnv({ APA_HOME: kernel.home, ALMA_CONFIG_DIR: path.join(stateRoot, "alma") });
  config = { apaBin: kernel.bin };
  // Step 1 of the README: save Alma's key under its name.
  execFileSync(kernel.bin, ["login", "--as", "alma", "--url", kernel.url, "--token", "-"], { env: baseEnv, input: kernel.token, stdio: "pipe" });
});

test.after(async () => {
  await kernel?.stop();
  if (stateRoot) fs.rmSync(stateRoot, { recursive: true, force: true });
});

const quiet = { info() {}, warn() {} };

/** A delegated child item, the only kind of item a dispatch can be recorded on. */
async function delegatedItem(title) {
  const run = async (args) => {
    const res = await runApa(args, { threadId: "th_setup", config, baseEnv });
    assert.equal(res.ok, true, `apa ${args.join(" ")}: ${res.stdout} ${res.stderr}`);
    return JSON.parse(res.stdout);
  };
  const { id: parent } = await run(["propose", "--kind", "task", "--title", `${title} parent`]);
  await kernel.owner("POST", `/items/${parent}/accept`, {});
  const executor = JSON.stringify({ kind: "native-subagent", host: "contract", label: "contract subagent" });
  const { id } = await run(["delegate", "--parent", parent, "--assignee", "alma.task.general.contract", "--executor", executor, "--title", title]);
  return id;
}

test("a captured human turn is accepted by the kernel's /v1/capture", async () => {
  const responses = [];
  const capturer = createCapturer({
    baseEnv,
    config,
    logger: quiet,
    apaHttpFn: async (...args) => {
      const res = await apaHttp(...args);
      responses.push(res);
      return res;
    },
  });
  capturer.noteUserMessage({ threadId: "th_chat", content: "Remember to renew the passport before March" });
  await capturer.onMessageDidReceive({ threadId: "th_chat", response: { content: "Noted, I will keep track." } });

  assert.equal(responses.length, 1);
  assert.equal(responses[0].status, 200, responses[0].raw);
  assert.equal(responses[0].body.captured, true, responses[0].raw);
});

test("receipt dispatch records and reports pass the real CLI and kernel", { timeout: 120_000 }, async () => {
  const calls = [];
  const receipts = createReceiptCapturer({
    baseEnv,
    config,
    logger: quiet,
    runApaFn: async (args, opts) => {
      const res = await runApa(args, opts);
      calls.push({ args, ...res });
      return res;
    },
  });
  const ok = () => {
    for (const c of calls) assert.equal(c.ok, true, `apa ${c.args.join(" ")} -> ${c.exit_code}: ${c.stdout} ${c.stderr}`);
  };

  // A Task that ran to the end in the call: dispatch on the item named in the prompt, then its report by session
  const syncItem = await delegatedItem("sync task");
  await receipts.onToolDidExecute({
    tool: "Task",
    args: { description: "Fix it", prompt: `Work on ${syncItem}`, subagent_type: "general" },
    result: { taskId: "task_sync", status: "completed", result: "Fixed and pushed, commit abc1234f" },
    context: { threadId: "th_main" },
  });
  assert.deepEqual(calls.map((c) => c.args[0] + (c.args[0] === "dispatch" ? ` ${c.args[2]}` : "")), [`dispatch ${syncItem}`, "report"]);
  ok();

  // A background Task: dispatch at launch, report (failure -> blocked) when the subagent completes
  const bgItem = await delegatedItem("background task");
  await receipts.onToolDidExecute({
    tool: "Task",
    args: { description: "Look", prompt: `Investigate ${bgItem}`, subagent_type: "general", run_in_background: true },
    result: { taskId: "task_bg", status: "running" },
    context: { threadId: "th_main" },
  });
  await receipts.onSubagentDidComplete({ taskId: "task_bg", threadId: "th_main", success: false, response: { content: "Blocked on access" } });
  assert.equal(calls.length, 4);
  assert.equal(calls[3].args[calls[3].args.indexOf("--outcome") + 1], "blocked");
  ok();

  // A dispatch not yet on any item: --assignee with an --executor enrollment
  await receipts.onToolDidExecute({
    tool: "Bash",
    args: { command: "alma herdr new --cwd ~/repo 'tidy up'" },
    result: { stdout: "Herdr chat started: w1:p3" },
    context: { threadId: "th_main" },
  });
  assert.equal(calls.length, 5);
  assert.equal(JSON.parse(calls[4].stdout).harness, "alma");
  ok();
});

test("every CLI-backed tool builds a command the real CLI parses", { timeout: 120_000 }, async () => {
  const defs = createToolbox({ baseEnv, config }).toolDefs();
  const run = async (name, args) => JSON.parse(await defs[name].execute(args, { threadId: "th_tools" }));
  for (const [name, args] of [
    ["apa_item_list", { phase: "open", limit: "5" }],
    ["apa_project_list", {}],
    ["apa_material_list", {}],
    ["apa_reminder_list", {}],
    ["apa_search", { query: "passport", include_dropped: true }],
    ["apa_executors", {}],
  ]) {
    const res = await run(name, args);
    assert.equal(res.ok, true, `${name}: ${res.exit_code} ${res.stderr}`);
  }
  // Unknown ids or a closed group are the kernel's verdict; exit 2 would mean a malformed command line.
  for (const [name, [, props, required]] of Object.entries(CLI_TOOLS)) {
    const values = { to: name === "apa_item_transition" ? "done" : "itm_0000", outcome: "progress" };
    const args = Object.fromEntries(required.map((k) => [k, values[k] ?? (props[k].type === "string" ? "itm_0000" : true)]));
    const res = await run(name, args);
    if (!["apa_propose", "apa_ask", "apa_item_update"].includes(name)) assert.notEqual(res.exit_code, 2, `${name}: ${res.stderr}`);
  }
});

test("standing instructions reach USER.md and injection cursors are accepted by the real kernel", { timeout: 120_000 }, async (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-real-md-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const env = { ...baseEnv, ALMA_CONFIG_DIR: root };
  const standing = createStanding({ baseEnv: env, config, logger: quiet, timeoutMs: 20_000 });
  assert.equal(await standing.sync(), true);
  const written = fs.readFileSync(userMdPath(env), "utf8");
  assert.match(written, /^Your card:/m);

  // A key name with no saved key: refused (exit 3), never another key; the block that is there stays.
  const refused = { ...config, agentName: "nobody" };
  assert.equal(await createStanding({ baseEnv: env, config: refused, logger: quiet, timeoutMs: 20_000 }).sync(), true);
  assert.equal(fs.readFileSync(userMdPath(env), "utf8"), written);
  assert.match(setupProblem(await runApa(["executors"], { config: refused, baseEnv: env })), /key is missing/);

  const calls = [];
  const injector = createInjector({
    baseEnv: env,
    config,
    standing,
    logger: quiet,
    timeoutMs: 20_000,
    runApaFn: async (args, opts) => {
      const res = await runApa(args, opts);
      calls.push({ args, ...res });
      return res;
    },
  });
  await injector.onMessageWillSend({ threadId: "th_real", content: "hi" }, {});
  const context = calls.find((c) => c.args[0] === "context");
  assert.equal(context.ok, true, context.stderr);
});
