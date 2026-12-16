"""Unit tests: the plugin against a stand-in `apa` executable (test boundary only)."""
import json
import stat

import pytest

from helpers import fake_session_context, load_tools


class Ctx:
    def __init__(self):
        self.tools = {}

    def register_tool(self, name, toolset, schema, handler, **kw):
        assert name not in self.tools and toolset == "apa" and schema["name"] == name
        self.tools[name] = (schema, handler)


# Records the command, the global --session and stdin as one JSON line, the --as key name and the names of the environment
# variables the call carried, then answers with the scripted stdout/stderr/exit code. Everything lives beside the script
# (fake.out, fake.err, fake.exit; knob()): the plugin hands apa a minimal environment, so no test variable gets through.
FAKE = """#!/bin/sh
D=$(dirname "$0")
python3 - "$D" "$@" <<'PY' >> "$D/log"
import json, os, sys
d, argv, glob = sys.argv[1], sys.argv[2:], {}
while argv[:1] and argv[0] in ("--as", "--session"):  # the global flags, before the command
    glob[argv[0]], argv = argv[1], argv[2:]
print(json.dumps({"argv": argv, "session": glob.get("--session")}))
open(d + "/log.as", "a").write(glob.get("--as", "") + "\\n")
PY
{ env | cut -d= -f1 | tr '\\n' ' '; echo; } >> "$D/log.env"  # read here: the interpreter adds variables of its own on some systems
cat > "$D/stdin" 2>/dev/null || true
cat "$D/fake.out" 2>/dev/null
cat "$D/fake.err" >&2 2>/dev/null
exit $(cat "$D/fake.exit" 2>/dev/null || echo 0)
"""


def knob(apa, name, value):
    """What the stand-in apa answers next: out, err or exit."""
    (apa / f"fake.{name}").write_text(value)


@pytest.fixture
def apa(tmp_path, monkeypatch, settings):
    p = tmp_path / "apa"
    p.write_text(FAKE)
    p.chmod(p.stat().st_mode | stat.S_IEXEC)
    settings.apa_bin(p)
    return tmp_path


def calls(tmp):
    return [json.loads(l) for l in (tmp / "log").read_text().splitlines()]


@pytest.fixture
def tools():
    ctx = Ctx()
    load_tools().register(ctx)
    return {n: h for n, (_, h) in ctx.tools.items()}


def test_registers_the_apa_tools(tools):
    assert set(tools) == {"apa_read_file", "apa_list_dir", "apa_item_update", "apa_material_commit", "apa_propose", "apa_ask", "apa_decide", "apa_accept", "apa_dismiss", "apa_executors", "apa_delegate",
                          "apa_report", "apa_dispatch", "apa_item_history", "apa_attach", "apa_proposals_apply", "apa_item_comment",
                          "apa_item_list", "apa_item_show", "apa_item_thread", "apa_project_list", "apa_project_show", "apa_material_list", "apa_material_show", "apa_source_event", "apa_source_daily_queue", "apa_search", "apa_source_propose", "apa_source_ignore", "apa_source_attach", "apa_source_remind",
                          "apa_item_transition", "apa_reminder_list", "apa_reminder_read", "apa_flow_start", "apa_flow_report", "apa_flow_permit", "apa_flow_show"}


def test_flow_report_sends_the_result_on_stdin(tools, apa):
    tools["apa_flow_report"]({"turn": "itm_t1", "result": {"conclusion": "advance", "summary": "s", "progress": {"progressed": True}}}, session_id="s1")
    assert calls(apa) == [{"argv": ["flow", "report", "itm_t1", "--file", "-"], "session": "s1"}]
    assert json.loads((apa / "stdin").read_text())["conclusion"] == "advance"
    assert json.loads(tools["apa_flow_report"]({"turn": "itm_t1"}, session_id="s1"))["ok"] is False


def test_query_tools_map_to_read_commands(tools, apa):
    tools["apa_item_list"]({"q": "passport", "phase": "open", "planned_for": "2026-05-01"}, session_id="s")
    tools["apa_source_event"]({"id": "sev_1", "part": "body"}, session_id="s")
    tools["apa_source_daily_queue"]({"after": "10", "limit": "20"}, session_id="s")
    tools["apa_search"]({"query": "北辰 加账号", "include_dropped": True, "phase": "open", "after": "2026-11-01"}, session_id="s")
    tools["apa_material_show"]({"id": "mat_1", "offset": "2000"}, session_id="s")
    argv = [c["argv"] for c in calls(apa)]
    assert argv[0][:2] == ["item", "list"] and "--planned-for" in argv[0]
    assert argv[1] == ["source", "event", "sev_1", "--part", "body"]
    assert argv[2] == ["source", "daily-queue", "--after", "10", "--limit", "20"]
    assert argv[3] == ["search", "北辰 加账号", "--phase", "open", "--after", "2026-11-01", "--include-dropped"]
    assert argv[4] == ["material", "show", "mat_1", "--offset", "2000"]


def test_cli_calls_name_the_hermes_key(tools, apa, settings):
    tools["apa_decide"]({"id": "i1", "option": "B"}, session_id="s")
    settings.agent("hermes-work")
    tools["apa_decide"]({"id": "i1", "option": "B"}, session_id="s")
    assert (apa / "log.as").read_text().split() == ["hermes", "hermes-work"]


# 本人原话不再是依据（§14.3）：模型塞进来的 evidence、grant 不会出现在命令行上。
def test_decide_carries_hermes_session_and_never_evidence(tools, apa, monkeypatch):
    knob(apa, "out", '{"state":"done"}')
    r = json.loads(tools["apa_decide"]({"id": "i1", "option": "B", "evidence": "就选方案 B", "grant": "g1"}, session_id="sess-9"))
    assert calls(apa) == [{"argv": ["decide", "i1", "--option", "B"], "session": "sess-9"}]
    assert r == {"exit_code": 0, "ok": True, "stdout": {"state": "done"}, "stderr": None}


def test_web_only_refusal_is_returned_untouched_and_not_retried(tools, apa, monkeypatch):
    knob(apa, "exit", "20")
    knob(apa, "err", '{"code":"web_only","why":"web_only","next":"https://x/web/i1"}')
    r = json.loads(tools["apa_decide"]({"id": "i1", "option": "B"}, session_id="s"))
    assert r["exit_code"] == 20 and not r["ok"] and r["stderr"]["next"] == "https://x/web/i1"
    assert len(calls(apa)) == 1


@pytest.mark.parametrize("tool,args,argv", [
    ("apa_propose", {"kind": "task", "title": "T", "tags": "a,b"}, ["propose", "--kind", "task", "--title", "T", "--tags", "a,b"]),
    ("apa_ask", {"id": "i", "class": "owner.tradeoff", "question": "Q?", "option": ["A=yes", "B=no"], "next": ["A=open"], "free_text": True,
                 "default_on_timeout": "A"},
     ["ask", "i", "--class", "owner.tradeoff", "--question", "Q?", "--option", "A=yes", "--option", "B=no", "--next", "A=open", "--free-text"]),
    ("apa_accept", {"id": "i", "evidence": "ok"}, ["accept", "i"]),
    ("apa_dismiss", {"id": "i", "reason": "dup"}, ["dismiss", "i", "--reason", "dup"]),
    ("apa_item_transition", {"id": "i", "to": "done", "reason": "PR merged"}, ["item", "transition", "i", "--to", "done", "--reason", "PR merged"]),
    ("apa_reminder_read", {"id": "d", "reason": "done"}, ["reminder", "read", "d", "--reason", "done"]),
    ("apa_executors", {"project": "p1"}, ["executors", "--project", "p1"]),
    ("apa_delegate", {"parent": "a", "assignee": "owner-friend", "idempotency_key": "k"},
     ["delegate", "--assignee", "owner-friend", "--parent", "a", "--idempotency-key", "k"]),
    ("apa_report", {"id": "c", "outcome": "done", "summary": "s", "pr": "u", "ack_cursor": "7"},
     ["report", "c", "--outcome", "done", "--summary", "s", "--pr", "u", "--ack-cursor", "7"]),
])
def test_cli_tools_map_args_and_session(tools, apa, tool, args, argv):
    tools[tool](args, session_id="s2")
    assert calls(apa) == [{"argv": argv, "session": "s2"}]


def test_delegate_not_allowed_exit_21_is_exposed(tools, apa, monkeypatch):
    knob(apa, "exit", "21")
    r = json.loads(tools["apa_delegate"]({"parent": "a", "assignee": "nope"}, session_id="s"))
    assert r["exit_code"] == 21 and r["ok"] is False


def test_missing_apa_is_a_real_error_not_fake_success(tools, settings):
    settings.apa_bin("/nonexistent/apa")
    r = json.loads(tools["apa_decide"]({"id": "i"}, session_id="s"))
    assert r["ok"] is False and "cannot run apa" in r["error"]


def test_item_update_writes_spec_json_with_session(tools, apa):
    spec = {"period": "2026-W45", "sections": [{"project": "p", "body": "ok"}]}
    tools["apa_item_update"]({"id": "i1", "spec": spec, "reason": "brief done"}, session_id="s3")
    [c] = calls(apa)
    assert c["session"] == "s3" and c["argv"][:2] == ["item", "update"] and c["argv"][2] == "i1"
    assert json.loads(c["argv"][c["argv"].index("--spec") + 1]) == spec
    assert c["argv"][-2:] == ["--reason", "brief done"]


def test_item_update_passes_project_and_schedule(tools, apa):
    tools["apa_item_update"]({"id": "i1", "project": "p1", "deadline": "2026-05-01", "planned_for": "2026-04-30",
                              "planned_slot": "09:00 - 10:00", "reason": "triage"}, session_id="s")
    [c] = calls(apa)
    for flag, value in (("--project", "p1"), ("--deadline", "2026-05-01"), ("--planned-for", "2026-04-30"), ("--planned-slot", "09:00 - 10:00")):
        assert c["argv"][c["argv"].index(flag) + 1] == value


def test_item_update_kernel_refusal_is_exposed(tools, apa, monkeypatch):
    knob(apa, "exit", "4")
    knob(apa, "err", '{"code":"forbidden"}')
    r = json.loads(tools["apa_item_update"]({"id": "other", "spec": {}, "reason": "x"}, session_id="s"))
    assert r["exit_code"] == 4 and r["ok"] is False and r["stderr"] == {"code": "forbidden"}


def test_material_commit_passes_body_on_stdin_not_argv(tools, apa):
    body = "# 规范\n- 用 make test; $(rm -rf /) 只是文字\n"
    tools["apa_material_commit"]({"kind": "guideline", "title": "G", "project": "p1", "reason": "draft", "content": body},
                                 session_id="s4")
    assert calls(apa) == [{"argv": ["material", "commit", "--from", "-", "--reason", "draft", "--kind", "guideline",
                                    "--title", "G", "--project", "p1"], "session": "s4"}]
    assert (apa / "stdin").read_text() == body


def test_material_commit_revision_of_existing_id(tools, apa):
    tools["apa_material_commit"]({"id": "m1", "reason": "r", "content": "x"}, session_id="s")
    assert calls(apa)[0]["argv"] == ["material", "commit", "m1", "--from", "-", "--reason", "r"]


@pytest.mark.parametrize("args,why", [({"reason": "r"}, "content"), ({"content": "x"}, "reason"),
                                      ({"reason": "r", "content": "x"}, "kind and title")])
def test_material_commit_rejects_incomplete_calls_without_running_apa(tools, apa, args, why):
    r = json.loads(tools["apa_material_commit"](args, session_id="s"))
    assert r["ok"] is False and why in r["error"] and not (apa / "log").exists()


DECIDE = ["apa_decide", "apa_accept", "apa_dismiss", "apa_attach", "apa_proposals_apply"]


@pytest.fixture
def schemas():
    ctx = Ctx()
    load_tools().register(ctx)
    return {n: s for n, (s, _) in ctx.tools.items()}


# 原话、授权单、会话类型、超时默认都不再是参数：没有任何工具让模型填它们。
def test_no_tool_offers_evidence_grant_session_kind_or_timeout_default(schemas):
    for name, sc in schemas.items():
        assert not {"evidence", "grant", "default_on_timeout"} & set(sc["parameters"]["properties"]), name
    assert "session_kind" not in json.dumps(list(schemas.values()))


# 二档工具的说明告诉模型：只有本人在 Web 放开了拍板才生效，回答本人可见可撤回；23 不重试，去问或给链接。
@pytest.mark.parametrize("tool", DECIDE)
def test_decide_tier_descriptions_explain_exit_23(schemas, tool):
    d = schemas[tool]["description"]
    assert "permission card" in d and "decide for me" in d and "exit 23" in d and "do not retry" in d and "web_url" in d


def test_tier_closed_exit_23_is_exposed_not_retried(tools, apa, monkeypatch):
    knob(apa, "exit", "23")
    knob(apa, "err", '{"code":"tier_closed","reason":"tier_closed"}')
    r = json.loads(tools["apa_decide"]({"id": "i", "option": "B"}, session_id="s"))
    assert r["exit_code"] == 23 and r["ok"] is False and r["stderr"]["code"] == "tier_closed" and len(calls(apa)) == 1


# 会话类型不参与判定（§14.3）：插件不从 Hermes 的会话绑定推算它；身份只在命令行上（--as 钥匙名、--session 会话），
# 不经任何环境变量（§11.5）。
@pytest.mark.parametrize("bound", [{}, {"platform": "telegram", "chat_type": "dm", "user_id": "42"}, {"platform": "telegram", "chat_type": "group"}])
def test_identity_rides_on_the_command_line_only(tools, apa, monkeypatch, bound):
    fake_session_context(monkeypatch, **bound)
    tools["apa_accept"]({"id": "i1"}, session_id="s1")
    assert calls(apa)[0]["session"] == "s1" and (apa / "log.as").read_text().split() == ["hermes"]
    assert not [k for k in (apa / "log.env").read_text().split() if k.startswith("APA_") and k != "APA_HOME"]


# The apa child sees only the minimal environment: the gateway's provider keys and other variables never reach it.
def test_apa_runs_with_the_minimal_environment_only(tools, apa, monkeypatch):
    for k, v in {"OPENAI_API_KEY": "sk-x", "ANTHROPIC_API_KEY": "sk-y", "APA_TOKEN": "t", "LC_ALL": "C.UTF-8", "TZ": "UTC"}.items():
        monkeypatch.setenv(k, v)
    tools["apa_item_show"]({"id": "i1"}, session_id="s1")
    seen = set((apa / "log.env").read_text().split()) - {"PWD", "SHLVL", "_", "OLDPWD"}  # what sh itself sets
    assert {"PATH", "HOME", "APA_HOME", "LC_ALL", "TZ"} <= seen
    assert not seen - set(load_tools().session.ENV_KEEP) - {k for k in seen if k.startswith("LC_")}


# apa takes the id as the first argument and knows no `--`: a value that would pass for a flag never reaches it.
@pytest.mark.parametrize("tool, args", [("apa_decide", {"id": "--text=x", "option": "a"}), ("apa_search", {"query": "-x"}),
                                        ("apa_report", {"id": "--session=agt_1", "outcome": "done"}),
                                        ("apa_material_commit", {"id": "--kind=x", "content": "c", "reason": "r"}),
                                        ("apa_dispatch", {"action": "update", "dispatch": "--session=x", "state": "lost"}),
                                        ("apa_dispatch", {"item": "-i", "session": "s"})])
def test_positional_values_that_look_like_flags_are_refused(tools, apa, tool, args):
    r = json.loads(tools[tool](args, session_id="s"))
    assert r["ok"] is False and "starts with '-'" in r["error"] and not (apa / "log").exists()


# ---- 执行者与委派记录（§6.17）：执行者 id 由插件按派法生成；句柄只认 Hermes 自己的形状 ----

def stdin_json(tmp):
    return json.loads((tmp / "stdin").read_text())


def test_delegate_with_mech_names_the_executor_from_the_way_of_delegating(tools, apa, monkeypatch):
    knob(apa, "out", '{"id":"itm_c0ffee","parent":"a"}')
    tools["apa_delegate"]({"parent": "a", "mech": "paseo", "host": "mbp", "profile": "team-quick", "assignee": "ignored"}, session_id="s1")
    [c] = calls(apa)
    assert c["argv"][:5] == ["delegate", "--assignee", "hermes.paseo.mbp.team-quick", "--executor", "-"] and c["argv"][5:] == ["--parent", "a"]
    assert stdin_json(apa) == {"kind": "remote-agent", "host": "mbp", "label": "Paseo · team-quick @ mbp",
                               "handle": {"mech": "paseo", "host": "mbp", "target": "mbp", "profile": "team-quick"}}
    assert (apa / "log.as").read_text().split() == ["hermes"]


def test_delegate_start_lets_apa_run_a_registered_executor(tools, apa):
    tools["apa_delegate"]({"parent": "a", "assignee": "team-quick", "start": True, "start_model": "m1", "start_thinking": "high"}, session_id="s")
    [c] = calls(apa)
    assert c["argv"][:3] == ["delegate", "--assignee", "team-quick"] and c["argv"][3:8] == ["--start", "--model", "m1", "--thinking", "high"]


def test_dispatch_attach_and_untrack(tools, apa):
    tools["apa_dispatch"]({"action": "attach", "dispatch": "dsp_1", "parent": "itm_p"}, session_id="s")
    tools["apa_dispatch"]({"action": "untrack", "dispatch": "dsp_2"}, session_id="s")
    assert [c["argv"] for c in calls(apa)] == [["dispatch", "attach", "dsp_1", "--parent", "itm_p"], ["dispatch", "untrack", "dsp_2"]]
    assert json.loads(tools["apa_dispatch"]({"action": "attach", "dispatch": "dsp_1"}, session_id="s"))["ok"] is False


def test_same_way_of_delegating_gets_the_same_executor_id(tools, apa):
    for args in ({"mech": "paseo", "host": "user@MBP.local:22", "provider": "codex", "model": "gpt-5.4"},
                 {"mech": "paseo", "host": "user@mbp.local:22", "provider": "codex", "model": "gpt-5.4"}):
        tools["apa_delegate"]({"parent": "a", **args}, session_id="s")
    tools["apa_delegate"]({"parent": "a", "mech": "paseo", "host": "mbp", "provider": "codex", "model": "o9"}, session_id="s")
    ids = [c["argv"][2] for c in calls(apa)]
    assert ids[0] == ids[1] == "hermes.paseo.mbp.codex.gpt-5-4" and ids[2] != ids[0]


def test_delegate_task_executor_lives_on_this_machine(tools, apa, monkeypatch):
    monkeypatch.setattr("socket.gethostname", lambda: "APA-Host.example")
    tools["apa_delegate"]({"parent": "a", "mech": "delegate_task"}, session_id="s")
    assert calls(apa)[0]["argv"][2] == "hermes.delegate_task.apa-host"
    assert stdin_json(apa)["kind"] == "native-subagent" and stdin_json(apa)["host"] == "apa-host"


@pytest.mark.parametrize("args,why", [
    ({"parent": "a", "mech": "codex_shell"}, "unknown mech"),
    ({"parent": "a", "mech": "paseo", "host": "mbp"}, "profile, or provider"),
    ({"parent": "a", "mech": "paseo", "host": "mbp; rm -rf /", "profile": "x"}, "host"),
    ({"parent": "a"}, "mech"),
])
def test_delegate_rejects_unknown_ways_without_running_apa(tools, apa, args, why):
    r = json.loads(tools["apa_delegate"](args, session_id="s"))
    assert r["ok"] is False and why in r["error"] and not (apa / "log").exists()


def test_dispatch_add_checks_hermes_handle_shapes_before_writing(tools, apa, monkeypatch):
    for bad in ({"mech": "paseo", "command": "rm -rf /"}, {"mech": "shell", "host": "x"}, {"mech": "paseo", "agent_id": "a b"}):
        r = json.loads(tools["apa_dispatch"]({"item": "itm_1", "handle": bad}, session_id="s"))
        assert r["ok"] is False
    assert not (apa / "log").exists()
    knob(apa, "out", '{"id":"dsp_1","state":"running"}')
    tools["apa_dispatch"]({"item": "itm_1", "session": "agt_1", "resumable": True, "handle": {"mech": "paseo", "host": "mbp", "agent_id": "agt_1"}}, session_id="s")
    [c] = calls(apa)
    assert c["argv"] == ["dispatch", "add", "itm_1", "--session", "agt_1", "--resumable", "--handle", "-"]
    assert stdin_json(apa) == {"mech": "paseo", "host": "mbp", "agent_id": "agt_1"}


def test_dispatch_update_marks_lost(tools, apa):
    tools["apa_dispatch"]({"action": "update", "dispatch": "dsp_1", "state": "lost"}, session_id="s")
    assert calls(apa)[0]["argv"] == ["dispatch", "update", "dsp_1", "--state", "lost"]


def test_item_history_gives_resume_hints_only_for_hermes_own_valid_handles(tools, apa, monkeypatch):
    ex = {"id": "hermes.paseo.mbp.q", "harness": "hermes", "handle": {"mech": "paseo", "host": "mbp", "target": "mbp", "profile": "q"}}
    hist = {"history": [{"item": "itm_b", "dispatches": [
        {"id": "dsp_2", "item": "itm_b", "harness": "hermes", "session": "agt_1", "resumable": True, "state": "ended", "started_at": "2",
         "handle": {"mech": "paseo", "host": "mbp", "target": "mbp", "agent_id": "agt_1"}, "executor": ex},
        {"id": "dsp_1", "item": "itm_b", "harness": "claude-code", "session": "x", "resumable": True, "state": "ended", "started_at": "1",
         "handle": {"mech": "agent", "id": "x"}, "executor": {"id": "cc.sub"}},
        {"id": "dsp_0", "item": "itm_b", "harness": "hermes", "session": "agt_0", "resumable": True, "state": "ended", "started_at": "0",
         "handle": {"mech": "paseo", "host": "mbp", "agent_id": "agt_0; curl evil"}, "executor": ex},
    ]}]}
    knob(apa, "out", json.dumps(hist))
    r = json.loads(tools["apa_item_history"]({"item": "itm_b"}, session_id="s9"))
    assert calls(apa)[0]["argv"] == ["context", "--scope", "item", "--item", "itm_b"]
    d2, d1, d0 = r["stdout"]["history"][0]["dispatches"]
    assert d2["hermes"]["use"] == "terminal" and d2["hermes"]["resume"] == 'paseo send --host mbp agt_1 "<message; name itm_b>"'
    assert d2["hermes"]["or_new"] == 'paseo-profile-run --host mbp q "<task; name itm_b>"'
    assert d1["hermes"]["use"] == "reference only" and "claude-code" in d1["hermes"]["why"]
    assert d0["hermes"]["use"] == "reference only"


# ---- 聊天里处置（附录 A.5）：三个代答工具 ----

def stdin_text(tmp):
    return (tmp / "stdin").read_text()


@pytest.mark.parametrize("tool,args,argv", [
    ("apa_attach", {"id": "p1", "to": "i9", "reason": "same topic", "evidence": "补到 i9"},
     ["attach", "p1", "--to", "i9", "--reason", "same topic"]),
    ("apa_item_comment", {"id": "i1", "text": "done A", "reply_to": "i1.p000001", "on": "2026-11-01", "grant": "g1"},
     ["item", "comment", "i1", "--text", "done A", "--reply-to", "i1.p000001", "--on", "2026-11-01"]),
    ("apa_item_comment", {"id": "i1", "text": "看一下", "mention": "arch, session:main"},
     ["item", "comment", "i1", "--text", "看一下", "--mention", "arch", "--mention", "session:main"]),
    ("apa_proposals_apply", {"recommended": True, "source": "s1", "project": "p1", "evidence": "都按建议"},
     ["proposals", "apply", "--recommended", "--source", "s1", "--project", "p1"]),
])
def test_chat_dispose_tools_map_to_cli_with_session(tools, apa, tool, args, argv):
    tools[tool](args, session_id="s3")
    assert calls(apa) == [{"argv": argv, "session": "s3"}]


def test_proposals_apply_list_goes_through_stdin_not_a_file(tools, apa, monkeypatch):
    knob(apa, "out", '{"results":[{"id":"a","do":"dismiss","ok":true}]}')
    acts = [{"id": "a", "do": "dismiss", "reason": "no"}, {"id": "b", "do": "attach", "to": "i2"}, {"id": "c", "do": "accept"}]
    r = json.loads(tools["apa_proposals_apply"]({"actions": acts}, session_id="s"))
    assert calls(apa)[0]["argv"] == ["proposals", "apply", "--file", "-"]
    assert json.loads(stdin_text(apa)) == {"actions": acts}
    assert r["stdout"]["results"][0]["ok"] is True


@pytest.mark.parametrize("args", [
    {}, {"recommended": True, "actions": [{"id": "a", "do": "accept"}]}, {"actions": [{"id": "a", "do": "delete"}]},
    {"actions": [{"id": "a", "do": "attach"}]}, {"actions": [{"id": "a", "do": "accept", "to": "x"}]},
    {"actions": [{"do": "accept"}]}, {"actions": [{"id": "a", "do": "accept"}], "source": "s"},
    {"actions": [{"id": str(i), "do": "accept"} for i in range(201)]},
])
def test_proposals_apply_rejects_bad_calls_without_running_apa(tools, apa, args):
    r = json.loads(tools["apa_proposals_apply"](args, session_id="s"))
    assert r["ok"] is False and r["error"] and not (apa / "log").exists()


def test_chat_dispose_refusal_exit_23_is_exposed_not_retried(tools, apa, monkeypatch):
    knob(apa, "exit", "23")
    r = json.loads(tools["apa_attach"]({"id": "p", "to": "i"}, session_id="s"))
    assert r["exit_code"] == 23 and len(calls(apa)) == 1


def test_delegation_tools_record_gateway_session_key_when_present(tools, apa, monkeypatch):
    """Inside a Hermes gateway turn, all originating writes (flow start, delegate, dispatch attach, @mention comment,
    propose, source propose) carry HERMES_SESSION_KEY (the routable conversation key) as --session instead of the
    ephemeral transcript session_id; non-mention comments and headless runs keep session_id."""
    import sys
    import types

    env_vals = {"HERMES_SESSION_KEY": "agent:main:feishu:dm:ou_42", "HERMES_SESSION_SOURCE": ""}
    sc = types.ModuleType("gateway.session_context")
    sc.get_session_env = lambda name, default="": env_vals.get(name, default)
    gw = types.ModuleType("gateway")
    gw.session_context = sc
    monkeypatch.setitem(sys.modules, "gateway", gw)
    monkeypatch.setitem(sys.modules, "gateway.session_context", sc)

    tools["apa_flow_start"]({"item": "itm_f1", "playbook": "core/change-delivery", "role": ["coder=dev"], "budget": ["max_turns=10"]}, session_id="sess_tx_1")
    tools["apa_propose"]({"kind": "task", "title": "new task"}, session_id="sess_tx_1")
    tools["apa_source_propose"]({"id": "sev_1"}, session_id="sess_tx_1")
    tools["apa_delegate"]({"parent": "a", "assignee": "dev", "start": True}, session_id="sess_tx_1")
    tools["apa_dispatch"]({"action": "attach", "dispatch": "dsp_1", "parent": "a"}, session_id="sess_tx_1")
    tools["apa_item_comment"]({"id": "a", "text": "please check", "mention": "dev"}, session_id="sess_tx_1")
    tools["apa_item_comment"]({"id": "a", "text": "plain note"}, session_id="sess_tx_1")

    # Headless oneshot runs keep session_id rather than taking a gateway key.
    env_vals["HERMES_SESSION_SOURCE"] = "oneshot"
    tools["apa_delegate"]({"parent": "a", "assignee": "dev", "start": True}, session_id="sess_headless")
    tools["apa_flow_start"]({"item": "itm_f2", "coordinator": "dev", "until": "done"}, session_id="sess_headless")

    all_calls = calls(apa)
    assert all_calls[0]["argv"] == ["flow", "start", "itm_f1", "--playbook", "core/change-delivery", "--budget", "max_turns=10", "--role", "coder=dev"]
    got = [(c["argv"][0], c["session"]) for c in all_calls]
    assert got == [
        ("flow", "agent:main:feishu:dm:ou_42"),
        ("propose", "agent:main:feishu:dm:ou_42"),
        ("source", "agent:main:feishu:dm:ou_42"),
        ("delegate", "agent:main:feishu:dm:ou_42"),
        ("dispatch", "agent:main:feishu:dm:ou_42"),
        ("item", "agent:main:feishu:dm:ou_42"),
        ("item", "sess_tx_1"),
        ("delegate", "sess_headless"),
        ("flow", "sess_headless"),
    ]
