/**
 * Thin APA CLI and HTTP client helpers for the Alma plugin.
 *
 * Follows Appendix A.1 conventions:
 * - No decision logic or user-facing rule prose in the plugin; all injected text
 *   is rendered by the kernel (`apa guide --template`, `apa context --format inject`).
 * - Bounded timeouts so hooks never stall Alma conversations.
 */
import { spawn } from "node:child_process";
import { apaEnv, hostEnv } from "./run_context.mjs";

export const INJECT_TIMEOUT_MS = 2000;
export const CLI_TIMEOUT_MS = 30000;
export const HTTP_TIMEOUT_MS = 10000;

export function apaBin(env = process.env) {
  return env.APA_BIN || "apa";
}

/**
 * Execute `apa <args...>` asynchronously with per-thread credential isolation.
 * Without `threadId` the call is refused unless `host: true` marks a deliberate host-level call.
 * Returns { exit_code, ok, stdout, stderr, timed_out }.
 */
export function runApa(args, { threadId = "", host = false, stdin = null, timeoutMs = CLI_TIMEOUT_MS, env: extraEnv = {}, baseEnv = process.env, cwd = undefined } = {}) {
  let procEnv;
  try {
    procEnv = apaEnv(threadId, extraEnv, baseEnv, { host });
  } catch (err) {
    return Promise.resolve({
      exit_code: -1,
      ok: false,
      stdout: "",
      stderr: err.message,
      timed_out: false,
    });
  }

  return new Promise((resolve) => {
    let stdout = "";
    let stderr = "";
    let settled = false;
    let timedOut = false;

    const child = spawn(apaBin(procEnv), args, {
      env: procEnv,
      cwd,
      stdio: ["pipe", "pipe", "pipe"],
    });

    const timer =
      timeoutMs > 0
        ? setTimeout(() => {
            timedOut = true;
            try {
              child.kill("SIGTERM");
            } catch {}
            setTimeout(() => {
              try {
                child.kill("SIGKILL");
              } catch {}
            }, 500).unref();
          }, timeoutMs)
        : null;

    child.stdout?.on("data", (chunk) => {
      stdout += chunk.toString();
    });
    child.stderr?.on("data", (chunk) => {
      stderr += chunk.toString();
    });
    child.on("error", (err) => {
      if (settled) return;
      settled = true;
      if (timer) clearTimeout(timer);
      resolve({
        exit_code: -1,
        ok: false,
        stdout: stdout.trim(),
        stderr: `cannot run apa: ${err.message}`,
        timed_out: false,
      });
    });
    child.on("close", (code) => {
      if (settled) return;
      settled = true;
      if (timer) clearTimeout(timer);
      resolve({
        exit_code: code ?? 1,
        ok: code === 0 && !timedOut,
        stdout: stdout.trim(),
        stderr: timedOut ? `apa timed out after ${timeoutMs}ms` : stderr.trim(),
        timed_out: timedOut,
      });
    });

    if (stdin !== null && stdin !== undefined) {
      child.stdin?.write(String(stdin));
    }
    child.stdin?.end();
  });
}

/**
 * Direct HTTP JSON call to APA kernel `/v1<path>` using host standing credentials
 * (or explicit url/token override).
 */
export async function apaHttp(method, apiPath, { body = undefined, timeoutMs = HTTP_TIMEOUT_MS, headers = {}, env = process.env, url: urlOverride, token: tokenOverride } = {}) {
  const cleanEnv = hostEnv({}, env);
  const baseUrl = String(urlOverride ?? cleanEnv.APA_URL ?? "").replace(/\/+$/, "");
  const token = String(tokenOverride ?? cleanEnv.APA_TOKEN ?? "");
  if (!baseUrl || !token) {
    throw new Error("APA_URL and APA_TOKEN are required");
  }

  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const resp = await fetch(`${baseUrl}/v1${apiPath}`, {
      method,
      headers: {
        Authorization: `Bearer ${token}`,
        "Content-Type": "application/json",
        ...headers,
      },
      body: body !== undefined ? JSON.stringify(body) : undefined,
      signal: controller.signal,
    });
    const raw = await resp.text();
    let json = null;
    if (raw) {
      try {
        json = JSON.parse(raw);
      } catch {
        json = raw;
      }
    }
    return { status: resp.status, ok: resp.ok, body: json, raw };
  } finally {
    clearTimeout(timer);
  }
}
