"""Unit tests: the receipt hooks against a stand-in `apa` executable (test boundary only)."""
import json
import os
import pathlib
import stat
import time

import pytest

import pkg

ITEM = "itm_0a1b2c3d4e5f"


def load_receipt():
    """The plugin's receipt part, from a fresh import of the whole plugin."""
    return pkg.load().receipt


class Ctx:
    def __init__(self):
        self.hooks = {}

    def register_hook(self, name, cb):
        self.hooks[name] = cb


# Logs beside itself (the plugin hands apa a minimal environment, so no test variable gets through): log, log.as and
# log.env (the environment variable names the call carried).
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
echo "model must never see this"
# exit codes queued in log.codes are consumed one per call
if [ -s "$D/log.codes" ]; then c=$(head -n1 "$D/log.codes"); tail -n +2 "$D/log.codes" > "$D/log.codes.t"; mv "$D/log.codes.t" "$D/log.codes"; exit $c; fi
exit 0
"""


@pytest.fixture
def apa(tmp_path, monkeypatch, settings):
    p = tmp_path / "apa"
    p.write_text(FAKE)
    p.chmod(p.stat().st_mode | stat.S_IEXEC)
    settings.apa_bin(p)
    return tmp_path


OTHER = "itm_ffee00112233"


@pytest.fixture
def hooks():
    ctx = Ctx()
    load_receipt().register(ctx)
    return ctx.hooks


def all_calls(tmp, n, wait=5, keep=lambda c: True):
    """The `apa` calls the detached processes made (they run asynchronously)."""
    log = tmp / "log"
    read = lambda: [c for c in (json.loads(l) for l in log.read_text().splitlines()) if keep(c)] if log.exists() else []
    end = time.time() + wait
    while time.time() < end:
        if len(read()) >= n:
            time.sleep(0.2)  # a surplus call would show up now
            return read()
        time.sleep(0.05)
    return read()


def calls(tmp, n, wait=5):
    """The reports (dispatch records are checked separately)."""
    return all_calls(tmp, n, wait, keep=lambda c: c["argv"][0] == "report")


def dispatches(tmp, n, wait=5):
    return all_calls(tmp, n, wait, keep=lambda c: c["argv"][0] == "dispatch")


def flag(argv, name):
    return argv[argv.index(name) + 1]


def wait(hooks, agent, output="", ok=True, session_id="s"):
    """A `paseo wait <agent>` terminal call: the only call that brings a result back."""
    return hooks["post_tool_call"](tool_name="terminal", session_id=session_id, args={"command": f"paseo wait {agent}"},
                                   result=json.dumps({"output": output, "exit_code": 0 if ok else 1, "error": None if ok else "failed"}))


def poke(hooks):
    """A hook call that records nothing itself (it only re-sends what is pending)."""
    hooks["post_tool_call"](tool_name="read_file", session_id="s", args={"path": "x"}, result="{}")


def test_registers_only_post_tool_call(hooks):
    assert set(hooks) == {"post_tool_call"}  # no subagent_stop: Hermes' own sub-agents record their work themselves


def test_delegate_task_is_never_captured(apa, hooks):
    result = json.dumps({"results": [{"task_index": 0, "status": "completed", "summary": "PR #12 opened"},
                                     {"task_index": 1, "status": "failed", "error": "tests red", "summary": None}]})
    for args in ({"tasks": [{"goal": f"fix it\n\nLedger item: {ITEM}"}, {"goal": f"other {OTHER}"}]}, {"goal": f"go {ITEM}"},
                 {"goal": "research X"}):
        assert hooks["post_tool_call"](tool_name="delegate_task", session_id="main-1", args=args, result=result) is None
    assert all_calls(apa, 1, wait=0.5) == []  # neither a dispatch record nor a report


def test_receipt_report_names_the_hermes_key(apa, hooks):
    wait(hooks, "agt_1", "ok")
    assert len(calls(apa, 1)) == 1
    assert set((apa / "log.as").read_text().split()) == {"hermes"}


def test_no_paseo_session_means_no_report(apa, hooks):
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": "codex exec 'no id here'"},
                            result=json.dumps({"output": "x", "exit_code": 0}))
    assert all_calls(apa, 1, wait=0.5) == []


def test_other_tools_and_other_programs_are_never_captured(apa, hooks):
    hooks["post_tool_call"](tool_name="read_file", session_id="s", args={"path": f"/tmp/{ITEM}"}, result="{}")
    # the parent's own apa call, a command that only names an item, and a program Hermes does not delegate with
    for cmd in (f"apa delegate --parent {ITEM}", "ls itm_0000aaaa1111", f"codex exec 'x {ITEM}'"):
        hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": cmd},
                                result=json.dumps({"output": "x", "exit_code": 0}))
    assert all_calls(apa, 1, wait=0.5) == []


def test_paseo_waiter_reports_by_the_session_handle(apa, hooks):
    cmd = "PASEO_TASK='fix | quick' paseo wait agt_42 --timeout 10800 --json && paseo logs agt_42 --filter text --tail 1"
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": cmd},
                            result=json.dumps({"output": '{"status":"idle"}\nall green, PR #7', "exit_code": 0, "error": None}))
    (c,) = calls(apa, 1)
    assert c["argv"][:3] == ["report", "--session", "agt_42"] and flag(c["argv"], "--outcome") == "done" and flag(c["argv"], "--pr") == "#7"
    assert c["session"] == "s" and flag(c["argv"], "--idempotency-key").startswith("hermes-receipt-")


def test_a_wait_that_failed_reports_nothing(apa, hooks):
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": "paseo wait agt_42 --timeout 5"},
                            result=json.dumps({"output": "", "exit_code": 1, "error": "timed out"}))
    assert all_calls(apa, 1, wait=0.5) == []


def test_same_session_result_seen_twice_is_reported_once(apa, hooks):
    wait(hooks, "agt_42", "done, PR #3")
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": "paseo logs agt_42 --tail 1"},
                            result=json.dumps({"output": "done, PR #3", "exit_code": 0}))
    assert len(calls(apa, 2, wait=1)) == 1


def test_hook_failures_are_swallowed(apa, hooks, settings):
    settings.apa_bin("/nonexistent/apa")
    assert wait(hooks, "agt_1", "x") is None  # missing binary
    for bad in (None, "not json", 5):
        assert hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": "paseo wait agt_2"}, result=bad) is None
        assert hooks["post_tool_call"](tool_name="terminal", session_id="s", args="junk", result=bad) is None


def test_hook_returns_without_waiting_for_apa(apa, hooks, settings):
    slow = apa / "slow"
    slow.write_text("#!/bin/sh\nsleep 5\n")
    slow.chmod(slow.stat().st_mode | stat.S_IEXEC)
    settings.apa_bin(slow)
    t = time.monotonic()
    wait(hooks, "agt_1", "done")
    assert time.monotonic() - t < 1


def report_of(tmp, summary):
    ctx = Ctx()
    load_receipt().register(ctx)
    wait(ctx.hooks, "agt_1", summary)
    (c,) = calls(tmp, 1)
    return c["argv"]


@pytest.mark.parametrize("summary,flag_name,value", [
    ("opened https://github.com/o/r/pull/9", "--pr", "https://github.com/o/r/pull/9"),
    ("pushed commit 3f2a9c1d", "--commit", "3f2a9c1d"),
    ("work is on branch feat/receipt-x.", "--branch", "feat/receipt-x"),
    ("see https://example.com/report/1", "--link", "https://example.com/report/1"),
])
def test_done_carries_the_extracted_result_evidence(apa, summary, flag_name, value):
    argv = report_of(apa, summary)
    assert flag(argv, "--outcome") == "done" and flag(argv, flag_name) == value


def test_done_without_any_result_is_still_done(apa):  # the summary is the result on a delegated item
    argv = report_of(apa, "finished, everything looks good")
    assert flag(argv, "--outcome") == "done"
    assert not {"--pr", "--commit", "--branch", "--link"} & set(argv)


def receipt_log():
    """<APA_HOME>/hermes-receipt.log (conftest points APA_HOME into the test's own directory)."""
    return pathlib.Path(os.environ["APA_HOME"]) / "hermes-receipt.log"


def log_lines(tmp, n, wait=5):
    f = receipt_log()
    end = time.time() + wait
    while time.time() < end:
        if f.exists() and len(f.read_text().splitlines()) >= n:
            return f.read_text().splitlines()
        time.sleep(0.05)
    return f.read_text().splitlines() if f.exists() else []


@pytest.mark.parametrize("code", [2, 4, 23])
def test_kernel_rejection_is_logged_and_never_resent(apa, hooks, code):
    (apa / "log.codes").write_text(f"{code}\n")
    wait(hooks, "agt_1", "PR #1")
    (line,) = log_lines(apa, 1)
    assert "item=agt_1" in line and f"exit={code}" in line and "report" in line
    assert "PR #1" not in line and "TOKEN" not in line  # no conversation text
    poke(hooks)
    assert len(calls(apa, 2, wait=1)) == 1


def test_unreachable_kernel_keeps_the_request_and_resends_once_with_the_same_key(apa, hooks):
    (apa / "log.codes").write_text("7\n")
    wait(hooks, "agt_1", "PR #1")
    log_lines(apa, 1)
    wait(hooks, "agt_2", "PR #2")  # next hook
    got = calls(apa, 3)
    assert len(got) == 3
    first = [c for c in got if c["argv"][2] == "agt_1"]
    assert len(first) == 2 and flag(first[0]["argv"], "--idempotency-key") == flag(first[1]["argv"], "--idempotency-key")
    poke(hooks)
    assert len(calls(apa, 4, wait=1)) == 3  # never a second re-send


def test_resend_survives_a_still_down_kernel_and_stops_after_success(apa, hooks):
    (apa / "log.codes").write_text("7\n7\n0\n")
    wait(hooks, "agt_1", "PR #1")
    log_lines(apa, 1)
    for n in (2, 3):  # second hook: still down; third hook: kernel is back
        poke(hooks)
        assert len(calls(apa, n)) == n
    got = calls(apa, 3)
    assert len({flag(c["argv"], "--idempotency-key") for c in got}) == 1
    assert len(log_lines(apa, 1, wait=0.5)) == 1  # logged once, not per failed re-send
    poke(hooks)
    assert len(calls(apa, 4, wait=1)) == 3  # delivered once, never again


def test_resend_gives_up_after_a_bounded_number_of_tries(apa, hooks):
    (apa / "log.codes").write_text("7\n" * 50)
    wait(hooks, "agt_1", "PR #1")
    for n in range(2, 8):
        log_lines(apa, 1)
        calls(apa, n - 1)
        poke(hooks)
    time.sleep(1)
    assert len(calls(apa, 99, wait=0.5)) == 6  # 1 send + 5 re-sends
    assert "gave up" in receipt_log().read_text()


@pytest.mark.parametrize("prose", [
    "I could not create a branch because tests failed",
    "nothing changed; no branch was created",
    "see the commit decade-old notes",
    "the commit added nothing",
    "no PR yet",
])
def test_prose_mentioning_branch_commit_or_pr_carries_no_evidence(apa, prose):
    argv = report_of(apa, prose)
    assert flag(argv, "--outcome") == "done" and not {"--pr", "--commit", "--branch", "--link"} & set(argv)


@pytest.mark.parametrize("prose,value", [
    ("pushed to branch `feat-x`", "feat-x"),
    ("on branch: fix_y", "fix_y"),
    ("branch named hotfix", "hotfix"),
    ("changes are on branch agent/x1", "agent/x1"),
])
def test_recognisable_branch_forms_are_extracted(apa, prose, value):
    assert flag(report_of(apa, prose), "--branch") == value


def test_missing_binary_is_logged(apa, hooks, settings):
    settings.apa_bin("/nonexistent/apa")
    wait(hooks, "agt_1", "PR #1")
    (line,) = log_lines(apa, 1)
    assert "item=agt_1" in line and "cannot run apa" in line


# ---- 委派记录的自动捕获（§6.17）：派出时记委派（点名委派子事项的记在它上面，否则未挂事项）；认不出的工具不记 ----

def test_paseo_run_records_a_dispatch_on_the_item_it_names(apa, hooks):
    cmd = f"paseo-profile-run --host mbp team-quick 'fix login. Ledger item: {ITEM}'"
    out = "AGENT ID      STATUS   PROVIDER  CWD        TITLE\nagt_42        idle     codex     /w/app     fix login\n"
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": cmd}, result=json.dumps({"output": out, "exit_code": 0}))
    (d,) = dispatches(apa, 1)
    a = d["argv"]
    assert a[2] == ITEM and flag(a, "--session") == "agt_42" and "--resumable" in a and flag(a, "--idempotency-key").startswith("hermes-dispatch-")
    # the kernel decides: a delegated item takes the record, any other item is only a hint on an unattached one
    assert flag(a, "--assignee") == "hermes.paseo.mbp.team-quick" and json.loads(flag(a, "--executor"))["handle"]["profile"] == "team-quick"
    assert (apa / "log.as").read_text().split() == ["hermes"]
    assert calls(apa, 1, wait=0.5) == []  # a dispatch is not a result


def test_paseo_run_naming_no_item_is_recorded_unattached(apa, hooks):
    out = json.dumps({"agentId": "agt_7", "status": "running"})
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": "paseo run --no-wait --provider codex 'compare libs'"},
                            result=json.dumps({"output": out, "exit_code": 0}))
    (d,) = dispatches(apa, 1)
    assert d["argv"][2] == "--idempotency-key" and flag(d["argv"], "--assignee").startswith("hermes.paseo.") and flag(d["argv"], "--session") == "agt_7"


def test_paseo_run_json_wrapped_in_other_output_still_gives_the_session(apa, hooks):
    # measured 2026-11-30: `OUT=$(paseo run --json ...); echo "$OUT"; echo id=...` prints the JSON between other lines;
    # the session was missed, so the record had nothing the kernel could check and stayed "running"
    cmd = "OUT=$($HOME/.local/bin/paseo run --json --provider pi/newapi/claude-sonnet-5-5 --cwd $HOME 'smoke'); echo \"$OUT\""
    out = 'nvm_cli=0.18.1\nCreated workspace wks_1 - me\n{\n  "agentId": "9ee471ae-90cf-4a2b-a653-1203b687fbbb",\n  "status": "completed"\n}\nid=9ee471ae\n  "Model": "x",\n'
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": cmd}, result=json.dumps({"output": out, "exit_code": 0}))
    (d,) = dispatches(apa, 1)
    assert flag(d["argv"], "--session") == "9ee471ae-90cf-4a2b-a653-1203b687fbbb" and "--resumable" in d["argv"]


def test_paseo_send_continues_by_session_and_lost_marks_it(apa, hooks):
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": f"paseo send --host mbp agt_42 'review comment for {ITEM}'"},
                            result=json.dumps({"output": "sent", "exit_code": 0}))
    (d,) = dispatches(apa, 1)
    assert d["argv"][2] == "--idempotency-key" and flag(d["argv"], "--session") == "agt_42" and "--resumable" in d["argv"]
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": f"paseo send agt_42 'again {ITEM}'"},
                            result=json.dumps({"output": "", "exit_code": 1, "error": "Agent agt_42 not found"}))
    got = dispatches(apa, 2)
    assert got[1]["argv"] == ["dispatch", "update", "--session", "agt_42", "--state", "lost"]


def test_unrecognised_tools_record_nothing(apa, hooks):
    hooks["post_tool_call"](tool_name="terminal", session_id="s", args={"command": f"codex exec 'x {ITEM}'"},
                            result=json.dumps({"output": "ok", "exit_code": 0}))
    hooks["post_tool_call"](tool_name="web_search", session_id="s", args={"query": ITEM}, result="{}")
    assert all_calls(apa, 1, wait=0.5) == []
