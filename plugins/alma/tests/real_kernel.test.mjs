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
import { executor, resumeHint } from "../lib/dispatch.mjs";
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

/** A delegated child item, the only kind of item a dispatch can be recorded on; assigned to one of Alma's ways of delegating. */
async function delegatedItem(title, mech = "alma_task", params = { agent: "general" }) {
  const run = async (args) => {
    const res = await runApa(args, { threadId: "th_setup", config, baseEnv });
    assert.equal(res.ok, true, `apa ${args.join(" ")}: ${res.stdout} ${res.stderr}`);
    return JSON.parse(res.stdout);
  };
  const { id: parent } = await run(["propose", "--kind", "task", "--title", `${title} parent`]);
  await kernel.owner("POST", `/items/${parent}/accept`, {});
  const { id: assignee, enrollment } = executor(mech, params);
  const { id } = await run(["delegate", "--parent", parent, "--assignee", assignee, "--executor", JSON.stringify(enrollment), "--title", title]);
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

test("external CLI dispatches are recorded, Task sub-agents are not, and a sub-agent records its own work", { timeout: 120_000 }, async () => {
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

  // A herdr dispatch naming its delegated item is recorded on it
  const herdrItem = await delegatedItem("herdr task", "herdr");
  await receipts.onToolDidExecute({
    tool: "Bash",
    args: { command: `alma herdr new --cwd ~/repo 'fix it for ${herdrItem}'` },
    result: { stdout: "Herdr chat started: w1:p2" },
    context: { threadId: "th_main" },
  });
  assert.deepEqual(calls.map((c) => c.args.slice(0, 3)), [["dispatch", "add", herdrItem]]);
  ok();

  // A Task naming an item, synchronous or in the background, reaches neither the CLI nor the kernel
  const taskItem = await delegatedItem("task sub-agent");
  await receipts.onToolDidExecute({
    tool: "Task",
    args: { description: "Fix it", prompt: `Work on ${taskItem}`, subagent_type: "general" },
    result: { taskId: "task_sync", status: "completed", result: "Fixed and pushed, commit abc1234f" },
    context: { threadId: "th_main" },
  });
  // a background Task finishing later (its own task id) only rolls up usage: nothing reaches the kernel either
  receipts.onSubagentDidComplete({ taskId: "task_bg", threadId: "th_main", success: false, response: { content: "Blocked on access" } });
  assert.equal(calls.length, 1);

  // The sub-agent keeps APA itself with the plugin's tools: dispatch record, then its report on the item
  const defs = createToolbox({ baseEnv, config }).toolDefs();
  const tool = async (name, args) => JSON.parse(await defs[name].execute(args, { threadId: "th_main" }));
  const handle = executor("alma_task", { agent: "general" }).enrollment.handle;
  const disp = await tool("apa_dispatch", { item: taskItem, session: "task_sync", handle });
  assert.equal(disp.ok, true, `${disp.exit_code} ${disp.stdout} ${disp.stderr}`);
  const rep = await tool("apa_report", { id: taskItem, outcome: "done", summary: "Fixed and pushed", commit: "abc1234f" });
  assert.equal(rep.ok, true, `${rep.exit_code} ${rep.stdout} ${rep.stderr}`);

  // A herdr session naming an item that is not delegated: one add, which the kernel records unattached with that item as
  // about (not refused), then attached as a new child of that item
  const run = async (args) => JSON.parse((await runApa(args, { threadId: "th_setup", config, baseEnv })).stdout);
  const { id: plain } = await run(["propose", "--kind", "task", "--title", "plain parent"]);
  await kernel.owner("POST", `/items/${plain}/accept`, {});
  const before = calls.length;
  await receipts.onToolDidExecute({
    tool: "Bash",
    args: { command: `alma herdr new --cwd ~/repo 'work on ${plain}'` },
    result: { stdout: "Herdr chat started: hc:t24" },
    context: { threadId: "th_main" },
  });
  const tail = calls.slice(before);
  assert.deepEqual(tail.map((c) => [c.args[1], c.ok]), [["add", true], ["attach", true]], JSON.stringify(tail.map((c) => c.stderr)));
  assert.equal(JSON.parse(tail[0].stdout).about, plain, tail[0].stdout);
  const child = JSON.parse(tail[1].stdout);
  assert.ok(child.id?.startsWith("itm_") && child.id !== plain && child.parent === plain, tail[1].stdout);
  const sessionsOn = async (item) => (await kernel.owner("GET", `/dispatches?item=${item}`)).dispatches.map((d) => [d.session, d.harness]);
  assert.deepEqual(await sessionsOn(child.id), [["hc:t24", "alma"]]);

  // A follow-up sent to that session mentioning the parent: continued on the child item by its session, not refused,
  // and no second child item
  await receipts.onToolDidExecute({
    tool: "Bash",
    args: { command: `alma herdr send --pane hc:t24 'follow up on ${plain}'` },
    result: { stdout: "" },
    context: { threadId: "th_main" },
  });
  const sent = calls.slice(before + 2);
  assert.deepEqual(sent.map((c) => [c.args[1], c.ok]), [["add", true]], JSON.stringify(sent.map((c) => c.stderr)));
  assert.equal(JSON.parse(sent[0].stdout).item, child.id, sent[0].stdout);
  assert.deepEqual(await sessionsOn(child.id), [["hc:t24", "alma"]]);
  calls.splice(before);

  // A dispatch not yet on any item: --assignee with an --executor enrollment
  await receipts.onToolDidExecute({
    tool: "Bash",
    args: { command: "alma herdr new --cwd ~/repo 'tidy up'" },
    result: { stdout: "Herdr chat started: w1:p3" },
    context: { threadId: "th_main" },
  });
  assert.equal(calls.length, 2);
  assert.equal(JSON.parse(calls[1].stdout).harness, "alma");
  ok();
});

test("remote paseo commands replayed as resumeHint gives them land on the delegated item, nothing stray", { timeout: 120_000 }, async () => {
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
  const bash = (command, stdout = "") => receipts.onToolDidExecute({ tool: "Bash", args: { command }, result: { stdout }, context: { threadId: "th_remote" } });
  const remote = executor("paseo", { host: "box1", profile: "reviewer" });
  const child = await delegatedItem("remote review", "paseo", { host: "box1", profile: "reviewer" });
  const hint = resumeHint({
    harness: "alma",
    item: child,
    resumable: true,
    handle: { mech: "paseo", host: "box1", target: "box1", agent_id: "agt_rem2" },
    executor: remote.enrollment,
  });
  const all = async () => (await kernel.owner("GET", "/dispatches")).dispatches;
  const seen = new Set((await all()).map((d) => d.id));

  // a new session: recorded on the child item under the executor it was delegated to; nothing to attach
  await bash(hint.or_new, "AGENT ID: agt_rem2");
  assert.deepEqual(calls.map((c) => [c.args[1], c.ok]), [["add", true]], JSON.stringify(calls.map((c) => c.stderr)));
  assert.equal(JSON.parse(calls[0].stdout).item, child, calls[0].stdout);
  // a send to it: continued on the child item by the agent id, not by the host
  await bash(hint.resume);
  assert.deepEqual(calls.map((c) => [c.args[1], c.ok]), [["add", true], ["add", true]], JSON.stringify(calls.map((c) => c.stderr)));
  assert.equal(JSON.parse(calls[1].stdout).item, child, calls[1].stdout);

  // every new record is on the child item with its executor: no grandchild item, no unattached dispatch, no session "box1"
  const added = (await all()).filter((d) => !seen.has(d.id));
  assert.ok(added.length > 0);
  assert.deepEqual(added.map((d) => [d.item, d.executor, d.session]), added.map(() => [child, remote.id, "agt_rem2"]));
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
