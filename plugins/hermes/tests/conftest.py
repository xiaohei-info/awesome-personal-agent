import os

import pytest


@pytest.fixture(autouse=True)
def _own_homes(tmp_path, monkeypatch):
    """No test reads or writes the real Hermes or APA home: both point into the test's own directory unless a test
    sets them itself. Whatever APA_* the shell running the tests has (an APA run's own process, say) is not the test's."""
    for k in [k for k in os.environ if k.startswith("APA_")]:
        monkeypatch.delenv(k)
    monkeypatch.setenv("HERMES_HOME", str(tmp_path / "hermes-home"))
    monkeypatch.setenv("APA_HOME", str(tmp_path / "apa-home"))


class Settings:
    """Stand-in for Hermes' config layer (hermes_cli.config.load_config_readonly): plugins.entries.<plugin>.settings,
    the only place the APA plugins read their settings from (tools/session.py)."""

    def __init__(self):
        self.config = {"plugins": {"entries": {}}}

    def set(self, plugin, key, value):
        self.config["plugins"]["entries"].setdefault(plugin, {}).setdefault("settings", {})[key] = value

    def apa_bin(self, path):
        self.set("apa-core", "apa_bin", str(path))

    def agent(self, name):
        self.set("apa-core", "agent", name)


@pytest.fixture
def settings(monkeypatch):
    import sys
    import types
    s = Settings()
    if "hermes_cli" not in sys.modules:
        monkeypatch.setitem(sys.modules, "hermes_cli", types.ModuleType("hermes_cli"))
    cfg = types.ModuleType("hermes_cli.config")
    cfg.load_config_readonly = lambda: s.config
    monkeypatch.setitem(sys.modules, "hermes_cli.config", cfg)
    return s
