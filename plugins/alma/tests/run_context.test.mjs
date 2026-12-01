import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import {
  RunContextError,
  apaEnv,
  bindThread,
  checkToolAccess,
  getBinding,
  loadRunContext,
  unbindThread,
} from "../lib/run_context.mjs";

function makeTempEnv() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-rc-"));
  const stateDir = path.join(root, "state");
  const runDir = path.join(root, "run-1");
  const workDir = path.join(root, "work-1");
  fs.mkdirSync(runDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  const ctxPath = path.join(runDir, "run-context.json");
  fs.writeFileSync(
    ctxPath,
    JSON.stringify({ run: "run_001", url: "http://127.0.0.1:7777", token: "tok_run_001", run_dir: runDir, work_dir: workDir }),
  );
  return {
    root,
    ctxPath,
    runDir,
    workDir,
    env: {
      APA_ALMA_STATE_DIR: stateDir,
      APA_URL: "http://127.0.0.1:7777",
      APA_TOKEN: "tok_host_standing",
      PATH: process.env.PATH || "/usr/bin:/bin",
    },
    cleanup: () => fs.rmSync(root, { recursive: true, force: true }),
  };
}

test("bindThread isolates run credentials per thread and fails closed when context disappears", () => {
  const fx = makeTempEnv();
  try {
    bindThread("th_run_1", { runContextPath: fx.ctxPath, runId: "run_001", accessTier: "read" }, fx.env);

    // Bound thread gets APA_RUN_CONTEXT and does NOT inherit host APA_TOKEN
    const runEnv = apaEnv("th_run_1", {}, fx.env);
    assert.equal(runEnv.APA_RUN_CONTEXT, fx.ctxPath);
    assert.equal(runEnv.APA_RUN, "run_001");
    assert.equal(runEnv.APA_SESSION, "th_run_1");
    assert.equal(runEnv.APA_HARNESS, "alma");
    assert.equal(runEnv.APA_TOKEN, undefined);

    // Unbound ordinary user thread keeps host standing token and has no APA_RUN_CONTEXT
    const chatEnv = apaEnv("th_user_chat", {}, fx.env);
    assert.equal(chatEnv.APA_TOKEN, "tok_host_standing");
    assert.equal(chatEnv.APA_RUN_CONTEXT, undefined);
    assert.equal(chatEnv.APA_SESSION, "th_user_chat");

    // loadRunContext works for bound thread
    const ctx = loadRunContext("th_run_1", fx.env);
    assert.equal(ctx.run_dir, fx.runDir);
    assert.equal(ctx.work_dir, fx.workDir);

    // No thread: refused unless the call is a deliberate host-level one
    assert.throws(() => apaEnv("", {}, fx.env), RunContextError);
    assert.equal(apaEnv("", {}, fx.env, { host: true }).APA_TOKEN, "tok_host_standing");

    // If run context file is deleted, apaEnv fails closed instead of falling back to host token
    fs.unlinkSync(fx.ctxPath);
    assert.throws(() => apaEnv("th_run_1", {}, fx.env), RunContextError);

    unbindThread("th_run_1", fx.env);
    assert.equal(getBinding("th_run_1", fx.env), null);
  } finally {
    fx.cleanup();
  }
});

test("checkToolAccess enforces read/edit/full tiers per thread", () => {
  const fx = makeTempEnv();
  try {
    bindThread("th_read", { runContextPath: fx.ctxPath, runId: "run_r", accessTier: "read" }, fx.env);
    bindThread("th_edit", { runContextPath: fx.ctxPath, runId: "run_e", accessTier: "edit" }, fx.env);
    bindThread("th_full", { runContextPath: fx.ctxPath, runId: "run_f", accessTier: "full" }, fx.env);

    const allowed = (thread, tool) => checkToolAccess(thread, tool, fx.env).allowed;

    // Read tier is an allowlist: run-safe APA tools (as Alma names plugin tools) and AttemptCompletion only
    assert.equal(allowed("th_read", "plugin--apa-alma--apa_read_file"), true);
    assert.equal(allowed("th_read", "plugin--apa-alma--apa_item_update"), true);
    assert.equal(allowed("th_read", "AttemptCompletion"), true);
    for (const tool of ["Bash", "Write", "Edit", "Task", "Read", "Glob", "Grep", "MultiEdit", "run_script", "send_file",
      "Skill", "WebFetch", "BrowserOpen", "iab_goto", "ChromeRelayClick", "mcp__fs__read", "plugin--other--tool",
      "apa_item_update", "plugin--apa-alma--apa_wake_cli", "plugin--apa-alma--apa_declare_headless", "SomeFutureTool"]) {
      assert.equal(allowed("th_read", tool), false, `read tier must refuse ${tool}`);
    }

    // Edit & full add files and terminal, nothing else
    for (const thread of ["th_edit", "th_full"]) {
      for (const tool of ["Bash", "Write", "Edit", "Read", "Glob", "Grep", "plugin--apa-alma--apa_report"]) {
        assert.equal(allowed(thread, tool), true, `${thread} must allow ${tool}`);
      }
      for (const tool of ["send_file", "mcp__fs__read", "Task", "Skill", "BrowserOpen", "plugin--other--tool",
        "plugin--apa-alma--apa_wake_cli", "plugin--apa-alma--apa_declare_headless"]) {
        assert.equal(allowed(thread, tool), false, `${thread} must refuse ${tool}`);
      }
    }

    // A caller with no thread is refused while any run is bound
    assert.equal(allowed("", "Bash"), false);

    // Ordinary unbound chat allows all tools
    assert.equal(checkToolAccess("th_ordinary", "Bash", fx.env).allowed, true);

    // ... and allowed once no run is bound
    for (const t of ["th_read", "th_edit", "th_full"]) unbindThread(t, fx.env);
    assert.equal(checkToolAccess("", "Bash", fx.env).allowed, true);
  } finally {
    fx.cleanup();
  }
});
