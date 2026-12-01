// Contract tests against a real kernel and the real `apa` CLI built from this repo (Blockers 4 and 5):
// what the plugin sends must be accepted as is, not just look right to a mock.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { apaHttp, runApa } from "../lib/apa.mjs";
import { createCapturer } from "../lib/capture.mjs";
import { createReceiptCapturer } from "../lib/receipt.mjs";
import { cleanEnv, startKernel } from "./kernel.mjs";

let kernel;
let stateRoot;
let baseEnv;

test.before(async () => {
  kernel = await startKernel();
  stateRoot = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-rk-"));
  baseEnv = cleanEnv({
    APA_BIN: kernel.bin,
    APA_HOME: kernel.home,
    APA_URL: kernel.url,
    APA_TOKEN: kernel.token,
    APA_ALMA_STATE_DIR: path.join(stateRoot, "state"),
  });
});

test.after(async () => {
  await kernel?.stop();
  if (stateRoot) fs.rmSync(stateRoot, { recursive: true, force: true });
});

const quiet = { info() {}, warn() {} };

/** A delegated child item, the only kind of item a dispatch can be recorded on. */
async function delegatedItem(title) {
  const run = async (args) => {
    const res = await runApa(args, { threadId: "th_setup", baseEnv });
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
