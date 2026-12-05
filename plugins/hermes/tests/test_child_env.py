"""Every apa child the plugin starts gets tools/session.py env(), never the gateway's environment (which carries every
provider key). Each call site is driven once with subprocess replaced (test boundary only)."""
import json
import subprocess
import threading
import types

import pytest

import pkg

SECRET = "sk-gateway-provider-key"


@pytest.fixture
def seen(monkeypatch):
    """The env= of every subprocess.run the plugin makes (missing env= is recorded as None)."""
    got = []

    def run(argv, **kw):
        got.append(kw.get("env"))
        return types.SimpleNamespace(returncode=0, stdout="{}", stderr="")

    monkeypatch.setenv("OPENAI_API_KEY", SECRET)
    monkeypatch.setattr(subprocess, "run", run)
    return got


def _receipt(plugin):
    done = threading.Event()
    plugin.receipt._run("itm_1", ["apa", "report"], plugin.tools.session.env(), 0, after=lambda _out: done.set())
    assert done.wait(5)


@pytest.mark.parametrize("call", [
    lambda p: p.core.apa.run(["guide"]),
    lambda p: p.tools.cli.call(["item", "show", "i1"], "s"),
    lambda p: p.inject.pre_llm_call(session_id="s", is_first_turn=True),
    lambda p: json.loads(p.headless._declare({})),
    _receipt,
], ids=["core", "tools", "inject", "headless", "receipt"])
def test_every_apa_child_gets_the_minimal_environment(seen, call, settings):
    plugin = pkg.load()
    call(plugin)
    assert seen and all(env is not None and "OPENAI_API_KEY" not in env and "APA_HOME" in env for env in seen)
    assert SECRET not in json.dumps(seen)
