import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { createCapturer } from "../lib/capture.mjs";
import { createInjector } from "../lib/inject.mjs";
import { createReceiptCapturer } from "../lib/receipt.mjs";
import { bindThread } from "../lib/headless.mjs";
import { executor, resumeHint } from "../lib/dispatch.mjs";

test("injector prepends the standing instructions once per thread and adds --in-flight on the first turn", async () => {
  const calls = [];
  const fakeRunApa = async (args, opts) => {
    calls.push({ args, threadId: opts.threadId });
    if (args[0] === "guide") return { ok: true, stdout: "[APA GUIDE v8]" };
    if (args[0] === "context") return { ok: true, stdout: "[APA DELTA]" };
    return { ok: true, stdout: "" };
  };

  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-inj-"));
  const injector = createInjector({ runApaFn: fakeRunApa, baseEnv: { HOME: root } });

  // 1. First willSend for th_1: guide once + context with --in-flight, under the thread's identity
  const context = () => calls.filter((c) => c.args[0] === "context");
  const msgOut1 = {};
  await injector.onMessageWillSend({ threadId: "th_1", content: "hello" }, msgOut1);
  assert.equal(msgOut1.content, "[APA GUIDE v8]\n\n[APA DELTA]\n\nhello");
  assert.ok(context()[0].args.includes("--in-flight"));
  assert.ok(calls.every((c) => c.threadId === "th_1"));

  // 2. Second willSend for th_1: no guide, no --in-flight
  const msgOut2 = {};
  await injector.onMessageWillSend({ threadId: "th_1", content: "second" }, msgOut2);
  assert.equal(msgOut2.content, "[APA DELTA]\n\nsecond");
  assert.ok(!context()[1].args.includes("--in-flight"));
  fs.rmSync(root, { recursive: true, force: true });
});

test("capturer records usage.json for bound runs and captures only verified human turns", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-cap-"));
  const stateDir = path.join(root, "state");
  const runDir = path.join(root, "run-dir");
  const workDir = path.join(root, "work-dir");
  fs.mkdirSync(runDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  const env = { ALMA_CONFIG_DIR: stateDir };

  try {
    bindThread("th_run", { runId: "r1", runDir, workDir, accessTier: "read" }, env);

    const captured = [];
    const capturer = createCapturer({
      baseEnv: env,
      apaHttpFn: async (method, apiPath, opts) => {
        captured.push({ method, apiPath, body: opts.body, headers: opts.headers });
        return { status: 200, ok: true, body: { captured: true } };
      },
    });

    // Bound run turn: records usage.json across two calls, does NOT POST /capture
    capturer.noteUserMessage({ threadId: "th_run", content: "Summarize materials" });
    await capturer.onMessageDidReceive({
      threadId: "th_run",
      model: "openai:gpt-5",
      response: {
        content: "Done",
        usage: { promptTokens: 100, completionTokens: 40, cachedInputTokens: 20, cacheWriteInputTokens: 5 },
      },
    });
    await capturer.onMessageDidReceive({
      threadId: "th_run",
      model: "openai:gpt-5",
      response: {
        content: "Done 2",
        usage: { promptTokens: 50, completionTokens: 10, cachedInputTokens: 0, cacheWriteInputTokens: 0 },
      },
    });
    assert.equal(captured.length, 0);
    const usage = JSON.parse(fs.readFileSync(path.join(runDir, "usage.json"), "utf8"));
    assert.deepEqual(usage, {
      input_tokens: 150,
      output_tokens: 50,
      cache_read_tokens: 20,
      cache_write_tokens: 5,
      model: "openai:gpt-5",
    });

    // APA notice turn in ordinary chat: dropped locally
    capturer.noteUserMessage({ threadId: "th_main", content: "[APA 提醒] Follow up on item itm_0123abcd" });
    await capturer.onMessageDidReceive({ threadId: "th_main", response: { content: "Noted" } });
    assert.equal(captured.length, 0);

    // Genuine human turn in ordinary chat: posted with capture_schema=1, speaker_role=human, origin_type=external_chat
    capturer.noteUserMessage({ threadId: "th_main", content: "Remember to renew domain next Friday" });
    await capturer.onMessageDidReceive({ threadId: "th_main", response: { content: "Got it, I will track it." } });
    assert.equal(captured.length, 1);
    assert.equal(captured[0].apiPath, "/capture");
    assert.equal(captured[0].body.capture_schema, 1);
    assert.equal(captured[0].body.speaker_role, "human");
    assert.equal(captured[0].body.origin_type, "external_chat");
    assert.equal(captured[0].headers["X-APA-Harness"], undefined); // the harness is the one Alma's key is bound to
    assert.equal(captured[0].headers["X-APA-Session"], "th_main");
    assert.match(captured[0].body.text, /renew domain/);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("receipt capturer records external CLI dispatches with real argument shapes and never captures Task sub-agents", async () => {
  const calls = [];
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-rcpt-"));
  const runDir = path.join(root, "run");
  fs.mkdirSync(runDir);
  const env = { ALMA_CONFIG_DIR: path.join(root, "alma") };
  const receipts = createReceiptCapturer({
    baseEnv: env,
    runApaFn: async (args, opts) => {
      calls.push({ args, threadId: opts.threadId });
      return { ok: true, stdout: "" };
    },
  });

  try {
    // herdr dispatch naming an item: item id is positional, never --item
    await receipts.onToolDidExecute({
      tool: "Bash",
      args: { command: "alma herdr new --cwd ~/repo 'Fix bug for itm_0abc123def'" },
      result: { stdout: "✅ Herdr chat started: w1:p2 [claude] in \"repo\"" },
      context: { threadId: "th_parent" },
    });
    assert.equal(calls.length, 1);
    assert.equal(calls[0].threadId, "th_parent");
    assert.deepEqual(calls[0].args.slice(0, 3), ["dispatch", "add", "itm_0abc123def"]);
    assert.ok(!calls[0].args.includes("--item"));
    assert.ok(calls[0].args.includes("w1:p2"));

    // Task sub-agents, synchronous or in the background, are neither recorded nor reported
    await receipts.onToolDidExecute({
      tool: "Task",
      args: { description: "Investigate", prompt: "Look into it for itm_0abc123def", subagent_type: "general" },
      result: { taskId: "task_9", status: "running" },
      context: { threadId: "th_parent" },
    });
    await receipts.onToolDidExecute({
      tool: "Task",
      args: { description: "Fix", prompt: "Fix itm_0abc123def", subagent_type: "general" },
      result: { taskId: "task_10", status: "completed", result: "Done, commit abc1234f" },
      context: { threadId: "th_parent" },
    });
    receipts.onSubagentDidComplete({ taskId: "task_9", threadId: "th_parent", success: false, response: { content: "Could not finish" } });
    assert.equal(calls.length, 1);

    // a sub-agent of a bound background run still adds its tokens to the run's usage.json, and reports nothing
    bindThread("th_run", { runId: "r1", runDir, workDir: root, accessTier: "read" }, env);
    const usage = { inputTokens: 10, outputTokens: 4 };
    receipts.onSubagentDidComplete({ taskId: "task_11", threadId: "th_run", model: "m1", response: { content: "ok", usage } });
    receipts.onSubagentDidComplete({ taskId: "task_12", threadId: "th_run", response: { content: "ok", usage } });
    const total = JSON.parse(fs.readFileSync(path.join(runDir, "usage.json"), "utf8"));
    assert.deepEqual([total.input_tokens, total.output_tokens, total.model], [20, 8, "m1"]);
    assert.equal(calls.length, 1);

    // no calling thread: nothing is sent
    await receipts.onToolDidExecute({ tool: "Bash", args: { command: "alma herdr new x" }, result: "Herdr chat started: w1:p9", context: {} });
    assert.equal(calls.length, 1);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("receipt capturer records a Bash dispatch only for a real command shape with a handle", async () => {
  const calls = [];
  const receipts = createReceiptCapturer({
    runApaFn: async (args) => (calls.push(args), { ok: true, stdout: "" }),
  });
  const run = (command, stdout = "") => receipts.onToolDidExecute({ tool: "Bash", args: { command }, result: { stdout }, context: { threadId: "th" } });
  // no handle: not recorded
  await run("alma herdr new 'tidy'", "something failed");
  await run("paseo run 'x'", "");
  // words only: not recorded
  await run("grep -rn 'alma herdr new' plugins", "Herdr chat started: w1:p1");
  await run("echo paseo run foo", "AGENT ID: a1");
  await run("alma herdr chats", "Herdr chat: w1:p1");
  await run("git log --grep='paseo send'", "");
  // a herdr send without --pane fails in Alma; a positional is not a pane
  await run("alma herdr send hc:t1x 'go on'", "");
  // parameters Alma's shapes do not allow: not recorded rather than guessed as the local executor
  await run("paseo run --host 'bad host' 'x'", "AGENT ID: a2");
  assert.equal(calls.length, 0);
  // real shapes: recorded, also behind env prefix or in a chain
  await run("cd ~/repo && FOO=1 alma herdr new 'job'", "Herdr chat started: hc:t1x");
  assert.equal(calls.length, 1);
  assert.ok(calls[0].includes("hc:t1x"));
  await run("paseo send agent-7 'go on'", "");
  assert.equal(calls.length, 2);
  assert.ok(calls[1].includes("agent-7"));
});

test("a dispatch is one add the kernel places; a new session it leaves unattached is attached under the item it names", async () => {
  const calls = [];
  const receipts = createReceiptCapturer({
    logger: { warn() {} },
    runApaFn: async (args) => {
      calls.push(args);
      const named = args[2]?.startsWith("itm_") ? args[2] : "";
      if (args[1] === "add" && named === "itm_ffee00112233") return { ok: false, exit_code: 4, stdout: "", stderr: '{"code":"out_of_scope"}' };
      if (args[1] === "add" && named === "itm_0abc123def") return { ok: true, stdout: '{"id":"dsp_1","item":"","about":"itm_0abc123def"}' };
      if (args[1] === "add") return { ok: true, stdout: `{"id":"dsp_2","item":"${named || "itm_child"}"}` };
      return { ok: true, stdout: "{}" };
    },
  });
  const run = (command, stdout) => receipts.onToolDidExecute({ tool: "Bash", args: { command }, result: { stdout }, context: { threadId: "th" } });
  const flag = (args, name) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);

  // the named item goes along with the executor: the kernel records it unattached with that item as about, the plugin attaches it
  await run("alma herdr new --cwd ~/repo 'fix login for itm_0abc123def'", "Herdr chat started: hc:t24");
  assert.equal(calls.length, 2);
  assert.deepEqual(calls[0].slice(0, 4), ["dispatch", "add", "itm_0abc123def", "--assignee"]);
  assert.equal(flag(calls[0], "--assignee"), executor("herdr").id);
  assert.equal(flag(calls[0], "--session"), "hc:t24");
  assert.ok(calls[0].includes("--executor") && calls[0].includes("--handle") && calls[0].includes("--resumable"));
  assert.deepEqual(calls[1], ["dispatch", "attach", "dsp_1", "--parent", "itm_0abc123def"]);

  // a send names no item: the kernel continues it by --session; the item it mentions is only --about, and nothing is attached
  calls.length = 0;
  await run("alma herdr send --pane hc:t24 'also for itm_0abc123def'", "");
  assert.equal(calls.length, 1);
  assert.equal(calls[0][2], "--handle");
  for (const f of ["--assignee", "--executor", "--about"]) assert.ok(!calls[0].includes(f), f);
  assert.ok(!calls[0].includes("itm_0abc123def"));
  assert.equal(flag(calls[0], "--session"), "hc:t24");

  // recorded on the item it names: nothing to attach; a profile run carries the executor id apa_delegate derives for it
  calls.length = 0;
  await run("paseo run --profile reviewer 'review itm_00aa11bb22'", "AGENT ID: agt_5");
  assert.equal(calls.length, 1);
  assert.equal(flag(calls[0], "--assignee"), executor("paseo", { profile: "reviewer" }).id);

  // any refusal is logged and not retried
  calls.length = 0;
  await run("paseo run 'x for itm_ffee00112233'", "AGENT ID: agt_9");
  assert.equal(calls.length, 1);
});

test("the value of --host and other value options is never taken as the profile or the session", async () => {
  const calls = [];
  const receipts = createReceiptCapturer({
    logger: { warn() {} },
    runApaFn: async (args) => (calls.push(args), { ok: true, stdout: `{"id":"dsp_1","item":"itm_00aa11bb22"}` }),
  });
  const run = (command, stdout = "") => receipts.onToolDidExecute({ tool: "Bash", args: { command }, result: { stdout }, context: { threadId: "th" } });
  const flag = (args, name) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);
  const handle = (args) => JSON.parse(flag(args, "--handle"));

  // the commands resumeHint gives for a remote profile session, replayed as they are
  const hint = resumeHint({
    harness: "alma",
    item: "itm_00aa11bb22",
    resumable: true,
    handle: { mech: "paseo", host: "box1", target: "box1", agent_id: "agt_rem2" },
    executor: { handle: { mech: "paseo", host: "box1", target: "box1", profile: "reviewer" } },
  });
  assert.equal(hint.or_new, 'paseo-profile-run --host box1 reviewer "<task; name itm_00aa11bb22>"');
  assert.equal(hint.resume, 'paseo send --host box1 agt_rem2 "<message; name itm_00aa11bb22>"');
  const remote = executor("paseo", { host: "box1", profile: "reviewer" });

  await run(hint.or_new, "AGENT ID: agt_rem2");
  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0].slice(0, 5), ["dispatch", "add", "itm_00aa11bb22", "--assignee", remote.id]);
  assert.deepEqual(JSON.parse(flag(calls[0], "--executor")), remote.enrollment);
  assert.deepEqual(handle(calls[0]), { mech: "paseo", host: "box1", target: "box1", agent_id: "agt_rem2" });

  calls.length = 0;
  await run(hint.resume);
  assert.equal(calls.length, 1);
  assert.equal(flag(calls[0], "--session"), "agt_rem2");
  assert.deepEqual(handle(calls[0]), { mech: "paseo", host: "box1", target: "box1", agent_id: "agt_rem2" });

  // other spellings: an endpoint host, --host=value, global options before the verb, value options next to --no-wait
  calls.length = 0;
  await run("paseo-profile-run --host user@box1:8080 reviewer 'review itm_00aa11bb22'", "AGENT ID: agt_3");
  assert.equal(flag(calls[0], "--assignee"), executor("paseo", { host: "user@box1:8080", profile: "reviewer" }).id);
  await run("paseo --host box1 send agt_rem2 'go on'");
  await run("paseo send --host=box1 --behavior steer --no-wait agt_rem2 'go on'");
  await run("paseo run --no-wait --cwd ~/repo --host box1 --provider codex 'fix itm_00aa11bb22'", "AGENT ID: agt_4");
  assert.deepEqual(
    calls.slice(1).map((c) => [flag(c, "--session"), handle(c).target]),
    [["agt_rem2", "box1"], ["agt_rem2", "box1"], ["agt_4", "box1"]],
  );
  assert.equal(flag(calls[3], "--assignee"), executor("paseo", { host: "box1", provider: "codex" }).id);

  // a herdr send names its pane with --pane (the command resumeHint gives), also after other options
  calls.length = 0;
  const herdr = resumeHint({ harness: "alma", item: "itm_00aa11bb22", resumable: true, handle: { mech: "herdr", host: "box", pane: "w1:p2" } });
  await run(herdr.resume);
  await run("alma herdr send --computer box2 -p w1:p3 'go on'");
  assert.deepEqual(calls.map((c) => flag(c, "--session")), ["w1:p2", "w1:p3"]);
});
