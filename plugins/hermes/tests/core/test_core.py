"""Unit tests: the plugin against a stand-in `apa` executable (test boundary only)."""
import os
import stat
import time

import pytest

from conftest import load_core


class Ctx:
    def __init__(self):
        self.sections = {}

    def register_system_prompt_section(self, id, content, **kw):
        assert id not in self.sections
        self.sections[id] = (content, kw)


def fake_apa(tmp_path, body):
    p = tmp_path / "apa"
    p.write_text("#!/bin/sh\n" + body + "\n")
    p.chmod(p.stat().st_mode | stat.S_IEXEC)
    return str(p)


@pytest.fixture
def core(settings):
    return load_core()


def sections(core):
    ctx = Ctx()
    core.register(ctx)
    return ctx.sections


def test_register_adds_the_instruction_section(core):
    s = sections(core)
    assert set(s) == {"apa.instructions", "apa.key"}
    assert callable(s["apa.instructions"][0])


def test_section_renders_apa_stdout(core, tmp_path, monkeypatch, settings):
    monkeypatch.setattr(core.apa, "TIMEOUT_SECS", 20)  # timeout itself is tested below; avoid load flakes
    settings.apa_bin(fake_apa(tmp_path, 'echo "GUIDE $*"'))
    s = sections(core)
    assert s["apa.instructions"][0]({"session_id": "s1"}) == "GUIDE --as hermes --session s1 guide --template"


def test_nonzero_exit_yields_no_section(core, tmp_path, settings):
    settings.apa_bin(fake_apa(tmp_path, "echo partial; exit 7"))
    s = sections(core)
    assert s["apa.instructions"][0]({}) == ""


def test_missing_binary_yields_no_section(core, tmp_path, settings):
    settings.apa_bin(tmp_path / "nope")
    assert sections(core)["apa.instructions"][0]({}) == ""


def test_slow_apa_is_abandoned_after_two_seconds(core, tmp_path, settings):
    settings.apa_bin(fake_apa(tmp_path, "sleep 10; echo late"))
    start = time.monotonic()
    assert sections(core)["apa.instructions"][0]({}) == ""
    assert time.monotonic() - start < 4


def test_empty_output_means_no_section_content(core, tmp_path, settings):
    settings.apa_bin(fake_apa(tmp_path, "exit 0"))
    assert sections(core)["apa.instructions"][0]({}) == ""


# ACT-HCTX-09：钩子发出的 apa 调用以 --as <agent> --session <id> 点名钥匙与会话；会话类型不参与判定（§14.3），插件不从会话绑定推算它，
# 也不经环境变量传任何身份。设置里改了 agent，钥匙名跟着变。
def test_hook_calls_name_the_key_and_the_session(core, tmp_path, monkeypatch, settings):
    import sys
    import types
    settings.apa_bin(fake_apa(tmp_path, 'echo "$*"'))
    settings.agent("hermes-work")
    bound = {"HERMES_SESSION_PLATFORM": "telegram", "HERMES_SESSION_CHAT_TYPE": "group", "HERMES_SESSION_USER_ID": "7"}
    mod = types.ModuleType("gateway.session_context")
    mod.get_session_env = lambda name, default="": bound.get(name, default)
    monkeypatch.setitem(sys.modules, "gateway", types.ModuleType("gateway"))
    monkeypatch.setitem(sys.modules, "gateway.session_context", mod)
    render = sections(core)["apa.instructions"][0]
    assert render({"session_id": "s1"}) == "--as hermes-work --session s1 guide --template"


# 缺钥匙要说出来：本机没存 Hermes 的钥匙文件时，系统提示里带一句让模型转告本人去 Web 发钥匙并 apa login --as；存了就什么都不加。
def test_missing_key_is_told_in_the_system_prompt(core, tmp_path, settings):
    settings.agent("hermes-work")
    render = sections(core)["apa.key"][0]
    note = render({"session_id": "s1"})
    assert "Settings › Agents" in note and "apa login --as hermes-work" in note
    key = tmp_path / "apa-home" / "keys" / "hermes-work.json"
    key.parent.mkdir(parents=True)
    key.write_text('{"url":"http://127.0.0.1:1","token":"t"}')
    assert render({"session_id": "s1"}) == ""
