import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { activate } from "../main.mjs";
import { DELEGATE_GUIDANCE } from "../lib/prefer_delegate.mjs";
import { BEGIN, END, TERMINAL_GUIDANCE, applyBlock, createStanding, editBlock, userMdPath } from "../lib/standing.mjs";

const SCRIPT = fileURLToPath(new URL("../lib/standing.mjs", import.meta.url));
const quiet = { info() {}, warn() {} };

function sandbox(t) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-standing-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const env = { ALMA_CONFIG_DIR: path.join(root, "alma") };
  return { root, env, file: userMdPath(env) };
}

const guide = (text) => async () => ({ ok: true, exit_code: 0, stdout: `${text}\nYour card: allowed: view.` });
const MINE = '---\nname: "Owner"\n---\n# About me\nText that mentions <!-- apa-alma:begin --> inline.  \n';

test("the block is added, updated and removed without touching a byte outside it", () => {
  const added = editBlock(MINE, "v1");
  assert.ok(added.startsWith(MINE), "user text, frontmatter first, stays as is");
  const tail = "\nmy own notes after the block\n";
  const updated = editBlock(added + tail, "v2");
  assert.ok(updated.startsWith(MINE) && updated.endsWith(tail));
  assert.ok(updated.includes("\nv2\n") && !updated.includes("\nv1\n"));
  assert.equal(updated.split(`\n${BEGIN}\n`).length, 2);
  assert.equal(editBlock(updated, null), MINE + tail);
  assert.equal(editBlock(added, null), MINE);
  assert.equal(editBlock(editBlock("", "v1"), null), "");
  // CRLF files keep their line endings outside the block
  const crlf = "a\r\nb\r\n";
  assert.ok(editBlock(editBlock(crlf, "x"), "y").startsWith(crlf));
});

test("unpaired markers are never rewritten", () => {
  for (const broken of [`a\n${BEGIN}\nrest\n`, `a\n${END}\n`, `${BEGIN}\n${BEGIN}\nx\n${END}\n`, `${END}\n${BEGIN}\n`]) {
    assert.equal(editBlock(broken, "v"), null, JSON.stringify(broken));
    assert.equal(editBlock(broken, null), null);
  }
});

test("sync creates USER.md, is idempotent across restarts and follows the template", async (t) => {
  const { env, file } = sandbox(t);
  const make = (text, config = null) => createStanding({ baseEnv: env, runApaFn: guide(text), config, logger: quiet });

  assert.equal(await make("guide v1").sync(), true);
  const first = fs.readFileSync(file, "utf8");
  assert.match(first, /guide v1\nYour card:/);
  assert.ok(first.includes(TERMINAL_GUIDANCE));
  const inode = fs.statSync(file).ino;

  assert.equal(await make("guide v1").sync(), true); // "restart": nothing is written
  assert.equal(fs.statSync(file).ino, inode);
  assert.equal(fs.readFileSync(file, "utf8"), first);

  await make("guide v2").sync();
  assert.match(fs.readFileSync(file, "utf8"), /guide v2/);
  assert.doesNotMatch(fs.readFileSync(file, "utf8"), /guide v1/);

  await make("guide v2", { preferDelegate: true }).sync();
  assert.ok(fs.readFileSync(file, "utf8").includes(DELEGATE_GUIDANCE));
  assert.deepEqual(fs.readdirSync(path.dirname(file)), ["USER.md"], "no temp file is left");
});

test("an unreachable kernel or a refused key never overwrites the block; off removes it", async (t) => {
  const { env, file } = sandbox(t);
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, MINE, { mode: 0o640 });
  const offline = createStanding({ baseEnv: env, logger: quiet, runApaFn: async () => ({ ok: true, stdout: "offline fallback, no card" }) });
  assert.equal(await offline.sync(), false);
  assert.equal(fs.readFileSync(file, "utf8"), MINE);

  const config = { standingInUserMd: true };
  await createStanding({ baseEnv: env, config, logger: quiet, runApaFn: guide("good") }).sync();
  const good = fs.readFileSync(file, "utf8");
  assert.equal(fs.statSync(file).mode & 0o777, 0o640);
  assert.equal(await offline.sync(), true);
  assert.equal(fs.readFileSync(file, "utf8"), good);

  config.standingInUserMd = false;
  assert.equal(await createStanding({ baseEnv: env, config, logger: quiet, runApaFn: guide("good") }).sync(), false);
  assert.equal(fs.readFileSync(file, "utf8"), MINE);
});

test("a symlinked USER.md stays a symlink; the cleanup command removes the block", (t) => {
  const { root, env, file } = sandbox(t);
  const real = path.join(root, "dotfiles-user.md");
  fs.writeFileSync(real, MINE);
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.symlinkSync(real, file);
  assert.equal(applyBlock(file, "v1"), "written");
  assert.ok(fs.lstatSync(file).isSymbolicLink());
  const out = execFileSync(process.execPath, [SCRIPT, "--remove"], { env: { ...process.env, ...env }, encoding: "utf8" });
  assert.match(out, /APA block removed/);
  assert.equal(fs.readFileSync(real, "utf8"), MINE);
});

test("activate warns in Alma when the key is missing and declares the settings it reads", async (t) => {
  const { root, env } = sandbox(t);
  const saved = { ...process.env };
  t.after(() => {
    process.env = saved;
  });
  for (const k of Object.keys(process.env)) if (k.startsWith("APA_")) delete process.env[k];
  Object.assign(process.env, env, { HOME: root });
  const warnings = [];
  const settings = { get: (k) => ({ apaBin: path.join(root, "no-such-apa") })[k] };
  const plugin = await activate({ logger: quiet, settings, ui: { showWarning: (m) => warnings.push(m) } });
  await plugin.ready;
  plugin.dispose();
  assert.equal(warnings.length, 1);
  assert.match(warnings[0], /keys\/alma\.json.*apa login --as alma.*Settings › Agents/);
  assert.equal(fs.existsSync(userMdPath(env)), false);

  const manifest = JSON.parse(fs.readFileSync(new URL("../manifest.json", import.meta.url), "utf8"));
  const properties = manifest.contributes.configuration.properties;
  assert.deepEqual(Object.keys(properties).sort(), ["agentName", "apaBin", "modelChoices", "preferDelegate", "reinjectAfterCompaction", "standingInUserMd", "wakeMode", "wakeThreadId"]);
});

test("activate warns in Alma when the saved key belongs to another Agent", async (t) => {
  const { root, env } = sandbox(t);
  const saved = { ...process.env };
  t.after(() => {
    process.env = saved;
  });
  for (const k of Object.keys(process.env)) if (k.startsWith("APA_")) delete process.env[k];
  Object.assign(process.env, env, { HOME: root });
  const home = path.join(root, "apa-home");
  process.env.APA_HOME = home;
  fs.mkdirSync(path.join(home, "keys"), { recursive: true });
  fs.writeFileSync(path.join(home, "keys", "alma.json"), JSON.stringify({ url: "http://127.0.0.1:1", token: "t" }));
  // A stand-in apa: whoami says the key is Hermes'; every other call fails quietly.
  const bin = path.join(root, "apa");
  fs.writeFileSync(bin, `#!/bin/sh\ncase "$*" in *whoami*) echo '{"agent":"hermes","harness":"hermes","kind":"delegate"}';; *) exit 1;; esac\n`, { mode: 0o755 });
  const warnings = [];
  const settings = { get: (k) => ({ apaBin: bin, standingInUserMd: false, wakeMode: "off" })[k] };
  const plugin = await activate({ logger: quiet, settings, ui: { showWarning: (m) => warnings.push(m) } });
  await plugin.ready;
  plugin.dispose();
  assert.ok(warnings.some((m) => /saved as "alma" belongs to Agent "hermes".*Settings › Agents/.test(m)), warnings.join("\n"));
});
