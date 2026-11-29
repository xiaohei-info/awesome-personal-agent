"""APA wake plugin for Hermes (gateway only): claims `class: wake` deliveries and opens a turn in the real main session.

No judgment here (design §13.6, appendix A.1): the kernel decides which run wakes whom and what the run may do.
The plugin only
  1. claims a wake delivery (GET /deliveries/next) with its own worker/delegate token (APA_TOKEN),
  2. swaps the run id for a short-lived run credential (POST /runs/{id}/credential),
  3. injects a facts-only message with ctx.inject_message, then acks (or fails) the delivery,
  4. keeps the credential in memory and hands it only to `apa_wake_cli`, which runs `apa` with APA_RUN/APA_TOKEN.
The credential is never put in the message, the environment of the gateway, or other tools.

Deliveries on the same route that carry no run (class decision, reminder, brief or health: the kernel's proactive reminders and
scheduled-task outputs routed to the main session, design §7.4) are notices, not runs: the plugin injects their facts
(title, summary, options and link as the kernel wrote them) and acks; no credential is exchanged. The main session then acts with its
own tools as in chat. A notice whose ack was lost is not injected twice by this process (it only re-acks); across a
gateway restart the notice carries its delivery id for the Agent, and the relay rule says to relay one id once.

Explicit opt-in: the loop starts only when readiness.py finds nothing missing (APA_WAKE_SESSION_KEY names the main
session to wake, plugins.entries.apa-wake.allow_gateway_injection: true, APA_URL and APA_TOKEN). The same judgment is
what apa-headless declares, so the ledger never offers waking that would fail. Otherwise the harness stays headless-only.

Gateway only: Hermes loads this plugin in every process (gateway, dashboard, `hermes chat`, `--oneshot` runs), but only
the gateway can take the injection. The loop claims only while readiness.in_gateway() (Hermes' live gateway injector)
holds; elsewhere it never calls the kernel, so the gateway is the one claimer and kernel retries reach it.
Any failure leaves Hermes untouched: the loop logs, backs off, and the kernel retries a failed delivery.
"""
import importlib.util
import json
import logging
import os
import pathlib
import subprocess
import threading
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone

_spec = importlib.util.spec_from_file_location("apa_run_context", pathlib.Path(__file__).resolve().parents[1] / "tools" / "run_context.py")
run_context = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(run_context)
_spec = importlib.util.spec_from_file_location("apa_wake_readiness", pathlib.Path(__file__).resolve().parent / "readiness.py")
readiness = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(readiness)

log = logging.getLogger("apa.wake")

HTTP_TIMEOUT_SECS = 10
LONG_POLL_SECS = 30  # kernel caps wait at 60
CLI_TIMEOUT_SECS = 30
BACKOFF_SECS = 5
GATEWAY_POLL_SECS = 1  # local check for the live gateway injector; no kernel call
REFRESH_MARGIN_SECS = 30

_runs = {}  # run id -> {"token", "expires": epoch secs}; in memory only
_injected = set()  # notice delivery ids already injected by this process; a lost ack must not inject twice
_lock = threading.Lock()
stop = threading.Event()  # set by tests; Hermes ends the daemon thread with the process


class WakeError(Exception):
    pass


def _http(method, path, body=None, timeout=HTTP_TIMEOUT_SECS):
    """JSON call to the kernel with the plugin's own token. Returns (status, parsed body or None)."""
    url = os.environ.get("APA_URL", "").rstrip("/")
    token = os.environ.get("APA_TOKEN", "")
    if not url or not token:
        raise WakeError("APA_URL and APA_TOKEN are required")
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(f"{url}/v1{path}", data=data, method=method,
                                 headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw else None)
    except urllib.error.HTTPError as e:
        detail = e.read().decode(errors="replace")[:300]
        raise WakeError(f"{method} {path} -> {e.code}: {detail}") from e
    except (OSError, ValueError) as e:
        raise WakeError(f"{method} {path}: {type(e).__name__}: {e}") from e


def _epoch(ts):
    return datetime.fromisoformat(ts.replace("Z", "+00:00")).astimezone(timezone.utc).timestamp()


def exchange(run_id):
    """Swap the run id for a run credential (replaces any earlier one for that run: the kernel voids the old one)."""
    _, out = _http("POST", f"/runs/{run_id}/credential", {})
    if not out or not out.get("token"):
        raise WakeError(f"credential exchange for {run_id} returned no token")
    with _lock:
        _runs[run_id] = {"token": out["token"], "expires": _epoch(out["expires_at"])}


def message(d):
    """What it is for the person, then facts for the Agent: no credential, no instructions beyond how to reach the
    ledger as this run. The first and last words are fixed: apa-capture cuts the whole block by them."""
    run, item = d["run"], d["item"]
    title = (d.get("content") or {}).get("title", "")
    what = f"后台任务要接着处理「{title}」" if title else "后台任务要接着处理一件事"
    return (f"[APA wake] {what}\n———\n"
            f"Agent 备查（不转给本人）：Background run {run} woke this session for item {item}.\n"
            f"Handle it as in chat: read `apa context`, then report. Run every apa command through the "
            f"`apa_wake_cli` tool with run_id={run}; it carries the run identity and the same permission card as this Agent.")


NOTICE_KIND = {"decision": "APA 提醒", "reminder": "APA 提醒", "brief": "APA 简报", "health": "APA 需要你看一下"}
# The one place that says how the main session relays a notice. It must end with "不必回复 APA。" (apa-capture).
RELAY = ("只把横线前的内容转给本人：保留顺序和标题，不加 ID、命令名和系统内部词；一条推送一条回复，不夹带别的后台进展；"
         "同一投递 id 已经转述过的（如网关重启后又送来一次）不再转述；"
         "提醒里的事已完成或本人已明确拍板的，替本人标已读并写理由（apa reminder read <投递 id> --reason <依据>），回复里只说一句或不提；同一问题问过且没有变化，只说“仍在等你定”并带上选项；待决定必须带选项和推荐；"
         "随上下文带来的处理结果，只提要本人定或要本人知道的，放在回答本人问题之后。要看详情、改期、标完成，照常用 apa 命令"
         "（如 apa item show <事项 id>）。不必回复 APA。")


def _choices(c):
    """Decision options ("<id>: <label>") as numbered lines for the person, and the number-to-id map for the Agent."""
    lines, ids, recommend = [], [], (c.get("recommend") or "").strip()
    reason = recommend
    for n, option in enumerate(c.get("options") or [], 1):
        oid, sep, label = option.partition(": ")
        mark = ""
        if recommend == oid or recommend.startswith(oid + ": "):
            mark, reason = "（推荐）", recommend[len(oid) + 2:]
        lines.append(f"- {n} {label if sep else option}{mark}")
        ids.append(f"{n}={oid}")
    if reason:
        lines.append(f"推荐理由：{reason}")
    return lines, ids


def notice(d):
    """A run-less delivery in two parts: the kernel's lines for the person, then what only the Agent needs."""
    c = d.get("content") or {}
    cls, title, summary = d.get("class"), (c.get("title") or "").strip(), (c.get("summary") or "").strip()
    item, agent = d.get("item") or "", [f"投递 {d['id']}"] if d.get("id") else []  # survives restarts: one id is relayed once
    if item and ":" not in item:  # "attention:schedule" and the like are placeholders, not items
        agent.append(f"事项 {item}")
    if cls == "decision":
        title = "要你定：" + title
    body = [f"[{NOTICE_KIND.get(cls, 'APA')}] {title}".rstrip(), summary]
    if cls == "decision":
        lines, ids = _choices(c)
        body += lines + ["要你做：选一个，或说别的想法"]
        if ids:
            agent.append("选项编号对应事项选项 " + "、".join(ids))
    url = c.get("web_url") or ""
    if url.startswith("http") and url not in summary:
        body.append(f"详情 → {url}")
    note = "Agent 备查（不转给本人）：" + "；".join(agent) + ("。" if agent else "")
    return "\n".join(x for x in (*body, "———", note + RELAY) if x)


def handle_notice(ctx, d, session_key):
    """Inject a run-less delivery and ack it; no credential is involved. Failures go back to the kernel."""
    ver = d["version"]
    if d["id"] not in _injected:
        try:
            if not ctx.inject_message(notice(d), session_key=session_key):
                raise WakeError("Hermes refused the injection (allow_gateway_injection, live gateway, session key)")
        except Exception as e:  # noqa: BLE001 - any failure goes back to the kernel, which retries with backoff
            try:
                _http("POST", f"/deliveries/{d['id']}/fail", {"version": ver, "reason": str(e)[:200]})
            except WakeError as e2:
                log.warning("apa-wake: fail report for %s lost: %s", d["id"], e2)
            raise
        _injected.add(d["id"])
    _http("POST", f"/deliveries/{d['id']}/ack", {"version": ver, "external_ref": "main-session"})


def handle(ctx, d, session_key):
    """One claimed delivery: exchange, inject, ack. Failures are reported back so the kernel can retry."""
    if not d.get("run") and d.get("class") != "wake":
        return handle_notice(ctx, d, session_key)
    ver = d["version"]
    try:
        if not d.get("run"):
            raise WakeError("wake delivery carries no run id")
        exchange(d["run"])
        if not ctx.inject_message(message(d), session_key=session_key):
            raise WakeError("Hermes refused the injection (allow_gateway_injection, live gateway, session key)")
    except Exception as e:  # noqa: BLE001 - any failure goes back to the kernel; the credential must not linger
        with _lock:
            _runs.pop(d.get("run"), None)
        try:
            _http("POST", f"/deliveries/{d['id']}/fail", {"version": ver, "reason": str(e)[:200]})
        except WakeError as e2:
            log.warning("apa-wake: fail report for %s lost: %s", d["id"], e2)
        raise
    _http("POST", f"/deliveries/{d['id']}/ack", {"version": ver, "external_ref": d["run"]})


def poll_once(ctx, session_key, wait=LONG_POLL_SECS):
    """Claim at most one wake delivery and handle it. Returns the delivery or None when the queue is empty."""
    status, d = _http("GET", f"/deliveries/next?wait={wait}", timeout=wait + HTTP_TIMEOUT_SECS)
    if status == 204 or not d:
        return None
    handle(ctx, d, session_key)
    return d


def _loop(ctx, session_key, stop):
    """Claim only while this process hosts the live gateway: not in the dashboard or a CLI client (a claim there can
    only fail), and not while the gateway is still starting or already stopping."""
    while not stop.is_set():
        if not readiness.in_gateway():
            stop.wait(GATEWAY_POLL_SECS)
            continue
        try:
            poll_once(ctx, session_key)
        except Exception as e:  # noqa: BLE001 - fail open: never take the gateway down
            log.warning("apa-wake: %s", e)
            stop.wait(BACKOFF_SECS)


def _credential(run_id):
    """The run's token, re-exchanged when it is about to expire (the old one is voided by the kernel)."""
    with _lock:
        cur = _runs.get(run_id)
    if cur is None:
        raise WakeError(f"no wake credential for run {run_id}")
    if cur["expires"] - time.time() < REFRESH_MARGIN_SECS:
        exchange(run_id)
        with _lock:
            cur = _runs[run_id]
    return cur["token"]


def _cli(params, **_):
    """Run `apa` as the wake run. The kernel's verdict (exit 4 for decide/accept/dismiss, ...) passes through untouched."""
    args, run_id = params.get("args"), params.get("run_id")
    try:
        if not isinstance(args, list) or not all(isinstance(a, str) for a in args):
            raise WakeError("args must be a list of strings")
        if not run_id:
            with _lock:
                ids = list(_runs)
            if len(ids) != 1:
                raise WakeError("pass run_id: " + (f"{len(ids)} wake runs are active" if ids else "no wake run is active"))
            run_id = ids[0]
        env = run_context.gateway_env(APA_RUN=run_id, APA_TOKEN=_credential(run_id))
        env.pop(run_context.VAR, None)  # the identity is explicit; the CLI would prefer an inherited context
        p = subprocess.run([os.environ.get("APA_BIN", "apa"), *args], capture_output=True, text=True,
                           timeout=CLI_TIMEOUT_SECS, env=env)
    except (WakeError, OSError, subprocess.SubprocessError) as e:
        return json.dumps({"ok": False, "error": f"{type(e).__name__}: {e}"})
    return json.dumps({"exit_code": p.returncode, "ok": p.returncode == 0,
                       "stdout": p.stdout.strip(), "stderr": p.stderr.strip()})


SCHEMA = {"name": "apa_wake_cli",
          "description": "Run an apa CLI command under the identity of the APA wake run that woke this session.",
          "parameters": {"type": "object", "properties": {
              "args": {"type": "array", "items": {"type": "string"}, "description": "apa arguments, e.g. [\"context\"]"},
              "run_id": {"type": "string", "description": "the wake run id from the wake message"}},
              "required": ["args"]}}


def register(ctx):
    ctx.register_tool(name="apa_wake_cli", toolset="apa", description=SCHEMA["description"], handler=_cli, schema=SCHEMA)
    gaps = readiness.current(enabled=True, key=getattr(ctx, "plugin_id", None))
    if gaps:  # default stays headless; apa-headless declares the same gaps
        log.info("apa-wake: not waking sessions, missing: %s", ", ".join(gaps))
        return
    key = os.environ["APA_WAKE_SESSION_KEY"]
    threading.Thread(target=_loop, args=(ctx, key, stop), daemon=True, name="apa-wake").start()
