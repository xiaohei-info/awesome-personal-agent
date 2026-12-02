import pathlib

import pkg

ROOT = pathlib.Path(__file__).resolve().parents[4]
HEADLESS = ROOT / "plugins" / "hermes" / "headless"


def load_headless(where=ROOT / "plugins" / "hermes"):
    """The plugin's headless part, from a fresh import of the whole plugin at `where` (or a link to it, as Hermes loads it)."""
    return pkg.load(where).headless


def kernel_argv(decl, prompt, tier, session_id=None):
    """The argv the kernel builds (background.launch / resume.launch): command, output, access, then resume."""
    h = decl["headless"]
    argv = [a.replace("{prompt}", prompt).replace("{run_dir}", "/run") for a in h["command"]]
    argv += h["output"] + h["access"][tier]
    if session_id:
        argv += [a.replace("{session_id}", session_id) for a in h["resume"]]
    return argv
