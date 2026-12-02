import contextlib
import contextvars
import pathlib
import sys
import types

import pkg

ROOT = pathlib.Path(__file__).resolve().parents[4]
TOOLS = pkg.PLUGIN  # the plugin as a whole: Hermes loads one plugin, named apa


def load_tools():
    """The plugin's tools part, from a fresh import of the whole plugin."""
    return pkg.load().tools


def fake_gateway(monkeypatch):
    """Stand-in for Hermes' per-session scope (agent.runtime_cwd, v0.23.0): the session's frozen working directory, set
    for a turn as gateway/session_policy.py:policy_scope does. Returns session(cwd), a context manager for one turn."""
    cwd = contextvars.ContextVar("cwd", default="")
    runtime_cwd = types.ModuleType("agent.runtime_cwd")
    runtime_cwd.scoped_session_cwd = cwd.get
    agent = types.ModuleType("agent")
    agent.runtime_cwd = runtime_cwd
    for name, mod in (("agent", agent), ("agent.runtime_cwd", runtime_cwd)):
        monkeypatch.setitem(sys.modules, name, mod)

    @contextlib.contextmanager
    def session(session_cwd=""):
        token = cwd.set(str(session_cwd))
        try:
            yield
        finally:
            cwd.reset(token)

    return session


def fake_session_context(monkeypatch, **bound):
    """Stand-in for Hermes' gateway.session_context.get_session_env: the HERMES_SESSION_* values bound for one turn
    (keys without the prefix, e.g. platform='telegram', chat_type='dm'). No keys = a terminal with nothing bound."""
    mod = types.ModuleType("gateway.session_context")
    mod.get_session_env = lambda name, default="": bound.get(name.removeprefix("HERMES_SESSION_").lower(), default)
    gateway = types.ModuleType("gateway")
    gateway.session_context = mod
    monkeypatch.setitem(sys.modules, "gateway", gateway)
    monkeypatch.setitem(sys.modules, "gateway.session_context", mod)
