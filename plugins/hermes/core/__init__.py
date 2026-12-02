"""APA core plugin for Hermes: one submodule per capability, each exposing register(ctx)."""
from . import instructions, key

_SUBMODULES = (instructions, key)


def register(ctx):
    for mod in _SUBMODULES:
        mod.register(ctx)
