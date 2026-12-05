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
    """A gateway turn bound to a session's working directory (ctx.session_cwd()): returns session(cwd), a context
    manager for one turn ("" = a session without one)."""
    return pkg.HOST.turn


def fake_session_context(monkeypatch, **bound):
    """Stand-in for Hermes' gateway.session_context.get_session_env: the HERMES_SESSION_* values bound for one turn
    (keys without the prefix, e.g. platform='telegram', chat_type='dm'). No keys = a terminal with nothing bound."""
    mod = types.ModuleType("gateway.session_context")
    mod.get_session_env = lambda name, default="": bound.get(name.removeprefix("HERMES_SESSION_").lower(), default)
    gateway = types.ModuleType("gateway")
    gateway.session_context = mod
    monkeypatch.setitem(sys.modules, "gateway", gateway)
    monkeypatch.setitem(sys.modules, "gateway.session_context", mod)
