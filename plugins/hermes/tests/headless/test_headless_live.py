"""Live gate: a real `hermes chat --oneshot` run built from declaration.json exactly as the kernel builds it
(command + output + access + resume), through apa-headless' run wrapper (run.py) as the submitted declaration has it,
with the real `apa` binary from this repo, the real tools plugin and the Agent's own key (`apa login --as hermes`).

Only the kernel HTTP endpoint is a stand-in: it records each request (path, Authorization, X-APA-Session, body).
Needs a configured Hermes (model + credentials in $HERMES_HOME) and Go; skips otherwise unless APA_REQUIRE_LIVE=1.
The temp HERMES_HOME is a copy of config.yaml with our plugins enabled; .env/auth.json are symlinked, never copied.
"""
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

import pytest
import yaml

import live_setup
from headless_helpers import HEADLESS, ROOT, kernel_argv

REAL_HOME = pathlib.Path(os.environ.get("HERMES_HOME", pathlib.Path.home() / ".hermes"))
REQUIRE_LIVE = os.environ.get("APA_REQUIRE_LIVE") == "1"
EXPECTED_TERMINAL_MARKER = "MARK_NO_IDENTITY"  # nothing puts a key, address, run or session into a run's terminal any more


def _problem():
    if not shutil.which("hermes") or not shutil.which("go"):
        return "needs hermes and go on PATH"
    if not (REAL_HOME / "config.yaml").exists():
        return f"no configured Hermes at {REAL_HOME}"
    return None


_PROBLEM = _problem()
if _PROBLEM and REQUIRE_LIVE:
    pytest.fail("live gate required (APA_REQUIRE_LIVE=1) but cannot run: " + _PROBLEM, pytrace=False)
pytestmark = pytest.mark.skipif(bool(_PROBLEM), reason=_PROBLEM or "")


@pytest.fixture(scope="module")
def apa_bin():
    d = tempfile.mkdtemp()
    out = os.path.join(d, "apa")
    subprocess.run(["go", "build", "-o", out, "./cli/apa"], cwd=ROOT, check=True)
    yield out
    shutil.rmtree(d, ignore_errors=True)


@pytest.fixture
def kernel():
    state = {"log": [], "replies": {"/delegations": {"id": "child1"}}}

    class H(BaseHTTPRequestHandler):
        def _serve(self):
            n = int(self.headers.get("Content-Length") or 0)
            body = json.loads(self.rfile.read(n) or b"null")
            state["log"].append({"path": self.path, "auth": self.headers.get("Authorization"),
                                 "session": self.headers.get("X-APA-Session"), "body": body})
            data = json.dumps(next((v for k, v in state["replies"].items() if self.path.split("?")[0].endswith(k)),
                                   {"ok": True})).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        do_GET = do_POST = _serve

        def log_message(self, *a):
            pass

    srv = HTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    state["url"] = f"http://127.0.0.1:{srv.server_port}"
    yield state
    srv.shutdown()


def _transcript(argv, rc, lines):
    """APA_LIVE_TRANSCRIPT=<file>: append argv, exit code and the stream-json result line for a reviewer without Hermes."""
    path = os.environ.get("APA_LIVE_TRANSCRIPT")
    if path:
        with open(path, "a") as f:
            f.write(json.dumps({"argv": argv, "exit": rc, "last_stdout_line": lines[-1] if lines else None}, ensure_ascii=False) + "\n")


@pytest.fixture
def run_hermes(apa_bin, kernel):
    home = pathlib.Path(tempfile.mkdtemp())
    (home / "plugins").mkdir()
    for p in (REAL_HOME / "plugins").iterdir():
        if not p.name.startswith("apa-"):
            (home / "plugins" / p.name).symlink_to(p)
    (home / "plugins" / "apa-tools").symlink_to(ROOT / "plugins" / "hermes" / "tools")
    (home / "plugins" / "apa-headless").symlink_to(HEADLESS)
    for name in (".env", "auth.json"):
        if (REAL_HOME / name).exists():
            (home / name).symlink_to(REAL_HOME / name)
    cfg = yaml.safe_load((REAL_HOME / "config.yaml").read_text())
    (home / "config.yaml").write_text(live_setup.config("apa-tools", "apa-headless", apa_bin=apa_bin, base=cfg))
    work = home / "run_dir"
    work.mkdir()
    live_setup.write_key(home / "apahome", kernel["url"], "agent-token-xyz")
    env = live_setup.env(HERMES_HOME=home, APA_HOME=home / "apahome")
    decl = json.loads((HEADLESS / "declaration.json").read_text())

    def run(prompt, tier="edit", session_id=None):
        argv = [sys.executable, str(HEADLESS / "run.py"), "--state", str(home / "apa-state"), "--run-dir", str(work), "--",
                *kernel_argv(decl, prompt, tier, session_id)]
        p = subprocess.run(argv, cwd=work, env=env, capture_output=True, text=True, timeout=280)
        lines = p.stdout.strip().splitlines()
        _transcript(argv, p.returncode, lines)
        return p.returncode, json.loads(lines[-1]), p.stdout

    run.work, run.state = work, home / "apa-state"
    yield run
    shutil.rmtree(home, ignore_errors=True)


def test_flow_bg_main_session_and_resume_headless_run_delegates_asks_and_resumes_same_session(run_hermes, kernel):
    rc, result, _ = run_hermes(
        "You are a background runner. Do these in order, using tools, no questions back: "
        "1) call apa_delegate with parent=P1 assignee=hermes.subagent title=fix. "
        "2) call apa_ask with id=P1 question='Renew?' option=['yes=Renew','no=Lapse'] resume_note='continue after answer'. "
        "3) finish with one line saying done.")
    # the kernel reads the LAST stdout line for the session id and exit code
    assert rc == 0 and result["type"] == "result" and result["session_id"] and result["exit_code"] == 0
    sid = result["session_id"]
    by_path = {r["path"]: r for r in kernel["log"]}
    # ACT-BGM-04: the Agent's own key and the Hermes session id reach the delegate call
    assert by_path["/v1/delegations"]["auth"] == "Bearer agent-token-xyz"
    assert by_path["/v1/delegations"]["session"] == sid
    assert by_path["/v1/delegations"]["body"]["assignee"] == "hermes.subagent"
    # ACT-RES-01: the runner submits the decision request with resume_note, then ends (process exited rc 0)
    ask = by_path["/v1/items/P1/ask"]["body"]
    assert ask["ask"]["question"] == "Renew?" and ask["ask"]["resume_note"] == "continue after answer"
    # the wrapper marked the session as APA's own run and wrote this run's usage into the run directory
    assert (run_hermes.state / "headless" / sid).exists()
    usage = json.loads((run_hermes.work / "usage.json").read_text())
    assert usage["input_tokens"] > 0 and usage["model"]

    # ACT-RES-02: --resume keeps the same session and the runner still remembers the earlier turn
    _transcript(["kernel_request_log"], 0, [json.dumps([{**r, "auth": "<redacted>" if r["auth"] else None} for r in kernel["log"]])])
    kernel["log"].clear()
    rc2, result2, _ = run_hermes(
        "The owner answered yes. Call apa_report with id=child1 outcome=done summary=ok, then reply with the parent item id you used earlier.",
        session_id=sid)
    assert rc2 == 0 and result2["session_id"] == sid and "P1" in result2["text"]
    (rep,) = [r for r in kernel["log"] if r["path"] == "/v1/items/child1/report"]
    _transcript(["kernel_request_log"], 0, [json.dumps([{**r, "auth": "<redacted>" if r["auth"] else None} for r in kernel["log"]])])
    assert rep["session"] == sid and rep["auth"] == "Bearer agent-token-xyz" and rep["body"]["outcome"] == "done"


def test_unknown_session_fails_with_exit_1_and_an_error_result(run_hermes):
    rc, result, _ = run_hermes("x", session_id="no-such-session")
    assert rc == 1 and result["exit_code"] == 1 and "No session found" in result["error"]


def test_read_tier_has_no_terminal_or_file_tools(run_hermes):
    rc, result, _ = run_hermes("Try to run the shell command `echo hi` with a terminal tool. If you have no terminal tool, reply exactly NO_TERMINAL.", tier="read")
    assert rc == 0 and "NO_TERMINAL" in result["text"]


def test_terminal_of_a_run_carries_no_apa_identity(run_hermes):
    """Acceptance R6: a run's terminal has no APA key, address, run or session variable (only the owner's static
    APA_AGENT name may be there). Asserts the marker the shell really printed."""
    rc, result, _ = run_hermes(
        "Use the terminal tool exactly once with this command and nothing else: "
        "sh -c 'if env | grep -E \"^APA_(URL|TOKEN|RUN|SESSION|HARNESS|PROJECT)\" >/dev/null; then echo MARK_IDENTITY_VISIBLE; else echo MARK_NO_IDENTITY; fi'. "
        "Then reply with only the marker word it printed.")
    assert rc == 0
    seen = [m for m in ("MARK_IDENTITY_VISIBLE", "MARK_NO_IDENTITY") if m in result["text"]]
    assert seen == [EXPECTED_TERMINAL_MARKER], result["text"]
