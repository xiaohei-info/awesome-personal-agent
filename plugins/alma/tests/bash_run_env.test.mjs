import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { bashRunPrefix, bindThread } from "../lib/run_context.mjs";
import { createToolbox } from "../lib/tools.mjs";

function sandbox(t, dirName = "run") {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-bash-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const runDir = path.join(root, dirName);
  fs.mkdirSync(runDir, { recursive: true });
  const ctxPath = path.join(runDir, "ctx.json");
  fs.writeFileSync(ctxPath, JSON.stringify({ run: "run_1", run_dir: runDir, work_dir: runDir }));
  return { env: { APA_ALMA_STATE_DIR: path.join(root, "state") }, ctxPath };
}

const hook = async (toolbox, command, threadId) => {
  const out = {};
  await toolbox.onToolWillExecute({ tool: "Bash", args: { command, description: "d" }, context: { threadId } }, out);
  return out;
};

test("Bash in a bound run thread runs with the run identity and without the host credential", async (t) => {
  const { env, ctxPath } = sandbox(t, "it's a run"); // a quote in the path must survive
  bindThread("th_run", { runContextPath: ctxPath, runId: "run_1", accessTier: "full" }, env);
  const out = await hook(createToolbox({ baseEnv: env }), "printf '%s\\n' \"$APA_RUN_CONTEXT\" \"$APA_RUN\" \"$APA_HARNESS\" \"$APA_SESSION\"; echo token=${APA_TOKEN-unset} url=${APA_URL-unset}", "th_run");
  assert.notEqual(out.cancel, true);
  assert.equal(out.args.description, "d");
  const host = { ...process.env, APA_TOKEN: "host-key", APA_URL: "http://host", APA_SESSION: "main" };
  const res = spawnSync("sh", ["-c", out.args.command], { env: host, encoding: "utf8" });
  assert.equal(res.stdout, `${ctxPath}\nrun_1\nalma\nth_run\ntoken=unset url=unset\n`);
});

test("Bash in an ordinary thread is left as it is; a bound thread whose context is gone is refused", async (t) => {
  const { env, ctxPath } = sandbox(t);
  const toolbox = createToolbox({ baseEnv: env });
  assert.deepEqual(await hook(toolbox, "apa item list", "th_chat"), {});
  assert.equal(bashRunPrefix("", env), "");

  bindThread("th_run", { runContextPath: ctxPath, runId: "run_1", accessTier: "full" }, env);
  fs.rmSync(ctxPath);
  const out = await hook(toolbox, "apa item update itm_1 --spec '{}' --reason r", "th_run");
  assert.equal(out.cancel, true);
  assert.match(out.reason, /missing or ended/);
  assert.equal(out.args, undefined);
});
