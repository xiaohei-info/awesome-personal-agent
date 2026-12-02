import contextlib
import contextvars
import importlib.util
import pathlib
import sys
import types

ROOT = pathlib.Path(__file__).resolve().parents[4]
TOOLS = ROOT / "plugins" / "hermes" / "tools"


def load_tools():
    """Import plugins/hermes/tools as package 'apa_tools' (it is not on sys.path by design)."""
    for k in [k for k in sys.modules if k == "apa_tools" or k.startswith("apa_tools.")]:
        del sys.modules[k]  # fresh import each time so submodule attributes are set
    spec = importlib.util.spec_from_file_location(
        "apa_tools", TOOLS / "__init__.py", submodule_search_locations=[str(TOOLS)])
    mod = importlib.util.module_from_spec(spec)
    sys.modules["apa_tools"] = mod
    spec.loader.exec_module(mod)
    return mod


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
