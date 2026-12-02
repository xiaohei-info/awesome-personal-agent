"""Load the plugin the way Hermes does: as one package (plugins/hermes, or a link to it), never as separate directories.
Its parts import each other relatively, so every test gets them from the same fresh package."""
import importlib.util
import pathlib
import sys

PLUGIN = pathlib.Path(__file__).resolve().parents[1]
NAME = "apa_plugin"


def load(where=PLUGIN):
    """A fresh import of the plugin at `where`; its parts are attributes (load().capture, .tools, .wake, ...)."""
    for k in [k for k in sys.modules if k == NAME or k.startswith(NAME + ".")]:
        del sys.modules[k]
    spec = importlib.util.spec_from_file_location(NAME, pathlib.Path(where) / "__init__.py", submodule_search_locations=[str(where)])
    mod = importlib.util.module_from_spec(spec)
    sys.modules[NAME] = mod
    spec.loader.exec_module(mod)
    return mod
