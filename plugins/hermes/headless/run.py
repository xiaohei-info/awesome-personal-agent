#!/usr/bin/env python3
"""`run.py --state <dir> --run-dir <dir> -- hermes chat ...`: the command apa-headless declares (headless.command).

A thin wrapper around one `hermes chat --oneshot` run, so nothing about the run has to reach Hermes' gateway through
the environment (design §11.5):
  - it marks the session as APA's own background run (<state>/headless/<session id>), so the exporter leaves it out;
    the id is known up front on a resume, otherwise from the first stream-json line that carries it;
  - after the client exits it writes this run's token usage to <run dir>/usage.json (declaration headless.usage):
    the session's total from <state>/usage/<session id>.json (apa-headless' post_api_request hook) minus what the
    total was before the run, because a resumed session's counters carry earlier runs over.
Stdout and stderr pass through unchanged and the exit code is Hermes' own (128+N when a signal ended it), so the kernel
reads the run exactly as it would read `hermes chat`. A usage or marker failure never changes the run's outcome.
"""
import json
import os
import pathlib
import signal
import subprocess
import sys

USAGE_FILE = "usage.json"  # declaration.json headless.usage.file
COUNTERS = ("input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens")


def parse(argv):
    """(state, run_dir, hermes argv); ValueError on a malformed command line."""
    if "--" not in argv:
        raise ValueError("usage: run.py --state <dir> --run-dir <dir> -- <hermes command>")
    i = argv.index("--")
    opts, cmd = argv[:i], argv[i + 1:]
    vals = dict(zip(opts[::2], opts[1::2]))
    if len(opts) % 2 or set(vals) - {"--state", "--run-dir"} or not vals.get("--state") or not cmd:
        raise ValueError("usage: run.py --state <dir> --run-dir <dir> -- <hermes command>")
    return pathlib.Path(vals["--state"]), vals.get("--run-dir", ""), cmd


def resumed(cmd):
    """The session id after --resume, or ""."""
    for i, a in enumerate(cmd[:-1]):
        if a in ("--resume", "-r"):
            return cmd[i + 1]
    return ""


def total(state, session_id):
    try:
        v = json.loads((state / "usage" / f"{session_id}.json").read_text())
        return v if isinstance(v, dict) else {}
    except (OSError, ValueError):
        return {}


def mark(state, session_id, marked):
    if not session_id or session_id in marked:
        return
    try:
        d = state / "headless"
        d.mkdir(parents=True, exist_ok=True)
        (d / session_id).touch()
        marked.add(session_id)
    except OSError:
        pass


def session_of(line):
    try:
        v = json.loads(line)
    except ValueError:
        return ""
    return str(v.get("session_id") or "") if isinstance(v, dict) else ""


def write_usage(run_dir, before, after):
    if not run_dir or not after:
        return
    out = {k: max(0, int(after.get(k) or 0) - int(before.get(k) or 0)) for k in COUNTERS}
    if after.get("model"):
        out["model"] = after["model"]
    try:
        path = pathlib.Path(run_dir) / USAGE_FILE
        tmp = path.with_name(USAGE_FILE + ".tmp")
        tmp.write_text(json.dumps(out))
        os.replace(tmp, path)
    except OSError:
        pass


def main(argv):
    try:
        state, run_dir, cmd = parse(argv)
    except ValueError as e:
        print(str(e), file=sys.stderr)
        return 2
    marked = set()
    sid = resumed(cmd)
    mark(state, sid, marked)
    before = total(state, sid) if sid else {}
    try:
        child = subprocess.Popen(cmd, stdout=subprocess.PIPE, text=True, bufsize=1)
    except OSError as e:
        print(f"cannot run {cmd[0]}: {e}", file=sys.stderr)
        return 127
    for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):  # cancel and timeout reach Hermes, not just this wrapper
        signal.signal(sig, lambda n, _f: child.send_signal(n))
    for line in child.stdout:
        sys.stdout.write(line)
        sys.stdout.flush()
        got = session_of(line)
        if got:
            sid = got
            mark(state, sid, marked)
    code = child.wait()
    if sid:
        write_usage(run_dir, before, total(state, sid))
    return 128 - code if code < 0 else code


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
