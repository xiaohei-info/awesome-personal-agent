"""Shared set-up for the live tests (a real Hermes, the real apa CLI): no identity rides in the environment, so a live
Hermes home gets the plugin settings in its config.yaml and the Agent's key in <APA_HOME>/keys, as an owner sets them up
(`apa login --as hermes`, plugins.entries.apa.settings)."""
import json
import os
import pathlib


def config(*enabled, apa_bin, agent="hermes", entries=None, base=None):
    """config.yaml text (JSON is YAML) enabling the plugins (the one plugin: "apa") and naming the apa executable and key."""
    cfg = dict(base or {})
    plugins = cfg.setdefault("plugins", {})
    plugins.setdefault("enabled", []).extend(enabled)
    plugins.setdefault("entries", {}).setdefault("apa", {}).setdefault("settings", {}).update(apa_bin=str(apa_bin), agent=agent)
    for name, entry in (entries or {}).items():
        have = plugins["entries"].setdefault(name, {})
        have.setdefault("settings", {}).update(entry.get("settings", {}))
        have.update({k: v for k, v in entry.items() if k != "settings"})
    return json.dumps(cfg)


def write_key(apa_home, url, token, name="hermes"):
    """<APA_HOME>/keys/<name>.json, as `apa login --as <name>` writes it."""
    keys = pathlib.Path(apa_home) / "keys"
    keys.mkdir(parents=True, exist_ok=True)
    (keys / f"{name}.json").write_text(json.dumps({"url": url, "token": token}))
    (keys / f"{name}.json").chmod(0o600)


def env(**extra):
    """This process's environment without any APA_* variable (the shell running the tests may be an APA run), plus extra."""
    out = {k: v for k, v in os.environ.items() if not k.startswith("APA_")}
    out.update({k: str(v) for k, v in extra.items()})
    return out
