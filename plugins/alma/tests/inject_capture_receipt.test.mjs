import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { createCapturer } from "../lib/capture.mjs";
import { createInjector } from "../lib/inject.mjs";
import { createReceiptCapturer } from "../lib/receipt.mjs";
import { bindThread } from "../lib/run_context.mjs";

test("injector handles chat.system.transform and chat.message.willSend with --in-flight on first turn", async () => {
  const calls = [];
  const fakeRunApa = async (args) => {
    calls.push(args);
    if (args[0] === "guide") return { ok: true, stdout: "[APA GUIDE v8]" };
    if (args[0] === "context") return { ok: true, stdout: "[APA DELTA]" };
    return { ok: true, stdout: "" };
  };

  const injector = createInjector({ runApaFn: fakeRunApa });

  // 1. System prompt transform injects guide
  const sysOut = {};
  await injector.onSystemTransform({ threadId: "th_1", systemPrompt: "Base prompt" }, sysOut);
  assert.equal(sysOut.systemPrompt, "Base prompt\n\n[APA GUIDE v8]");

  // 2. First willSend for th_1 adds --in-flight, does NOT duplicate guide
  const msgOut1 = {};
  await injector.onMessageWillSend({ threadId: "th_1", content: "hello" }, msgOut1);
  assert.equal(msgOut1.content, "[APA DELTA]\n\nhello");
  assert.ok(calls[1].includes("--in-flight"));

  // 3. Second willSend for th_1 omits --in-flight
  const msgOut2 = {};
  await injector.onMessageWillSend({ threadId: "th_1", content: "second" }, msgOut2);
  assert.equal(msgOut2.content, "[APA DELTA]\n\nsecond");
  assert.ok(!calls[2].includes("--in-flight"));

  // 4. Thread where chat.system.transform did NOT run falls back to injecting guide once in willSend
  const msgOut3 = {};
  await injector.onMessageWillSend({ threadId: "th_2", content: "hi" }, msgOut3);
  assert.equal(msgOut3.content, "[APA GUIDE v8]\n\n[APA DELTA]\n\nhi");
});

test("capturer records usage.json for bound runs and captures only verified human turns", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-cap-"));
  const stateDir = path.join(root, "state");
  const runDir = path.join(root, "run-dir");
  const workDir = path.join(root, "work-dir");
  fs.mkdirSync(runDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  const ctxPath = path.join(runDir, "ctx.json");
  fs.writeFileSync(ctxPath, JSON.stringify({ run: "r1", run_dir: runDir, work_dir: workDir }));
  const env = { APA_ALMA_STATE_DIR: stateDir };

  try {
    bindThread("th_run", { runContextPath: ctxPath, runId: "r1", accessTier: "read" }, env);

    const captured = [];
    const capturer = createCapturer({
      baseEnv: env,
      apaHttpFn: async (method, apiPath, opts) => {
        captured.push({ method, apiPath, body: opts.body });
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
    capturer.noteUserMessage({ threadId: "th_main", content: "[APA 提醒] Follow up on item it_123" });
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
    assert.equal(captured[0].body.harness, "alma");
    assert.equal(captured[0].body.session_id, "th_main");
    assert.match(captured[0].body.text, /renew domain/);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("receipt capturer records tool dispatches and subagent completion reports", async () => {
  const calls = [];
  const receipts = createReceiptCapturer({
    runApaFn: async (args, opts) => {
      calls.push({ args, threadId: opts.threadId });
      return { ok: true, stdout: "" };
    },
  });

  await receipts.onToolDidExecute({
    tool: "Bash",
    args: { command: "alma herdr new --cwd ~/repo 'Fix bug for it_abc123'" },
    result: { stdout: "✅ Herdr chat started: w1:p2 [claude] in \"repo\"" },
    context: { threadId: "th_parent" },
  });
  assert.equal(calls.length, 1);
  assert.equal(calls[0].threadId, "th_parent");
  assert.equal(calls[0].args[0], "dispatch");
  assert.equal(calls[0].args[1], "add");
  assert.ok(calls[0].args.includes("it_abc123"));
  assert.ok(calls[0].args.includes("w1:p2"));

  await receipts.onSubagentDidComplete({
    taskId: "sub_9",
    threadId: "th_parent",
    success: true,
    response: { content: "Completed analysis for it_abc123" },
  });
  assert.equal(calls.length, 2);
  assert.equal(calls[1].args[0], "report");
  assert.ok(calls[1].args.includes("done"));
  assert.ok(calls[1].args.includes("it_abc123"));
});
