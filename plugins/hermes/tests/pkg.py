"""Load the plugin the way Hermes does: as one package (plugins/hermes, or a link to it), never as separate directories.
Its parts import each other relatively, so every test gets them from the same fresh package, bound (as the plugin's
register(ctx) binds it) to HOST: the public PluginContext seams the plugin reads through tools/session.py."""
import contextlib
import contextvars
import importlib.util
import os
import pathlib
import sys

PLUGIN = pathlib.Path(__file__).resolve().parents[1]
NAME = "apa_plugin"


_CWD = contextvars.ContextVar("session_cwd", default=None)


class HostCtx:
    """Stand-in for Hermes' PluginContext (test boundary): plugin_id, get_config over config["plugins"]["entries"], and
    session_cwd(), which is the process cwd (the classic CLI) unless a test binds a session's (turn(...))."""

    plugin_id = "apa"

    def __init__(self):
        self.config = {"plugins": {"entries": {}}}

    def get_config(self, key, default=None):
        entry = self.config["plugins"]["entries"].get(self.plugin_id) or {}
        return (entry.get("settings") or {}).get(key, default)

    def session_cwd(self):
        bound = _CWD.get()
        return os.getcwd() if bound is None else bound

    @staticmethod
    @contextlib.contextmanager
    def turn(session_cwd=""):
        """One gateway turn whose session has this working directory ("" = none)."""
        token = _CWD.set(str(session_cwd))
        try:
            yield
        finally:
            _CWD.reset(token)


HOST = HostCtx()  # replaced per test (conftest)


def load(where=PLUGIN):
    """A fresh import of the plugin at `where`; its parts are attributes (load().capture, .tools, .wake, ...)."""
    for k in [k for k in sys.modules if k == NAME or k.startswith(NAME + ".")]:
        del sys.modules[k]
    spec = importlib.util.spec_from_file_location(NAME, pathlib.Path(where) / "__init__.py", submodule_search_locations=[str(where)])
    mod = importlib.util.module_from_spec(spec)
    sys.modules[NAME] = mod
    spec.loader.exec_module(mod)
    mod.tools.session.bind(HOST)
    return mod
