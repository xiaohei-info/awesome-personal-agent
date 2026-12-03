"""APA receipt plugin for Hermes: after a terminal call that dispatches to an external executor it records the dispatch
(`apa dispatch add`, design §6.17) and forwards its result as `apa report`. No decisions here: the kernel decides what a
dispatch or a report means and which item it belongs to.

The paseo commands Hermes knows (tools/dispatch.py) record a dispatch: on the delegated item the call names, or, naming
none, unattached under its executor (the kernel then reminds the session every turn until the model attaches it).
`paseo wait <id>` / `paseo logs <id>` report by the session handle, and the kernel finds the item from the dispatch
record. Hermes' own sub-agents (delegate_task) are not captured: the standing instructions tell the parent and the
sub-agent to record tracked work themselves with the APA tools. `apa` itself is never captured. Everything runs
detached and prints nothing, so the model never sees it; any failure is swallowed and never reaches Hermes.

`done` carries result evidence (PR, commit, branch or link) taken from the executor's output when there is any;
without it the summary is the result (the kernel accepts it on a delegated item). The exit code of `apa report` is watched off the hook thread: every failure goes to a
plugin-local log (command, item id, exit code, reason; no credentials, no conversation text). Exit 7 (kernel
unreachable) keeps the request and its idempotency key and re-sends it at later hooks until the kernel answers
(success, or a refusal which is only logged); it is given up after MAX_RESENDS tries. Once sent successfully it is never sent again.
"""
import hashlib
import json
import os
import pathlib
import re
import shlex
import subprocess
import threading
import time

from ..tools import dispatch, session

SUMMARY_MAX = 2000

PR_URL = re.compile(r"https?://[^\s)>\]]+/pull/\d+")
PR_REF = re.compile(r"\bPR\s*(#\d+)", re.I)
COMMIT = re.compile(r"\bcommit\s+`?((?=[0-9a-f]*\d)[0-9a-f]{7,40})\b", re.I)  # needs a digit: "commit decade" is prose
# a branch only when it is recognisably a ref: quoted, after "branch:" / "branch named", or containing "/"
BRANCH = re.compile(r"\bbranch\s*(?::\s*|named\s+|\s)(?:[`'\"]([\w./-]+)[`'\"]|(?:(?<=:\s)|(?<=named\s))([\w][\w./-]*)|([\w.-]+/[\w./-]*))", re.I)
LINK = re.compile(r"https?://[^\s)>\]]+")
UNREACHABLE = 7
MAX_RESENDS = 5  # hooks that may find the kernel still down before the request is given up
MAX_PENDING = 50
RUN_TIMEOUT = 60  # off the hook thread; only bounds a hung apa

_lock = threading.Lock()
_pending = []  # (item, args, env, attempts) kept after exit 7 until the kernel answers; in memory: lost when Hermes exits
_sent = set()  # (session, "done"): a later wait or logs call on the same finished session repeats the same result


def _evidence(text):
    ev = {}
    m = PR_URL.search(text) or PR_REF.search(text)
    if m:
        ev["--pr"] = m.group(m.lastindex or 0)
    m = COMMIT.search(text)
    if m:
        ev["--commit"] = m.group(1)
    m = BRANCH.search(text)
    if m:
        ev["--branch"] = next(g for g in m.groups() if g).rstrip(".")
    links = [u for u in LINK.findall(text) if not PR_URL.fullmatch(u)]
    if links:
        ev["--link"] = links[0]
    return ev


def _log(item, args, code, reason, env=None):
    """One line: command (no summary text), item id, exit code, reason. The path comes from the environment the call was
    made with (env), not from whatever the process has when a detached thread gets here."""
    env = env if env is not None else os.environ
    rest = list(args[1:])
    while rest[:1] and rest[0] in ("--as", "--session"):  # the global flags say who, the log says what
        rest = rest[2:]
    cmd = " ".join([*args[:1], *rest[:4]])
    path = env.get("APA_RECEIPT_LOG") or str(pathlib.Path(env.get("APA_HOME") or pathlib.Path.home() / ".apa") / "hermes-receipt.log")
    try:
        pathlib.Path(path).parent.mkdir(parents=True, exist_ok=True)
        with open(path, "a") as f:
            f.write(f"{time.strftime('%Y-%m-%dT%H:%M:%S')} cmd={cmd!r} item={item} exit={code} reason={reason}\n")
    except OSError:
        pass


def _run(item, args, env, attempts, stdin=None, after=None):
    """One `apa` call off the hook thread. after(stdout) runs on success (a dispatch id to remember)."""
    try:
        p = subprocess.run(args, env=env, input=stdin, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                           timeout=RUN_TIMEOUT, start_new_session=True, text=True)
        code = p.returncode
        reason = "kernel unreachable" if code == UNREACHABLE else "rejected by kernel"
    except subprocess.TimeoutExpired:
        code, reason = "-", "apa timed out"
    except OSError as e:
        code, reason = "-", f"cannot run apa: {e.__class__.__name__}"
    if code == 0:
        if after:
            try:
                after(p.stdout)
            except Exception:
                pass
        return
    if code == UNREACHABLE:
        with _lock:
            keep = attempts < MAX_RESENDS and len(_pending) < MAX_PENDING
            if keep:
                _pending.append((item, args, env, attempts + 1, stdin, after))
        if not keep:
            _log(item, args, code, reason + " (gave up)", env)
        elif attempts == 0:  # logged once, not on every failed re-send
            _log(item, args, code, reason + " (kept, re-sent at later hooks until the kernel answers)", env)
        return
    _log(item, args, code, reason + (" (re-send)" if attempts else ""), env)


def _spawn(item, args, env, attempts=0, stdin=None, after=None):
    threading.Thread(target=_run, args=(item, args, env, attempts, stdin, after), daemon=True).start()


def _sequence(calls):
    """Run several `apa` calls in order on one background thread (a dispatch is recorded before its report)."""
    def go():
        for c in calls:
            _run(*c)
    threading.Thread(target=go, daemon=True).start()


def _resend():
    with _lock:
        todo, _pending[:] = list(_pending), []
    for item, args, env, attempts, stdin, after in todo:
        _spawn(item, args, env, attempts, stdin, after)  # same args, so the same idempotency key


def _env():
    """The environment the call is made with (and its log path is read from): this process's, unchanged."""
    return dict(os.environ)


def _dispatch_calls(tool_name, args, result, session_id):
    """`apa dispatch add` / `update --state lost` calls for a dispatching terminal call (tools/dispatch.py decides what it is)."""
    out = []
    for rec in dispatch.capture(tool_name, args, result, session_id):
        if "lost" in rec:
            argv = session.argv(["dispatch", "update", "--session", rec["lost"], "--state", "lost"], session_id)
            out.append((rec["lost"], argv, _env(), 0, None, None))
            continue
        item = rec.get("item")
        key = "hermes-dispatch-" + hashlib.sha1(json.dumps({**rec, "by": session_id}, sort_keys=True).encode()).hexdigest()[:16]
        argv = session.argv(["dispatch", "add", *([item] if item else []), "--idempotency-key", key], session_id)
        for flag in ("session", "cwd", "assignee"):
            if rec.get(flag):
                argv += ["--" + flag, rec[flag]]
        if rec.get("executor"):
            argv += ["--executor", json.dumps(rec["executor"], sort_keys=True)]
        if rec.get("resumable"):
            argv.append("--resumable")
        argv += ["--handle", "-"]
        out.append((item or rec.get("session"), argv, _env(), 0, json.dumps(rec["handle"]), None))
    return out


def _report(agent, summary, session_id):
    """Report `done` to the dispatch with that session handle; the kernel finds the item from the dispatch record."""
    if (agent, "done") in _sent:
        return
    _sent.add((agent, "done"))
    summary = (summary or "").strip()[-SUMMARY_MAX:]
    key = "hermes-receipt-" + hashlib.sha1(f"{agent}|done|{summary}".encode()).hexdigest()[:16]
    args = session.argv(["report", "--session", agent, "--outcome", "done", "--idempotency-key", key], session_id)
    if summary:
        args += ["--summary", summary]
    for k, v in _evidence(summary).items():
        args += [k, v]
    _spawn(agent, args, _env())


def _terminal(args, result, session_id):
    command = args.get("command") or ""
    try:
        first = os.path.basename(shlex.split(command)[0])
    except (ValueError, IndexError):
        return
    if first == "apa":
        return
    calls = _dispatch_calls("terminal", args, result, session_id)
    if calls:
        _sequence(calls)
    for agent, output, ok in dispatch.completions("terminal", args, result):
        if ok:  # a wait that timed out or failed says nothing about the work
            _report(agent, output, session_id)


def post_tool_call(tool_name="", args=None, result=None, session_id="", **_):
    try:
        _resend()
        args = args if isinstance(args, dict) else {}
        if tool_name == "terminal":
            _terminal(args, result, session_id)
    except Exception:
        pass  # fail open: a receipt problem must never reach the conversation


def register(ctx):
    ctx.register_hook("post_tool_call", post_tool_call)
