import pathlib

import pkg

ROOT = pathlib.Path(__file__).resolve().parents[4]
CORE = pkg.PLUGIN  # the plugin as a whole: Hermes loads one plugin, named apa


def load_core():
    """The plugin's core part (system prompt sections), from a fresh import of the whole plugin."""
    return pkg.load().core
