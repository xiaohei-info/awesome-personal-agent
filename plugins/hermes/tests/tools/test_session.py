"""tools/session.py: what every APA plugin shares. Identity rides on the command line (`apa --as <agent> --session <id>`)
and in the Agent's own key file, never in the environment (design §11.5)."""
import json
import os
import sys
import types

import pytest

from helpers import fake_gateway, fake_session_context, load_tools


@pytest.fixture
def session():
    return load_tools().session


def test_argv_puts_the_global_flags_before_the_command(session, settings):
    assert session.argv(["item", "show", "itm_1"], "s1") == ["apa", "--as", "hermes", "--session", "s1", "item", "show", "itm_1"]
    assert session.argv(["guide"]) == ["apa", "--as", "hermes", "guide"]  # no session: no --session
    settings.apa_bin("/opt/apa")
    settings.agent("hermes-work")
    assert session.argv(["guide"], "s2") == ["/opt/apa", "--as", "hermes-work", "--session", "s2", "guide"]


def test_settings_come_from_hermes_config_and_nothing_else(session, settings, monkeypatch):
    monkeypatch.setenv("APA_AGENT", "from-env")  # the terminal entry's name; plugin calls never read it
    assert session.agent() == "hermes"
    settings.set("apa-core", "agent", "")  # empty means unset
    assert session.agent() == "hermes"
    settings.set("apa-wake", "session_key", "agent:main")
    assert session.setting("apa-wake", "session_key") == "agent:main" and session.setting("apa-wake", "missing", "d") == "d"


def test_without_hermes_config_the_defaults_apply(session, monkeypatch):
    monkeypatch.setitem(sys.modules, "hermes_cli", None)  # import fails
    assert session.agent() == "hermes" and session.apa_bin() == "apa"


def test_key_reads_only_the_agents_own_key_file(session, tmp_path, monkeypatch, settings):
    home = tmp_path / "apa-home"
    monkeypatch.setenv("APA_HOME", str(home))
    home.mkdir()
    (home / "credentials.json").write_text(json.dumps({"url": "http://default", "token": "owner"}))
    with pytest.raises(ValueError, match="apa login --as hermes"):
        session.key()  # the saved default login is not this Agent's key
    (home / "keys").mkdir()
    (home / "keys" / "hermes.json").write_text(json.dumps({"url": "http://k:7/", "token": "t"}))
    assert session.key() == ("http://k:7", "t")
    settings.agent("other")
    with pytest.raises(ValueError):
        session.key()
    assert session.key("hermes") == ("http://k:7", "t")
    (home / "keys" / "hermes.json").write_text("{")
    with pytest.raises(ValueError, match="cannot be read"):
        session.key("hermes")
    (home / "keys" / "hermes.json").write_text(json.dumps({"url": "http://k"}))
    with pytest.raises(ValueError, match="no url or token"):
        session.key("hermes")


def test_apa_home_and_runs_root(session, tmp_path, monkeypatch):
    monkeypatch.setenv("APA_HOME", str(tmp_path / "h"))
    assert session.runs_root() == tmp_path / "h" / "runs"
    monkeypatch.delenv("APA_HOME")
    assert session.apa_home() == session.apa_home({}) and session.apa_home().name == ".apa"


def test_headless_sessions_are_known_by_marker_or_by_hermes_source(session, tmp_path, monkeypatch):
    monkeypatch.setenv("HERMES_HOME", str(tmp_path / "hh"))
    assert not session.is_headless("s1") and not session.is_headless("")
    marker = session.headless_marker(session.state_dir(), "s1")
    marker.parent.mkdir(parents=True)
    marker.touch()
    assert session.is_headless("s1") and not session.is_headless("s2")
    fake_session_context(monkeypatch, source="oneshot")
    assert session.is_headless("s2")
    fake_session_context(monkeypatch, source="telegram")
    assert not session.is_headless("s2")


def test_session_cwd_is_the_sessions_never_the_gateways(session, tmp_path, monkeypatch):
    monkeypatch.chdir(tmp_path)
    monkeypatch.setitem(sys.modules, "agent", None)
    assert session.session_cwd() == os.getcwd()  # no gateway runtime: the process is the session
    scope = fake_gateway(monkeypatch)
    with scope(tmp_path / "work"):
        assert session.session_cwd() == str(tmp_path / "work")
    with scope():
        assert session.session_cwd() is None
