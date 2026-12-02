"""Live gate: real Hermes (plugin loader, PluginContext.inject_message with its allow_gateway_injection check, tool
registry) and the real `apa` binary built from this repo. Stand-ins: the kernel HTTP endpoint (kernel_stub) and the
gateway's injector callback (a live gateway needs chat platforms; its contract is PluginManager.set_gateway_message_injector).

Measured (§21.3): the plugin claims with the Agent's own key (<APA_HOME>/keys/hermes.json), exchanges nothing and
registers no tool of its own, and Hermes refuses the injection unless the owner set allow_gateway_injection. Skips
without Hermes; APA_REQUIRE_LIVE=1 fails instead.
"""
import json
import os
import pathlib
import subprocess
import textwrap

import pytest

import live_setup
from kernel_stub import PLUGIN_TOKEN, Kernel

ROOT = pathlib.Path(__file__).resolve().parents[4]
WAKE = ROOT / "plugins" / "hermes"
HERMES_SRC = pathlib.Path(os.environ.get("HERMES_SRC", pathlib.Path.home() / ".hermes" / "hermes-agent"))
HERMES_PY = HERMES_SRC / "venv" / "bin" / "python"
REQUIRE_LIVE = os.environ.get("APA_REQUIRE_LIVE") == "1"
NEEDS = "PluginContext.inject_message, PluginManager.set_gateway_message_injector; tested with Hermes v0.22.5"
PROBE = ("from hermes_cli import plugins as p; assert hasattr(p.PluginContext, 'inject_message') "
         "and hasattr(p.PluginManager, 'set_gateway_message_injector')")


def _live_problem():
    if not HERMES_PY.exists():
        return f"needs a Hermes install (HERMES_SRC={HERMES_SRC})"
    r = subprocess.run([str(HERMES_PY), "-c", PROBE], cwd=HERMES_SRC, capture_output=True, timeout=120)
    return None if r.returncode == 0 else f"this Hermes lacks the plugin APIs; need {NEEDS}"


_PROBLEM = _live_problem()
if _PROBLEM and REQUIRE_LIVE:
    pytest.fail("live gate required (APA_REQUIRE_LIVE=1) but cannot run: " + _PROBLEM, pytrace=False)
pytestmark = pytest.mark.skipif(bool(_PROBLEM), reason=_PROBLEM or "")

CHILD = textwrap.dedent("""
    import json, os, time
    from hermes_cli import plugins
    mgr = plugins.get_plugin_manager()
    seen = []
    if os.environ['APA_TEST_GATEWAY'] == '1':
        mgr.set_gateway_message_injector(object(), lambda **kw: seen.append(kw) or True)
    plugins.discover_plugins()
    deadline = time.time() + float(os.environ['APA_TEST_WAIT'])
    while time.time() < deadline and not seen:
        time.sleep(0.1)
    if seen:
        time.sleep(1)  # the plugin acks right after the injection; let that reach the kernel before this process ends
    from tools.registry import registry
    print(json.dumps(default=str, obj={"seen": seen, "tools": sorted(n for n in registry.get_all_tool_names() if n.startswith("apa_"))}))
""")


@pytest.fixture
def run_hermes(tmp_path):
    k = Kernel()
    k.wake()
    live_setup.write_key(tmp_path / "apahome", k.url, PLUGIN_TOKEN)  # the Agent's own key (`apa login --as hermes`)

    def run(allow, session_key="agent:main:telegram:dm:42", wait="20", gateway=True):
        home = tmp_path / f"home_{allow}"
        (home / "plugins").mkdir(parents=True)
        (home / "plugins" / "apa").symlink_to(WAKE)
        entry = {"settings": {"session_key": session_key}} if session_key else {}
        if allow:
            entry["allow_gateway_injection"] = True
        (home / "config.yaml").write_text(live_setup.config("apa", apa_bin="apa", entries={"apa": entry}))
        env = live_setup.env(HERMES_HOME=home, APA_HOME=tmp_path / "apahome", APA_TEST_WAIT=wait,
                             APA_TEST_GATEWAY="1" if gateway else "0")
        p = subprocess.run([str(HERMES_PY), "-c", CHILD], cwd=HERMES_SRC, env=env, capture_output=True, text=True,
                           timeout=120)
        assert p.returncode == 0, p.stderr
        return json.loads(p.stdout.strip().splitlines()[-1])

    yield k, run
    k.stop()


def test_wake_opens_hermes_turn_with_the_agents_own_key(run_hermes):
    k, run = run_hermes
    out = run(allow=True)
    (call,) = out["seen"]
    assert call["session_key"] == "agent:main:telegram:dm:42" and "r1" in call["content"]
    assert [r[0] for r in k.reports] == ["ack"] and k.claims >= 1  # claimed and acked with the key file's token
    assert k.run_posts == 0 and len(out["tools"]) == 34 and not [t for t in out["tools"] if "wake" in t]  # nothing exchanged; wake adds no tool beyond the plugin's 34 apa tools


def test_without_owner_permission_nothing_is_claimed(run_hermes):
    """Hermes' allow_gateway_injection is off: readiness names it missing, so the loop never starts and the delivery
    stays with the kernel (apa-headless declares the same gap, so the ledger does not offer waking here)."""
    k, run = run_hermes
    out = run(allow=False, wait="3")
    assert out["seen"] == []
    assert k.claims == 0 and len(k.deliveries) == 1 and k.reports == []


def test_default_stays_headless_without_session_key(run_hermes):
    k, run = run_hermes
    out = run(allow=True, session_key=None, wait="2")  # allowed by Hermes, but never declared: no poller starts
    assert out["seen"] == []
    assert len(k.deliveries) == 1 and k.reports == []


def test_process_without_live_gateway_never_claims(run_hermes):
    k, run = run_hermes
    out = run(allow=True, wait="3", gateway=False)  # real loader, everything ready, but no GatewayRunner (dashboard, CLI)
    assert out["seen"] == []
    assert k.claims == 0 and len(k.deliveries) == 1 and k.reports == []
