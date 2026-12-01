import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { getBinding } from "../lib/run_context.mjs";

const execFileAsync = promisify(execFile);
const __dirname = path.dirname(fileURLToPath(import.meta.url));
const HEADLESS_BIN = path.resolve(__dirname, "..", "headless", "alma-headless-run");

function startMockAlmaServer({ stateDir }) {
  const threads = new Map();
  let observedBindingDuringSend = null;

  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    const chunks = [];
    for await (const c of req) chunks.push(c);
    const body = chunks.length ? JSON.parse(Buffer.concat(chunks).toString("utf8")) : {};

    if (req.method === "POST" && url.pathname === "/api/threads") {
      const id = `th_${threads.size + 1}`;
      threads.set(id, { id, title: body.title, headless: body.headless, busyPolls: 1, reply: "", model: body.model || "openai:gpt-5" });
      res.writeHead(201, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ id, title: body.title }));
      return;
    }

    const threadMatch = url.pathname.match(/^\/api\/threads\/([^/]+)$/);
    if (req.method === "GET" && threadMatch) {
      const t = threads.get(threadMatch[1]);
      if (!t) {
        res.writeHead(404, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: "Thread not found" }));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify(t));
      return;
    }

    const sendMatch = url.pathname.match(/^\/api\/threads\/([^/]+)\/send$/);
    if (req.method === "POST" && sendMatch) {
      const t = threads.get(sendMatch[1]);
      if (!t) {
        res.writeHead(404, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: "Thread not found" }));
        return;
      }
      observedBindingDuringSend = getBinding(t.id, { APA_ALMA_STATE_DIR: stateDir });
      t.reply = `Echo: ${body.text}`;
      t.busyPolls = 1;
      res.writeHead(202, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ ok: true, threadId: t.id, started: true, model: t.model }));
      return;
    }

    const statusMatch = url.pathname.match(/^\/api\/threads\/([^/]+)\/run-status$/);
    if (req.method === "GET" && statusMatch) {
      const t = threads.get(statusMatch[1]);
      if (!t) {
        res.writeHead(404, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ error: "Thread not found" }));
        return;
      }
      if (t.busyPolls > 0) {
        t.busyPolls -= 1;
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ id: t.id, busy: true, state: "running" }));
        return;
      }
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ id: t.id, busy: false, state: "done", reply: t.reply }));
      return;
    }

    const msgsMatch = url.pathname.match(/^\/api\/threads\/([^/]+)\/messages$/);
    if (req.method === "GET" && msgsMatch) {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify([
          {
            role: "assistant",
            model: "openai:gpt-5",
            usage: { promptTokens: 42, completionTokens: 18, cachedInputTokens: 5, cacheWriteInputTokens: 0 },
          },
        ]),
      );
      return;
    }

    res.writeHead(404);
    res.end();
  });

  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => {
      const { port } = server.address();
      resolve({
        url: `http://127.0.0.1:${port}`,
        getObservedBinding: () => observedBindingDuringSend,
        close: () => new Promise((r) => server.close(r)),
      });
    });
  });
}

test("alma-headless-run creates thread, binds context, writes usage.json, resumes, and reports session_missing", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-headless-"));
  const stateDir = path.join(root, "state");
  const runDir = path.join(root, "run-1");
  const workDir = path.join(root, "work-1");
  fs.mkdirSync(runDir, { recursive: true });
  fs.mkdirSync(workDir, { recursive: true });
  const ctxPath = path.join(runDir, "run-context.json");
  fs.writeFileSync(ctxPath, JSON.stringify({ run: "run_h1", run_dir: runDir, work_dir: workDir }));

  const mock = await startMockAlmaServer({ stateDir });
  const env = {
    ...process.env,
    APA_ALMA_STATE_DIR: stateDir,
    ALMA_API_URL: mock.url,
    ALMA_HEADLESS_POLL_MS: "50",
  };

  try {
    // 1. Fresh run
    const r1 = await execFileAsync(
      process.execPath,
      [HEADLESS_BIN, "--run-dir", runDir, "--run-context", ctxPath, "--run-id", "run_h1", "--access", "read", "--prompt", "hello alma"],
      { env },
    );
    const out1 = JSON.parse(r1.stdout.trim().split("\n").pop());
    assert.equal(out1.type, "result");
    assert.equal(out1.session_id, "th_1");
    assert.equal(out1.text, "Echo: hello alma");
    assert.equal(out1.exit_code, 0);

    // Binding existed during the run and was cleaned up after exit
    assert.equal(mock.getObservedBinding()?.runContextPath, ctxPath);
    assert.equal(mock.getObservedBinding()?.accessTier, "read");
    assert.equal(getBinding("th_1", { APA_ALMA_STATE_DIR: stateDir }), null);

    // Fallback usage.json was written to run_dir
    const usage = JSON.parse(fs.readFileSync(path.join(runDir, "usage.json"), "utf8"));
    assert.equal(usage.input_tokens, 42);
    assert.equal(usage.output_tokens, 18);
    assert.equal(usage.model, "openai:gpt-5");

    // 2. Resume existing thread
    const r2 = await execFileAsync(
      process.execPath,
      [HEADLESS_BIN, "--resume", "th_1", "--run-context", ctxPath, "--access", "edit", "--prompt", "continue"],
      { env },
    );
    const out2 = JSON.parse(r2.stdout.trim().split("\n").pop());
    assert.equal(out2.session_id, "th_1");
    assert.equal(out2.text, "Echo: continue");

    // 3. Resume missing thread exits with code 2 (session_missing)
    let failed = null;
    try {
      await execFileAsync(process.execPath, [HEADLESS_BIN, "--resume", "th_missing", "--prompt", "hi"], { env });
    } catch (err) {
      failed = err;
    }
    assert.ok(failed, "missing thread must fail");
    assert.equal(failed.code, 2);
    assert.match(failed.stderr, /Thread not found/);

    // 4. Cancel mode exits 0
    const r4 = await execFileAsync(process.execPath, [HEADLESS_BIN, "--cancel", "--session", "th_1"], { env });
    const out4 = JSON.parse(r4.stdout.trim().split("\n").pop());
    assert.equal(out4.status, "cancelled");
  } finally {
    await mock.close();
    fs.rmSync(root, { recursive: true, force: true });
  }
});
