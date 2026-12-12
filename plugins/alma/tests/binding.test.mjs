import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { BindingError, bindThread, checkToolAccess, getBinding, runDirs, unbindThread } from "../lib/headless.mjs";

function makeTempEnv() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-bind-"));
  const runDir = path.join(root, "run-1");
  const workDir = path.join(root, "work-1");
  fs.mkdirSync(runDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  return {
    runDir,
    workDir,
    env: { ALMA_CONFIG_DIR: path.join(root, "alma") },
    cleanup: () => fs.rmSync(root, { recursive: true, force: true }),
  };
}

test("a headless-run binding holds directories and tier only, never a credential", () => {
  const fx = makeTempEnv();
  try {
    bindThread("th_run_1", { runId: "run_001", runDir: fx.runDir, workDir: fx.workDir, accessTier: "edit" }, fx.env);
    const raw = fs.readFileSync(path.join(fx.env.ALMA_CONFIG_DIR, "apa-state", "bindings", "th_run_1.json"), "utf8");
    assert.deepEqual(Object.keys(JSON.parse(raw)).sort(), ["accessTier", "createdAt", "pid", "runDir", "runId", "threadId", "workDir"]);
    assert.deepEqual(runDirs("th_run_1", fx.env), { run_dir: fx.runDir, work_dir: fx.workDir, accessTier: "edit" });

    // Not a headless run (ordinary chat), or a binding without directories: no directories to read
    assert.throws(() => runDirs("th_user_chat", fx.env), BindingError);
    bindThread("th_nodirs", { runId: "run_002" }, fx.env);
    assert.throws(() => runDirs("th_nodirs", fx.env), BindingError);

    unbindThread("th_run_1", fx.env);
    assert.equal(getBinding("th_run_1", fx.env), null);
  } finally {
    fx.cleanup();
  }
});

test("checkToolAccess enforces read/edit/full tiers per thread", () => {
  const fx = makeTempEnv();
  try {
    for (const tier of ["read", "edit", "full"]) {
      bindThread(`th_${tier}`, { runId: `run_${tier}`, runDir: fx.runDir, workDir: fx.workDir, accessTier: tier }, fx.env);
    }
    const allowed = (thread, tool) => checkToolAccess(thread, tool, fx.env).allowed;

    // Read tier is an allowlist: run-safe APA tools (as Alma names plugin tools) and AttemptCompletion only
    assert.equal(allowed("th_read", "plugin--apa-alma--apa_read_file"), true);
    assert.equal(allowed("th_read", "plugin--apa-alma--apa_item_update"), true);
    assert.equal(allowed("th_read", "AttemptCompletion"), true);
    for (const tool of ["Bash", "Write", "Edit", "Task", "Read", "Glob", "Grep", "MultiEdit", "run_script", "send_file",
      "Skill", "WebSearch", "WebFetch", "BrowserOpen", "iab_goto", "ChromeRelayClick", "mcp__fs__read", "plugin--other--tool",
      "apa_item_update", "plugin--apa-alma--apa_declare_headless", "SomeFutureTool"]) {
      assert.equal(allowed("th_read", tool), false, `read tier must refuse ${tool}`);
    }

    // Edit adds files and terminal; full additionally allows built-in web tools (WebSearch, WebFetch)
    for (const thread of ["th_edit", "th_full"]) {
      for (const tool of ["Bash", "Write", "Edit", "Read", "Glob", "Grep", "plugin--apa-alma--apa_report"]) {
        assert.equal(allowed(thread, tool), true, `${thread} must allow ${tool}`);
      }
      for (const tool of ["send_file", "mcp__fs__read", "Task", "Skill", "BrowserOpen", "ChromeRelayClick",
        "plugin--other--tool", "plugin--apa-alma--apa_declare_headless"]) {
        assert.equal(allowed(thread, tool), false, `${thread} must refuse ${tool}`);
      }
    }
    for (const tool of ["WebSearch", "WebFetch"]) {
      assert.equal(allowed("th_edit", tool), false, `edit tier must refuse ${tool}`);
      assert.equal(allowed("th_full", tool), true, `full tier must allow ${tool}`);
    }

    // A caller with no thread is refused while any run is bound; an ordinary chat allows all tools
    assert.equal(allowed("", "Bash"), false);
    assert.equal(allowed("th_ordinary", "Bash"), true);
    for (const tier of ["read", "edit", "full"]) unbindThread(`th_${tier}`, fx.env);
    assert.equal(allowed("", "Bash"), true);
  } finally {
    fx.cleanup();
  }
});
