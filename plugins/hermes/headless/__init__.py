"""APA headless plugin for Hermes: declares how the kernel runs `hermes chat -q --oneshot` and submits that declaration.

The declaration is data (declaration.json) plus whether apa-wake can wake the main session here, as apa-wake's own
readiness.py judges it. The kernel executes it; this plugin only hands it over via `apa declare`: when the model calls
`apa_declare_headless`, and once each time the gateway starts. The kernel drops a submission equal to the latest one,
so an unchanged declaration never asks the owner again.

The declared command runs `hermes chat` through run.py, a thin wrapper: it marks the session as APA's own background run
(capture leaves it out) and, after the client exits, writes this run's token usage into the run directory. The usage
comes from _record_usage, which sums every model call per Hermes session under Hermes' home; run.py takes the
increment of one run. No identity, run context or directory reaches the gateway through the environment (design §11.5).
"""
import importlib.util
import json
import logging
import os
import pathlib
import shutil
import subprocess
import sys
import threading
import time

HERE = pathlib.Path(__file__).resolve().parent
TIMEOUT_SECS = 30
GATEWAY_WAIT_SECS = 120  # how long the start-up sync waits for the gateway to publish its injector
GATEWAY_POLL_SECS = 2
RETRY_SECS = (10, 60, 300)  # start-up sync retries while the kernel is unreachable

log = logging.getLogger("apa.headless")


def _load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


session = _load("apa_session", HERE.parent / "tools" / "session.py")
readiness = _load("apa_wake_readiness", HERE.parent / "wake" / "readiness.py")


def declaration():
    """declaration.json plus main_session from apa-wake's readiness. Executors are not declared: Hermes registers them
    when it first delegates (design §6.17). It only says what this Agent can do; which one to use is the owner's
    choice in Web. With anything missing, wake is false and wake_missing says what (shown on the Agent card)."""
    body = json.loads((HERE / "declaration.json").read_text())
    body["headless"]["command"] = run_command(body["headless"]["command"])
    body["headless"]["check"] = {"command": check_command()}
    gaps = readiness.current()
    body["main_session"] = {"wake": True} if not gaps else {"wake_missing": readiness.missing(gaps)}
    return body


def check_command():
    """headless.check (design §6.17): this Python running tools/check.py on the handle of a dispatch Hermes recorded,
    with the paseo Hermes itself finds, so the kernel's PATH does not matter. Exit codes as in dispatch.check."""
    paseo = shutil.which("paseo")
    return [sys.executable, str(_tools_dir() / "check.py"), *(["--paseo", paseo] if paseo else []), "{handle}"]


def run_command(hermes):
    """headless.command: this Python running run.py (by the apa-headless link, like check_command) with Hermes' state
    directory, the run directory and then the `hermes chat` command; the kernel appends output, access and resume flags,
    which run.py passes on to Hermes unchanged."""
    return [sys.executable, str(_plugin_dir("apa-headless", HERE) / "run.py"), "--state", str(session.state_dir()),
            "--run-dir", "{run_dir}", "--", *hermes]


def _tools_dir():
    return _plugin_dir("apa-tools", HERE.parent / "tools")


def _plugin_dir(link, real):
    """A plugin directory by the link Hermes loads it from (<plugins>/<link> beside this plugin's own link), not resolved:
    update.sh re-points the links at each version's directory, so the declaration stays the same across upgrades and
    the owner is not asked again. Without that link (run from a checkout or a release directory) the real directory."""
    linked = pathlib.Path(os.path.abspath(__file__)).parent.parent / link
    return linked if linked.resolve() == real else real


def _declare(args, session_id=None, **_):
    try:
        body = declaration()
    except (OSError, ValueError) as e:
        return json.dumps({"ok": False, "error": str(e)})
    try:
        p = subprocess.run(session.argv(["declare", "-"], session_id), input=json.dumps(body),
                           capture_output=True, text=True, timeout=TIMEOUT_SECS)
    except (OSError, subprocess.SubprocessError) as e:
        return json.dumps({"ok": False, "error": f"cannot run apa: {type(e).__name__}: {e}"})
    return json.dumps({"exit_code": p.returncode, "ok": p.returncode == 0, "stdout": p.stdout.strip(), "stderr": p.stderr.strip()})


_in_gateway = readiness.in_gateway  # once true every plugin is loaded and readiness is what the gateway really has


UNREACHABLE = 7  # apa exit code: kernel unreachable (kernel/domain ExitUnreachable)


def _sync(sleep=time.sleep):
    """Submit the declaration once the gateway is up. shortcut: only at gateway start-up; a later change of
    allow_gateway_injection waits for the next restart or an apa_declare_headless call. Upgrade: sync again
    from apa-wake's failure path when waking must follow live config changes."""
    for _ in range(GATEWAY_WAIT_SECS // GATEWAY_POLL_SECS):
        if _in_gateway():
            break
        sleep(GATEWAY_POLL_SECS)
    else:
        return None
    out = {}
    for wait in (0, *RETRY_SECS):
        sleep(wait)
        out = json.loads(_declare({}))
        if out.get("ok") or out.get("exit_code") != UNREACHABLE:
            break
    (log.info if out.get("ok") else log.warning)("apa-headless: start-up declaration sync: %s", out)
    return out


USAGE_KEYS = (("input_tokens", "prompt_tokens"), ("output_tokens", "output_tokens"),  # prompt_tokens includes cache reads and writes
              ("cache_read_tokens", "cache_read_tokens"), ("cache_write_tokens", "cache_write_tokens"))
_usage_lock = threading.Lock()  # a session's calls can report from several threads


def usage_file(state, session_id):
    """<state>/usage/<session id>.json: every model call of that Hermes session, summed (run.py reads it)."""
    return pathlib.Path(state) / "usage" / f"{session_id}.json"


def _record_usage(usage=None, model=None, session_id="", **_):
    """post_api_request: add this model call to its session's total. Summed per call because Hermes' session counters,
    and so the tokens on its result line, carry earlier runs over on a resume; run.py takes the increment of one run.
    Every session is counted (which one is a run is not known here, and need not be); a failure never reaches the
    conversation."""
    if not usage or not session_id:
        return
    try:
        path = usage_file(session.state_dir(), session_id)
        with _usage_lock:
            try:
                total = json.loads(path.read_text())
            except (OSError, ValueError):
                total = {}
            for key, source in USAGE_KEYS:
                total[key] = total.get(key, 0) + int(usage.get(source) or 0)
            if model:
                total["model"] = str(model)
            path.parent.mkdir(parents=True, exist_ok=True)
            tmp = path.with_name(path.name + ".tmp")
            tmp.write_text(json.dumps(total))
            os.replace(tmp, path)
    except Exception as e:
        log.warning("apa-headless: cannot record session usage: %s", type(e).__name__)


def register(ctx):
    ctx.register_hook("post_api_request", _record_usage)
    desc = "Submit this host's headless-run declaration to the ledger (apa declare); it takes effect after the owner confirms in Web."
    ctx.register_tool(name="apa_declare_headless", toolset="apa", description=desc, handler=_declare,
                      schema={"name": "apa_declare_headless", "description": desc,
                              "parameters": {"type": "object", "properties": {}, "required": []}})
    threading.Thread(target=_sync, daemon=True, name="apa-headless-sync").start()
