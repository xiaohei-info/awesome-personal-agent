import json
import os
import shutil
import stat
import subprocess
import sys

import pytest

from headless_helpers import HEADLESS, ROOT, kernel_argv, load_headless


@pytest.mark.skipif(not shutil.which("go"), reason="needs Go")
def test_declaration_is_accepted_by_the_kernel_parser():
    r = subprocess.run(["go", "test", "./plugins/hermes/headless/"], cwd=ROOT, capture_output=True, text=True)
    assert r.returncode == 0, r.stdout + r.stderr


def test_kernel_argv_per_tier_and_resume():
    decl = json.loads((HEADLESS / "declaration.json").read_text())
    read = kernel_argv(decl, "do it", "read")
    assert read[:5] == ["hermes", "chat", "--oneshot", "-q", "do it"] and "--format" in read
    assert "terminal" not in read[read.index("-t") + 1] and "--yolo" not in read
    assert "terminal" in kernel_argv(decl, "p", "edit")[-1] and "--yolo" not in kernel_argv(decl, "p", "edit")
    assert "--yolo" in kernel_argv(decl, "p", "full")
    assert kernel_argv(decl, "p", "edit", "sess-1")[-2:] == ["--resume", "sess-1"]


@pytest.fixture
def fake_apa(tmp_path, settings):
    out = tmp_path / "stdin.json"
    exe = tmp_path / "apa"
    # knobs beside it (fake.stderr, fake.exit): the plugin hands apa a minimal environment
    exe.write_text(f"#!/bin/sh\necho \"$@\" > {tmp_path}/argv\ncat > {out}\ncat {tmp_path}/fake.stderr >&2 2>/dev/null\n"
                   f"exit $(cat {tmp_path}/fake.exit 2>/dev/null || echo 0)\n")
    exe.chmod(exe.stat().st_mode | stat.S_IEXEC)
    settings.apa_bin(exe)
    return tmp_path


def test_declare_submits_headless_part_via_apa_declare_stdin(fake_apa):
    out = json.loads(load_headless()._declare({}, session_id="s1"))
    # the Agent's own key names the harness for the kernel; nothing is self-reported
    assert out["ok"] and (fake_apa / "argv").read_text().strip() == "--as hermes --session s1 declare -"
    body = json.loads((fake_apa / "stdin.json").read_text())
    assert body["harness"] == "hermes" and "executors" not in body
    assert body["headless"]["session"] == {"extract": "$.session_id"}


def test_declared_check_reports_paseo_agents_by_handle(fake_apa, monkeypatch):
    # the kernel runs headless.check with the dispatch handle as one argument (design §6.17); exit 0 still running,
    # 4 (exit_codes.gone) ended or gone, anything else not confirmed. paseo answers as measured on 0.18.1.
    paseo = fake_apa / "paseo"
    paseo.write_text('#!/bin/sh\necho "$@" > "$0.argv"\ncat "$0.out"\nexit $(cat "$0.rc")\n')
    paseo.chmod(paseo.stat().st_mode | stat.S_IEXEC)
    monkeypatch.setenv("PATH", f"{fake_apa}:/usr/bin:/bin")
    load_headless()._declare({})
    body = json.loads((fake_apa / "stdin.json").read_text())
    check, gone = body["headless"]["check"]["command"], body["headless"]["exit_codes"]["gone"]
    assert check[-1] == "{handle}" and check[check.index("--paseo") + 1] == str(paseo)
    handle = json.dumps({"mech": "paseo", "host": "mini", "target": "mini:6767", "agent_id": "agt_1"})

    def run(out, rc):
        (fake_apa / "paseo.out").write_text(json.dumps(out))
        (fake_apa / "paseo.rc").write_text(str(rc))
        return subprocess.run([a.replace("{handle}", handle) for a in check], capture_output=True).returncode

    assert run({"Id": "agt_1", "Status": "running"}, 0) == 0
    assert (fake_apa / "paseo.argv").read_text().split() == ["--host", "mini:6767", "inspect", "agt_1", "--json"]
    assert run({"error": {"code": "DAEMON_UNREACHABLE", "message": "connect ECONNREFUSED"}}, 1) not in (0, *gone)  # daemon restarting
    assert run({"Id": "agt_1", "Status": "closed"}, 0) in gone  # after the restart the session is closed
    assert run({"Id": "agt_1", "Status": "idle"}, 0) in gone  # finished its turn
    assert run({"error": {"code": "AGENT_NOT_FOUND"}}, 1) in gone
    bad = subprocess.run([a.replace("{handle}", '{"mech": "paseo", "agent_id": "x; rm -rf /"}') for a in check]).returncode
    assert bad not in (0, *gone)  # a handle outside Hermes' shapes is never turned into a call


def test_declaration_follows_apa_wake_readiness(fake_apa, monkeypatch):
    h = load_headless()
    monkeypatch.setattr(h.readiness, "current", lambda: ["injection_denied"])
    h._declare({})
    ms = json.loads((fake_apa / "stdin.json").read_text())["main_session"]
    assert "wake" not in ms and [g["zh"] for g in ms["wake_missing"]] == ["Hermes 还没允许插件在对话里开始一轮"]
    assert "allow_gateway_injection" in ms["wake_missing"][0]["how"]["zh"]
    monkeypatch.setattr(h.readiness, "current", lambda: [])
    h._declare({})
    assert json.loads((fake_apa / "stdin.json").read_text())["main_session"] == {"wake": True}


def test_start_up_sync_submits_only_inside_a_live_gateway(fake_apa, monkeypatch):
    h = load_headless()
    monkeypatch.setattr(h.readiness, "current", lambda: [])
    monkeypatch.setattr(h, "_in_gateway", lambda: False)
    assert h._sync(sleep=lambda s: None) is None and not (fake_apa / "stdin.json").exists()
    seen = iter([False, True])
    monkeypatch.setattr(h, "_in_gateway", lambda: next(seen))
    assert h._sync(sleep=lambda s: None)["ok"] and (fake_apa / "argv").read_text().strip() == "--as hermes declare -"


def test_start_up_sync_retries_only_while_the_kernel_is_unreachable(fake_apa, monkeypatch):
    h = load_headless()
    monkeypatch.setattr(h.readiness, "current", lambda: [])
    monkeypatch.setattr(h, "_in_gateway", lambda: True)
    waits = []
    (fake_apa / "fake.exit").write_text("7")
    assert h._sync(sleep=waits.append)["exit_code"] == 7 and waits == [0, *h.RETRY_SECS]
    waits.clear()
    (fake_apa / "fake.exit").write_text("4")
    assert h._sync(sleep=waits.append)["exit_code"] == 4 and waits == [0]


def test_declaration_is_the_same_across_installed_versions(tmp_path, monkeypatch):
    # update.sh installs each version to its own directory and re-points Hermes' apa link (install.sh). Hermes loads
    # the plugin through the link, so the declaration must name the link, not the version directory: an unchanged
    # declaration is dropped by the kernel and the owner is not asked to confirm it again after an upgrade.
    plugins = tmp_path / "hermes-home" / "plugins"
    plugins.mkdir(parents=True)
    monkeypatch.setattr(shutil, "which", lambda name: None)
    bodies = []
    for version in ("0.2.0-aaaaaaa", "0.2.1-bbbbbbb"):
        installed = tmp_path / "share" / version / "hermes"
        shutil.copytree(HEADLESS.parent, installed, ignore=shutil.ignore_patterns("tests", "__pycache__"))
        subprocess.run(["sh", str(installed / "install.sh"), str(installed)], check=True, capture_output=True,
                       env={"HERMES_HOME": str(tmp_path / "hermes-home"), "APA_HERMES_BIN_DIR": str(tmp_path / "bin"),
                            "PATH": "/usr/bin:/bin"})
        h = load_headless(plugins / "apa")
        monkeypatch.setattr(h.readiness, "current", lambda: [])
        bodies.append(json.dumps(h.declaration()))
    assert bodies[0] == bodies[1]
    assert json.loads(bodies[0])["headless"]["check"]["command"][1] == str(plugins / "apa" / "tools" / "check.py")
    assert json.loads(bodies[0])["headless"]["command"][1] == str(plugins / "apa" / "headless" / "run.py")
    # The exporter is named by the stable link install.sh sets in the bin directory, never by a version directory.
    assert json.loads(bodies[0])["conversation_export"]["command"] == "hermes-apa-export"
    assert os.readlink(tmp_path / "bin" / "hermes-apa-export") == str(installed.resolve() / "export" / "hermes-apa-export")


def test_declared_check_without_links_is_the_sibling_tools():
    assert load_headless().check_command()[1] == str(HEADLESS.parent / "tools" / "check.py")


def test_declared_command_runs_hermes_through_the_run_wrapper(monkeypatch, tmp_path):
    h = load_headless()
    monkeypatch.setattr(h.readiness, "current", lambda: [])
    cmd = h.declaration()["headless"]["command"]
    hermes = json.loads((HEADLESS / "declaration.json").read_text())["headless"]["command"]
    assert cmd[:2] == [sys.executable, str(HEADLESS / "run.py")]
    assert cmd[2:8] == ["--state", str(tmp_path / "hermes-home" / "apa-state"), "--run-dir", "{run_dir}", "--", *hermes[:1]]
    assert cmd[7:] == hermes and "credential" not in h.declaration()["headless"]


def test_declare_passes_the_kernel_verdict_through(fake_apa, monkeypatch):
    (fake_apa / "fake.exit").write_text("2")
    (fake_apa / "fake.stderr").write_text("bad declaration")
    out = json.loads(load_headless()._declare({}))
    assert out["ok"] is False and out["exit_code"] == 2 and out["stderr"] == "bad declaration"


def test_declare_reports_a_missing_apa_binary(settings, tmp_path):
    settings.apa_bin(tmp_path / "nope")
    out = json.loads(load_headless()._declare({}))
    assert out["ok"] is False and "cannot run apa" in out["error"]


def test_register_exposes_one_tool_in_the_apa_toolset():
    seen = []

    class Ctx:
        def register_tool(self, **kw):
            seen.append(kw)

        def register_hook(self, name, cb):
            pass

    h = load_headless()
    h._sync = lambda: None  # the start-up thread is covered above
    h.register(Ctx())
    assert [(k["name"], k["toolset"]) for k in seen] == [("apa_declare_headless", "apa")]


# ACT-HCTX-14：自检命令只读、输出附录 A.1 的 JSON；会话类型已取消，不再报告。
def test_selfcheck_reports_json():
    import json
    import subprocess
    import sys
    out = subprocess.run([sys.executable, str(HEADLESS / "selfcheck.py")], capture_output=True, text=True, timeout=5, check=True).stdout
    r = json.loads(out)
    assert "reports_session_kind" not in r and r["overlaps"] == [] and r["plugin_version"]
    assert {"name": "pre_llm_call", "installed": True} in r["hooks"] and len(r["hooks"]) == 4  # plugin.yaml provides_hooks; no subagent_stop, no capture hooks


def test_session_usage_sums_every_call_of_the_session(tmp_path):
    h = load_headless()
    hooks = {}
    h._sync = lambda: None
    h.register(type("Ctx", (), {"register_tool": lambda *a, **k: None,
                                "register_hook": lambda self, name, cb: hooks.setdefault(name, cb)})())
    usage = {"prompt_tokens": 100, "output_tokens": 7, "cache_read_tokens": 60, "cache_write_tokens": 10, "input_tokens": 30}
    for sid in ("s", "s", "other"):
        hooks["post_api_request"](usage=usage, model="m", session_id=sid)
    hooks["post_api_request"](usage=None, session_id="s")
    hooks["post_api_request"](usage=usage)  # no session: nothing to add it to
    ledger = tmp_path / "hermes-home" / "apa-state" / "usage"
    assert json.loads((ledger / "s.json").read_text()) == {"input_tokens": 200, "output_tokens": 14, "cache_read_tokens": 120,
                                                           "cache_write_tokens": 20, "model": "m"}
    assert sorted(p.name for p in ledger.iterdir()) == ["other.json", "s.json"]


FAKE_HERMES = r"""#!/usr/bin/env python3
import json, os, pathlib, sys
state, sid = pathlib.Path(os.environ["STATE"]), os.environ["SID"]
print(json.dumps({"type": "system", "subtype": "init", "session_id": os.environ.get("INIT_SID", "")}), flush=True)
# what apa-headless' post_api_request hook does in the gateway while the turn runs
f = state / "usage" / f"{sid}.json"
f.parent.mkdir(parents=True, exist_ok=True)
t = json.loads(f.read_text()) if f.exists() else {}
for k, n in (("input_tokens", 100), ("output_tokens", 7), ("cache_read_tokens", 60), ("cache_write_tokens", 10)):
    t[k] = t.get(k, 0) + n
t["model"] = "m"
f.write_text(json.dumps(t))
pathlib.Path(os.environ["ARGV"]).write_text(json.dumps(sys.argv[1:]))
print(json.dumps({"type": "result", "session_id": sid, "text": "done"}), flush=True)
sys.exit(int(os.environ.get("CODE", "0")))
"""


def run_wrapped(tmp_path, *extra, code=0, init_sid=""):
    hermes = tmp_path / "hermes"
    hermes.write_text(FAKE_HERMES)
    hermes.chmod(0o755)
    run_dir = tmp_path / "run"
    run_dir.mkdir(exist_ok=True)
    env = dict(os.environ, STATE=str(tmp_path / "state"), SID="sess-1", ARGV=str(tmp_path / "argv"), CODE=str(code), INIT_SID=init_sid)
    p = subprocess.run([sys.executable, str(HEADLESS / "run.py"), "--state", str(tmp_path / "state"), "--run-dir", str(run_dir),
                        "--", str(hermes), "chat", "-q", "hi", *extra], capture_output=True, text=True, env=env, timeout=30)
    return p, run_dir


def test_run_wrapper_passes_hermes_through_and_writes_this_runs_usage(tmp_path):
    p, run_dir = run_wrapped(tmp_path, "--format", "stream-json")
    lines = [json.loads(l) for l in p.stdout.splitlines()]
    assert p.returncode == 0 and lines[-1] == {"type": "result", "session_id": "sess-1", "text": "done"}
    assert json.loads((tmp_path / "argv").read_text()) == ["chat", "-q", "hi", "--format", "stream-json"]
    assert json.loads((run_dir / "usage.json").read_text()) == {"input_tokens": 100, "output_tokens": 7, "cache_read_tokens": 60,
                                                                "cache_write_tokens": 10, "model": "m"}
    assert (tmp_path / "state" / "headless" / "sess-1").exists()  # the exporter leaves this session out
    # a resume of the same session: the session total carries the first run over, the run's own usage does not
    (run_dir / "usage.json").unlink()
    p, run_dir = run_wrapped(tmp_path, "--resume", "sess-1", code=3)
    assert p.returncode == 3  # Hermes' own exit code, for the kernel's exit_codes
    declared = json.loads((HEADLESS / "declaration.json").read_text())["headless"]["usage"]
    total = json.loads((run_dir / declared["file"]).read_text())
    assert {k: total[declared[k][2:]] for k in ("input", "output", "cache_read", "cache_write", "model")} == {
        "input": 100, "output": 7, "cache_read": 60, "cache_write": 10, "model": "m"}


def test_run_wrapper_refuses_a_malformed_command_line(tmp_path):
    p = subprocess.run([sys.executable, str(HEADLESS / "run.py"), "--run-dir", "/x", "hermes"], capture_output=True, text=True)
    assert p.returncode == 2 and "usage" in p.stderr
