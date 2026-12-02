"""The detached capture helper (capture.helper_main), run as a script: it loads this plugin package from the directory
above this one (the plugin root), so the relative imports inside the plugin work outside Hermes."""
import importlib.util
import pathlib
import sys

if __name__ == "__main__":
    root = pathlib.Path(__file__).resolve().parents[1]
    spec = importlib.util.spec_from_file_location("apa_plugin", root / "__init__.py", submodule_search_locations=[str(root)])
    plugin = importlib.util.module_from_spec(spec)
    sys.modules["apa_plugin"] = plugin
    spec.loader.exec_module(plugin)
    plugin.capture.helper_main()
