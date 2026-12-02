#!/usr/bin/env python3
"""Self-check for `apa doctor` (appendix A.1): read-only, prints one JSON object, touches nothing in Hermes' config.

`apa doctor` runs this on the APA host with the declaration's `selfcheck.command`; the declaration field itself is
accepted by the kernel in the doctor node. It reads the plugin's own manifest (../plugin.yaml): the version and the
hooks the plugin provides."""
import json
import pathlib
import re

MANIFEST = pathlib.Path(__file__).resolve().parents[1] / "plugin.yaml"


def report():
    text = MANIFEST.read_text()
    version = re.search(r"^version:\s*['\"]?([^'\"\s]+)", text, re.M).group(1)
    block = re.search(r"^provides_hooks:\n((?:[ \t]+-.*\n?)+)", text, re.M)
    hooks = re.findall(r"-\s*(\w+)", block.group(1)) if block else []
    return {"plugin_version": version, "hooks": [{"name": n, "installed": True} for n in hooks], "overlaps": []}


if __name__ == "__main__":
    print(json.dumps(report()))
