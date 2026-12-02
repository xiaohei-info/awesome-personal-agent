"""Run the apa CLI for a hook: stdout on success, '' on any failure or >2 s (fail open)."""
import importlib.util
import pathlib
import subprocess

_spec = importlib.util.spec_from_file_location("apa_session", pathlib.Path(__file__).resolve().parents[1] / "tools" / "session.py")
session = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(session)

TIMEOUT_SECS = 2


def run(args, session_id=None):
    try:
        p = subprocess.run(session.argv(args, session_id), capture_output=True, text=True, timeout=TIMEOUT_SECS,
                           cwd=session.session_cwd())
    except (OSError, subprocess.SubprocessError):
        return ""
    return p.stdout.strip() if p.returncode == 0 else ""
