import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { WAKE_THREAD_PLACEHOLDER, createWakeService, deliverToAlma, wakeReadiness } from "../lib/wake.mjs";

// Alma's key saved by `apa login --as alma`, in a throwaway APA_HOME.
const ROOT = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-wm-"));
test.after(() => fs.rmSync(ROOT, { recursive: true, force: true }));
const env = { APA_HOME: path.join(ROOT, "apa-home"), ALMA_API_URL: "http://alma.test" };
fs.mkdirSync(path.join(env.APA_HOME, "keys"), { recursive: true });
fs.writeFileSync(path.join(env.APA_HOME, "keys", "alma.json"), JSON.stringify({ url: "http://127.0.0.1:9", token: "t" }));

test("wake delivery has no silent default: unchosen and placeholder are reported with both routes explained", () => {
  for (const cfg of [null, { wakeMode: "choose" }, { wakeMode: "bogus" }]) {
    const r = wakeReadiness(env, cfg);
    assert.equal(r.ready, false);
    assert.match(r.missing.at(-1).how.en, /thread \(recommended\)[\s\S]*inbound[\s\S]*summary/);
    assert.match(r.missing.at(-1).how.zh, /推荐/);
  }
  for (const wakeThreadId of ["", WAKE_THREAD_PLACEHOLDER]) {
    assert.equal(wakeReadiness(env, { wakeMode: "thread", wakeThreadId }).ready, false);
  }
  assert.equal(wakeReadiness(env, { wakeMode: "thread", wakeThreadId: "th_main" }).ready, true);
  assert.equal(wakeReadiness(env, { wakeMode: "inbound" }).ready, true);
  const off = wakeReadiness(env, { wakeMode: "off" });
  assert.deepEqual([off.ready, off.missing], [false, []]); // chosen on purpose: no complaint
});

test("an unchosen route sends nothing, and a missing key is reported first", async () => {
  await assert.rejects(deliverToAlma("x", { env, config: null, fetchFn: async () => assert.fail("no request") }), /choose thread or inbound/);
  const noKey = wakeReadiness({ APA_HOME: path.join(ROOT, "empty") }, { wakeMode: "inbound" });
  assert.equal(noKey.ready, false);
  assert.match(noKey.missing[0].how.en, /apa login --as alma/);
});

test("thread mode posts the full text to the named thread; inbound posts to personal inbound", async () => {
  const calls = [];
  const fetchFn = async (url, init) => (calls.push({ url, body: JSON.parse(init.body) }), { ok: true, json: async () => ({ threadId: "th_in" }) });
  assert.deepEqual(await deliverToAlma("hello", { env, config: { wakeMode: "thread", wakeThreadId: "th_main" }, fetchFn }), { target: "thread", threadId: "th_main" });
  assert.equal(calls[0].url, "http://alma.test/api/threads/th_main/send");
  assert.deepEqual(calls[0].body, { text: "hello" });
  assert.equal((await deliverToAlma("hi", { env, config: { wakeMode: "inbound" }, fetchFn })).target, "personal-inbound");
  assert.equal(calls[1].url, "http://alma.test/api/personal/inbound");
});

test("first wake while unchosen fails the delivery with the reason and warns the user once", async () => {
  const posted = [];
  const warnings = [];
  const wake = createWakeService({
    baseEnv: env,
    config: { wakeMode: "choose" },
    notify: (m) => warnings.push(m),
    logger: { warn() {} },
    apaHttpFn: async (method, p, opts) => (posted.push({ p, body: opts?.body }), { status: 200, ok: true, body: {} }),
    deliverFn: async () => assert.fail("must not deliver"),
  });
  const d = { id: "del_1", version: 2, class: "reminder", text: "[APA 提醒] x" };
  await assert.rejects(wake.handleDelivery(d), /wakeMode/);
  await assert.rejects(wake.handleDelivery({ ...d, id: "del_2" }), /wakeMode/);
  assert.equal(warnings.length, 1);
  assert.match(warnings[0], /wakeMode/);
  assert.equal(posted.length, 2);
  assert.match(posted[0].p, /\/deliveries\/del_1\/fail$/);
  assert.match(posted[0].body.reason, /^wake_mode_unset/);
});
