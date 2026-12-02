"""APA wake plugin for Hermes (gateway only): claims `class: wake` deliveries and opens a turn in the real main session.

No judgment here (design §13.6, appendix A.1): the kernel decides which run wakes whom and what the run may do.
The plugin only
  1. claims a wake delivery (GET /deliveries/next) with the Agent's own key (<APA_HOME>/keys/<agent>.json, the file
     `apa --as <agent>` uses),
  2. injects the kernel-rendered text (`text` on the claimed delivery, carrying the run id and item id) with
     ctx.inject_message, then acks (or fails) it.
There is no credential exchange: in the woken turn the model writes back with the same key, through the apa tools or a
terminal `apa`. The kernel knows the wake run is in flight and treats this Agent's calls as the run's until it settles,
which it does when the target item leaves `open`.

Deliveries on the same route that carry no run (class decision, reminder, brief or health: the kernel's proactive reminders and
scheduled-task outputs routed to the main session, design §7.4) are notices, not runs: the plugin injects their facts
(title, summary, options and link as the kernel wrote them) and acks. The main session then acts with its own tools as in
chat. A notice whose ack was lost is not injected twice by this process (it only re-acks); across a gateway restart the
notice carries its delivery id for the Agent, and the standing instructions say to relay one id once.
All wording comes from the kernel (kernel/inject): this plugin carries it unchanged and holds no rule text.

Explicit opt-in: the loop starts only when readiness.py finds nothing missing (plugins.entries.apa-wake.settings.session_key
names the main session to wake, plugins.entries.apa-wake.allow_gateway_injection: true, and the Agent's key file). The
same judgment is what apa-headless declares, so the ledger never offers waking that would fail. Otherwise the harness
stays headless-only.

Gateway only: Hermes loads this plugin in every process (gateway, dashboard, `hermes chat`, `--oneshot` runs), but only
the gateway can take the injection. The loop claims only while readiness.in_gateway() (Hermes' live gateway injector)
holds; elsewhere it never calls the kernel, so the gateway is the one claimer and kernel retries reach it.
Any failure leaves Hermes untouched: the loop logs, backs off, and the kernel retries a failed delivery.
"""
import importlib.util
import json
import logging
import pathlib
import threading
import urllib.error
import urllib.request

_spec = importlib.util.spec_from_file_location("apa_session", pathlib.Path(__file__).resolve().parents[1] / "tools" / "session.py")
session = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(session)
_spec = importlib.util.spec_from_file_location("apa_wake_readiness", pathlib.Path(__file__).resolve().parent / "readiness.py")
readiness = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(readiness)

log = logging.getLogger("apa.wake")

HTTP_TIMEOUT_SECS = 10
LONG_POLL_SECS = 30  # kernel caps wait at 60
BACKOFF_SECS = 5
GATEWAY_POLL_SECS = 1  # local check for the live gateway injector; no kernel call

_injected = set()  # notice delivery ids already injected by this process; a lost ack must not inject twice
stop = threading.Event()  # set by tests; Hermes ends the daemon thread with the process


class WakeError(Exception):
    pass


def _http(method, path, body=None, timeout=HTTP_TIMEOUT_SECS):
    """JSON call to the kernel with the Agent's own key. Returns (status, parsed body or None)."""
    try:
        url, token = session.key()
    except ValueError as e:
        raise WakeError(str(e)) from None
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


def text(d):
    """The turn to inject, rendered by the kernel (GET /deliveries/next carries it on the wake route): what it is for the
    person above the rule, Agent-only facts below it. The plugin adds nothing: rules live in the standing instructions."""
    t = d.get("text") or ""
    if not t.strip():
        raise WakeError(f"delivery {d.get('id')} carries no text to inject")
    return t


def handle_notice(ctx, d, session_key):
    """Inject a run-less delivery and ack it. Failures go back to the kernel."""
    ver = d["version"]
    if d["id"] not in _injected:
        try:
            if not ctx.inject_message(text(d), session_key=session_key):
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
    """One claimed delivery: inject, ack. Failures are reported back so the kernel can retry."""
    if not d.get("run") and d.get("class") != "wake":
        return handle_notice(ctx, d, session_key)
    ver = d["version"]
    try:
        if not d.get("run"):
            raise WakeError("wake delivery carries no run id")
        if not ctx.inject_message(text(d), session_key=session_key):
            raise WakeError("Hermes refused the injection (allow_gateway_injection, live gateway, session key)")
    except Exception as e:  # noqa: BLE001 - any failure goes back to the kernel, which retries with backoff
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


def register(ctx):
    plugin = getattr(ctx, "plugin_id", None) or readiness.NAME
    gaps = readiness.current(enabled=True, key=plugin)
    if gaps:  # default stays headless; apa-headless declares the same gaps
        log.info("apa-wake: not waking sessions, missing: %s", ", ".join(gaps))
        return
    key = readiness.session_key(plugin)
    threading.Thread(target=_loop, args=(ctx, key, stop), daemon=True, name="apa-wake").start()
