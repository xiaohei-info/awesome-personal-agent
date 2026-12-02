// A throwaway APA kernel for contract tests: `apa` built from this repo (or APA_TEST_BIN), `apa serve` on a free
// loopback port with APA_HOME in a temp dir, and the owner's Web session to issue a key. Nothing reads the
// caller's APA_* environment, so a live ~/.apa is never touched.
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const PASSWORD = "alma-contract-test";

/** process.env without any APA_* variable, plus extra. */
export function cleanEnv(extra = {}) {
  const env = {};
  for (const [k, v] of Object.entries(process.env)) {
    if (!k.startsWith("APA_")) env[k] = v;
  }
  return { ...env, ...extra };
}

function freePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.once("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const { port } = srv.address();
      srv.close(() => (port === 7777 ? freePort().then(resolve, reject) : resolve(port)));
    });
  });
}

export async function startKernel() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-kernel-"));
  const home = path.join(root, "home");
  let bin = process.env.APA_TEST_BIN;
  if (!bin) {
    bin = path.join(root, "apa");
    try {
      execFileSync("go", ["build", "-o", bin, "./cli/apa"], { cwd: REPO, stdio: "pipe" });
    } catch (err) {
      fs.rmSync(root, { recursive: true, force: true });
      throw new Error(`go build ./cli/apa failed (build web/ first, or set APA_TEST_BIN): ${err.stderr || err.message}`);
    }
  }
  const env = cleanEnv({ APA_HOME: home });
  execFileSync(bin, ["init", "--password-stdin"], { env, input: `${PASSWORD}\n`, stdio: "pipe" });
  const port = await freePort();
  fs.writeFileSync(path.join(home, "config.yaml"), `listen: 127.0.0.1:${port}\nlanguage: en\n`);

  const proc = spawn(bin, ["serve"], { env, stdio: ["ignore", "pipe", "pipe"] });
  let log = "";
  const exited = new Promise((resolve) => proc.once("exit", resolve));
  await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error(`apa serve not ready in 30s: ${log}`)), 30_000);
    const onData = (chunk) => {
      log += chunk;
      if (log.includes('"ok":true')) {
        clearTimeout(timer);
        resolve();
      }
    };
    proc.stdout.on("data", onData);
    proc.stderr.on("data", onData);
    exited.then(() => {
      clearTimeout(timer);
      reject(new Error(`apa serve exited: ${log}`));
    });
  });

  const url = `http://127.0.0.1:${port}`;
  const login = await fetch(`${url}/v1/auth/login`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ password: PASSWORD }),
  });
  const session = /apa_session=([^;]+)/.exec(login.headers.get("set-cookie") || "")?.[1];
  const { csrf_token: csrf } = await login.json();

  /** A request as the owner in the Web console. */
  async function owner(method, apiPath, body) {
    const res = await fetch(`${url}/v1${apiPath}`, {
      method,
      headers: { "Content-Type": "application/json", Cookie: `apa_session=${session}`, "X-CSRF-Token": csrf },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await res.text();
    if (!res.ok) throw new Error(`${method} ${apiPath}: ${res.status} ${text}`);
    return text ? JSON.parse(text) : null;
  }

  const { secret: token } = await owner("POST", "/settings/tokens", { kind: "delegate", audience: "internal", label: "alma-contract", harness: "alma" }); // 钥匙绑定 harness：执行者登记等按钥匙认 harness（§14.2）

  async function stop() {
    proc.kill("SIGTERM");
    await exited;
    fs.rmSync(root, { recursive: true, force: true });
  }

  return { url, token, bin, home, owner, stop };
}
