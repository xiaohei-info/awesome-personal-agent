"""Run the apa CLI for a hook: stdout on success, '' on any failure or >2 s (fail open)."""
import subprocess

from ..tools import session

TIMEOUT_SECS = 2


def run(args, session_id=None):
    try:
        p = subprocess.run(session.argv(args, session_id), capture_output=True, text=True, timeout=TIMEOUT_SECS,
                           cwd=session.session_cwd(), env=session.env())
    except (OSError, subprocess.SubprocessError):
        return ""
    return p.stdout.strip() if p.returncode == 0 else ""
