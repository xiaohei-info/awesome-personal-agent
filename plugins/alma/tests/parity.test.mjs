// The Alma toolset against the Hermes plugins it mirrors: same names, parameters, descriptions and argv.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { checkHandle, executor, resumeHint } from "../lib/dispatch.mjs";
import { RUN_APA_TOOLS, bindThread } from "../lib/run_context.mjs";
import { CLI_TOOLS } from "../lib/tool_defs.mjs";
import { createToolbox, readConfinedFile } from "../lib/tools.mjs";

const HERMES = fileURLToPath(new URL("../../hermes/tools", import.meta.url));
const python = spawnSync("python3", ["-I", "-c", ""]).status === 0;

// A sample value for every parameter, and the argv Hermes builds from them.
const DUMP = `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("apa_tools", sys.argv[1] + "/__init__.py", submodule_search_locations=[sys.argv[1]])
m = importlib.util.module_from_spec(spec); sys.modules["apa_tools"] = m; spec.loader.exec_module(m)
tools = {}
class Ctx:
    def register_tool(self, name, toolset, schema, handler, **kw): tools[name] = schema
m.register(Ctx())
def sample(n, p):
    return {"boolean": True, "array": ["a=1", "b=2"], "object": {"k": "v"}}.get(p.get("type"), "v-" + n + ",w")
argv = {n: b[3]({k: sample(k, p) for k, p in b[1].items()}) for n, b in m._CLI_TOOLS.items()}
print(json.dumps({"tools": tools, "argv": argv}))
`;

const sample = (n, p) => ({ boolean: true, array: ["a=1", "b=2"], object: { k: "v" } })[p.type] ?? `v-${n},w`;
const normal = (argv) => argv.map((a) => (a.startsWith("{") ? JSON.stringify(JSON.parse(a)) : a));
const stubWake = { wakeCliToolDef: { description: "Run an apa CLI command under the identity of the APA wake run that woke this session.", parameters: {} } };

test("the toolset is Hermes' toolset: names, parameters, descriptions and argv", { skip: !python && "python3 not found" }, () => {
  const hermes = JSON.parse(execFileSync("python3", ["-I", "-B", "-c", DUMP, HERMES], { encoding: "utf8" }));
  const defs = createToolbox({ baseEnv: {}, wake: stubWake }).toolDefs();
  assert.deepEqual(Object.keys(defs).sort(), [...Object.keys(hermes.tools), "apa_declare_headless", "apa_wake_cli"].sort());
  assert.equal(Object.keys(defs).length, 35);

  // Where Alma's own ways of delegating differ from Hermes'.
  const own = new Set(["apa_delegate", "apa_dispatch", "apa_item_history"]);
  for (const [name, h] of Object.entries(hermes.tools)) {
    const a = defs[name];
    const extra = name === "apa_delegate" ? ["agent"] : [];
    assert.deepEqual(Object.keys(a.parameters.properties).sort(), [...Object.keys(h.parameters.properties), ...extra].sort(), name);
    assert.deepEqual(a.parameters.required, h.parameters.required, name);
    for (const [p, spec] of Object.entries(h.parameters.properties)) {
      assert.equal(a.parameters.properties[p].type, spec.type, `${name}.${p}`);
      if (!own.has(name)) assert.equal(a.parameters.properties[p].description, spec.description, `${name}.${p}`);
    }
    if (!own.has(name) && name !== "apa_list_dir") assert.equal(a.description, h.description, name);
  }
  assert.deepEqual(Object.keys(CLI_TOOLS).sort(), Object.keys(hermes.argv).sort());
  for (const [name, [, props, , build]] of Object.entries(CLI_TOOLS)) {
    const args = Object.fromEntries(Object.entries(props).map(([k, p]) => [k, sample(k, p)]));
    assert.deepEqual(normal(build(args)), normal(hermes.argv[name]), name);
  }
});

test("every tool except the host-level two is available to a bound run in read tier", () => {
  const names = Object.keys(createToolbox({ baseEnv: {}, wake: stubWake }).toolDefs());
  assert.deepEqual([...RUN_APA_TOOLS].sort(), names.filter((n) => !["apa_declare_headless", "apa_wake_cli"].includes(n)).sort());
});

function recorder(stdout = "") {
  const calls = [];
  const toolbox = createToolbox({
    baseEnv: {},
    runApaFn: async (args, opts) => {
      calls.push({ args, stdin: opts.stdin });
      return { exit_code: 0, ok: true, stdout, stderr: "" };
    },
  });
  const defs = toolbox.toolDefs();
  const run = async (name, args) => JSON.parse(await defs[name].execute(args, { threadId: "th_1" }));
  return { calls, run };
}

test("delegate, dispatch, bulk and material tools validate and build the CLI calls", async () => {
  const { calls, run } = recorder();
  const last = () => calls.at(-1);

  await run("apa_delegate", { parent: "itm_1", mech: "paseo", profile: "dev", start: true, start_model: "m" });
  const { id, enrollment } = executor("paseo", { profile: "dev" });
  assert.deepEqual(last().args, ["delegate", "--assignee", id, "--executor", "-", "--start", "--model", "m", "--parent", "itm_1"]);
  assert.deepEqual(JSON.parse(last().stdin), enrollment);

  await run("apa_dispatch", { action: "update", dispatch: "d1", state: "lost", resumable: false });
  assert.deepEqual(last().args, ["dispatch", "update", "d1", "--state", "lost", "--resumable", "false"]);
  await run("apa_dispatch", { item: "itm_1", session: "w1:p2", handle: { mech: "herdr", host: "box", pane: "w1:p2" } });
  assert.deepEqual(last().args, ["dispatch", "add", "itm_1", "--session", "w1:p2", "--handle", "-"]);

  await run("apa_proposals_apply", { actions: [{ id: "itm_2", do: "attach", to: "itm_3" }] });
  assert.deepEqual(last().args, ["proposals", "apply", "--file", "-"]);
  await run("apa_material_commit", { content: "text", reason: "r", kind: "guideline", title: "T", tag: ["a"] });
  assert.deepEqual(last().args, ["material", "commit", "--from", "-", "--reason", "r", "--kind", "guideline", "--title", "T", "--tag", "a"]);

  const before = calls.length;
  for (const [name, args] of [
    ["apa_delegate", { parent: "itm_1" }],
    ["apa_delegate", { parent: "itm_1", mech: "nope" }],
    ["apa_dispatch", { action: "attach", dispatch: "d1" }],
    ["apa_dispatch", { item: "itm_1", handle: { mech: "herdr", command: "rm -rf /" } }],
    ["apa_proposals_apply", { recommended: true, actions: [{ id: "a", do: "accept" }] }],
    ["apa_proposals_apply", { actions: [{ id: "a", do: "attach" }] }],
    ["apa_material_commit", { content: "x", reason: "r" }],
  ]) {
    assert.equal((await run(name, args)).ok, false, `${name} ${JSON.stringify(args)}`);
  }
  assert.equal(calls.length, before);
});

test("apa_item_history adds a resume hint only for handles Alma wrote", async () => {
  const dispatches = [
    { harness: "alma", item: "itm_1", resumable: true, handle: { mech: "herdr", host: "box", pane: "w1:p2" } },
    { harness: "hermes", handle: { mech: "paseo" } },
  ];
  const { run } = recorder(JSON.stringify({ history: [{ dispatches }] }));
  const out = await run("apa_item_history", { item: "itm_1" });
  const [mine, theirs] = out.stdout.history[0].dispatches;
  assert.match(mine.alma.resume, /^alma herdr send w1:p2 /);
  assert.equal(theirs.alma.use, "reference only");
  assert.equal(resumeHint({ harness: "alma", handle: { mech: "paseo", host: "box", target: "a b; rm" } }).use, "reference only");
  assert.throws(() => checkHandle({ mech: "alma_task", host: "box", prompt: "x" }));
});

test("apa_read_file reads a materials file by catalog, material and window", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "apa-alma-mat-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const env = { APA_ALMA_STATE_DIR: path.join(root, "state") };
  const entries = [{ at: "2026-01-01T10:00:00.123456789Z", t: "a" }, { at: "2026-01-02T10:00:00Z", t: "b" }, { at: "2026-01-03T10:00:00Z", t: "c" }];
  fs.writeFileSync(path.join(root, "m.json"), JSON.stringify({
    materials: [{ Name: "activity", Body: JSON.stringify({ activity: entries, note: "n" }) }, { Name: "plain", Body: "words" }],
    catalog: [{ name: "activity", list: "activity[]", time_fields: ["at"] }, { name: "plain" }],
  }));
  const ctxPath = path.join(root, "ctx.json");
  fs.writeFileSync(ctxPath, JSON.stringify({ run: "r", run_dir: root, work_dir: root }));
  bindThread("th_m", { runContextPath: ctxPath, accessTier: "read" }, env);
  const read = (args) => readConfinedFile("th_m", { path: "m.json", ...args }, env);

  assert.equal(read({ catalog: true }).materials_count, 2);
  const window = read({ material: "activity", since: "2026-01-02", until: "2026-01-03" });
  assert.deepEqual(window.entries.map((e) => [e.t, e._n]), [["b", 1]]);
  const page = read({ material: "activity", limit: 1 });
  assert.deepEqual([page.returned, page.has_more, page.next_from, page.other_fields], [1, true, 1, { note: "n" }]);
  assert.equal(read({ material: "activity", from: 2 }).entries[0].t, "c");
  assert.equal(read({ material: "plain" }).content, "words");
  assert.match(read({ material: "plain", from: 0 }).error, /no entries/);
  assert.match(read({ material: "nope" }).error, /have: activity, plain/);
  assert.match(read({ limit: 999999 }).limit_note, /60000/);
});
