"""tools/session.py: what every APA plugin shares. Identity rides on the command line (`apa --as <agent> --session <id>`)
and in the Agent's own key file, never in the environment (design §11.5)."""
import json
import os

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


def test_settings_come_from_ctx_get_config_and_nothing_else(session, settings, monkeypatch):
    monkeypatch.setenv("APA_AGENT", "from-env")  # the terminal entry's name; plugin calls never read it
    assert session.agent() == "hermes" and session.apa_bin() == "apa"  # nothing set: the defaults
    settings.set("apa", "agent", "")  # empty means unset
    assert session.agent() == "hermes"
    settings.set("apa", "session_key", "agent:main")
    assert session.setting("session_key") == "agent:main" and session.setting("missing", "d") == "d"
    settings.set("other-plugin", "agent", "x")  # another plugin's entry is not ours
    assert session.agent() == "hermes"


def test_register_binds_the_hermes_ctx_it_is_given(monkeypatch):
    import pkg
    plugin = pkg.load()
    ctx = pkg.HostCtx()
    ctx.config["plugins"]["entries"]["apa"] = {"settings": {"agent": "hermes-work"}}
    for part in plugin._PARTS:
        monkeypatch.setattr(part, "register", lambda c: None)
    plugin.register(ctx)
    assert plugin.tools.session.agent() == "hermes-work"


def test_env_keeps_only_what_apa_needs(session, monkeypatch):
    for k, v in {"OPENAI_API_KEY": "sk", "AWS_SECRET_ACCESS_KEY": "s", "HERMES_HOME": "/h", "APA_TOKEN": "t", "APA_URL": "u",
                 "PYTHONPATH": "/p", "LC_ALL": "C", "LANG": "en_US.UTF-8"}.items():
        monkeypatch.setenv(k, v)
    env = session.env()
    assert env["APA_HOME"] == os.environ["APA_HOME"] and env["PATH"] == os.environ["PATH"] and env["LC_ALL"] == "C"
    assert not set(env) - set(session.ENV_KEEP) - {k for k in env if k.startswith("LC_")}
    assert "APA_TOKEN" not in env and "APA_URL" not in env  # the CLI would refuse every call with these set


def test_urlopen_never_follows_a_redirect(session, redirect):
    import urllib.error
    import urllib.request
    url, hits = redirect
    req = urllib.request.Request(url + "/v1/capture", data=b"{}", method="POST", headers={"Authorization": "Bearer secret"})
    with pytest.raises(urllib.error.HTTPError) as e:
        session.urlopen(req, timeout=5)
    assert e.value.code == 307 and hits == []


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
    assert session.session_cwd() == os.getcwd()  # classic CLI: ctx.session_cwd() is the process's own
    scope = fake_gateway(monkeypatch)
    with scope(tmp_path / "work"):
        assert session.session_cwd() == str(tmp_path / "work")
    with scope():
        assert session.session_cwd() is None
