"""What every APA plugin in Hermes shares: the session's working directory, the plugin settings, and how to call apa.

No identity travels through the environment (design §11.5). The Agent has one resident key, saved by
`apa login --as <agent>` in <APA_HOME>/keys/<agent>.json; every call the plugins make names it with `apa --as <agent>`
and names the Hermes session with `--session <id>`. Whether a call belongs to a background run is the kernel's
business (it knows which runs of this Agent are in flight), not something a plugin passes on.

Settings live in Hermes' own config.yaml, under plugins.entries.apa.settings (this is one plugin, named apa):
  agent         the key name for `apa --as` (default "hermes")
  apa_bin       the apa executable (default "apa" on PATH)
  session_key   the Hermes session the wake loop opens turns in (wake/readiness.py)

On Hermes' one-gateway runtime (v0.23.0+) `hermes chat` is a thin client: tools and hooks run in the shared gateway
process, whose cwd is not the session's. Hermes freezes the client's working directory with the session and binds it
to its turns; session_cwd reads that.
"""
import json
import os
import pathlib

PLUGIN = "apa"  # this plugin's name: the key under plugins.entries in Hermes' config.yaml
DEFAULT_AGENT = "hermes"
STATE = "apa-state"  # under Hermes' home: per-session usage ledger and headless-session markers (headless/run.py)


def _config():
    """Hermes' effective config (read-only); {} outside Hermes or when it cannot be read."""
    try:
        from hermes_cli.config import load_config_readonly
        return load_config_readonly() or {}
    except Exception:  # noqa: BLE001 - no Hermes runtime, or a config layer error: the defaults apply
        return {}


def setting(plugin, key, default=None):
    """plugins.entries.<plugin>.settings.<key>, as Hermes' ctx.get_config reads it; default when unset or empty."""
    entries = ((_config().get("plugins") or {}).get("entries") or {})
    entry = entries.get(plugin) if isinstance(entries, dict) else None
    settings = entry.get("settings") if isinstance(entry, dict) else None
    value = settings.get(key) if isinstance(settings, dict) else None
    return default if value in (None, "") else value


def agent():
    """The key name every plugin call uses (`apa --as <agent>`)."""
    return str(setting(PLUGIN, "agent", DEFAULT_AGENT))


def apa_bin():
    return str(setting(PLUGIN, "apa_bin", "apa"))


def argv(args, session_id=None):
    """`apa --as <agent> [--session <id>] <args>`: the global flags go before the command."""
    out = [apa_bin(), "--as", agent()]
    if session_id:
        out += ["--session", str(session_id)]
    return out + [str(a) for a in args]


def apa_home(env=None):
    """<APA_HOME>, as the apa CLI resolves it: APA_HOME, else ~/.apa."""
    env = os.environ if env is None else env
    return pathlib.Path(env.get("APA_HOME") or pathlib.Path.home() / ".apa")


def key_file(name=None, env=None):
    return apa_home(env) / "keys" / f"{name or agent()}.json"


def key(name=None, env=None):
    """(url, token) from the Agent's key file, the same file `apa --as <agent>` uses. ValueError when it is missing or
    unusable; nothing else is tried (no saved default login, no environment)."""
    path = key_file(name, env)
    try:
        saved = json.loads(path.read_text())
    except FileNotFoundError:
        raise ValueError(f"no APA key for {name or agent()}: run `apa login --as {name or agent()} --url <url> --token -`") from None
    except (OSError, ValueError) as e:
        raise ValueError(f"the APA key file cannot be read ({type(e).__name__})") from None
    url, token = (saved.get("url") or "", saved.get("token") or "") if isinstance(saved, dict) else ("", "")
    if not (url and token):
        raise ValueError("the APA key file names no url or token")
    return url.rstrip("/"), token


def runs_root(env=None):
    """<APA_HOME>/runs: every run directory the kernel creates is directly under it."""
    return apa_home(env) / "runs"


def hermes_home():
    try:
        from hermes_constants import get_hermes_home
        return pathlib.Path(get_hermes_home())
    except Exception:  # noqa: BLE001 - outside Hermes
        return pathlib.Path(os.environ.get("HERMES_HOME") or pathlib.Path.home() / ".hermes")


def state_dir():
    return hermes_home() / STATE


def headless_marker(state, session_id):
    """File that says this session was created by apa-headless' own run wrapper (headless/run.py)."""
    return pathlib.Path(state) / "headless" / f"{session_id}"


def session_source():
    """Hermes' source label of the session this turn belongs to ("oneshot" for `hermes chat --oneshot`), or ""."""
    try:
        from gateway.session_context import get_session_env
        return str(get_session_env("HERMES_SESSION_SOURCE", "") or "")
    except Exception:  # noqa: BLE001 - no gateway runtime
        return ""


def is_headless(session_id):
    """True for a session APA's background run started (its wrapper marked it, or Hermes labels it a one-shot run).
    Such a session is a run, not the owner talking: capture leaves it out."""
    if session_source() == "oneshot":
        return True
    return bool(session_id) and headless_marker(state_dir(), session_id).exists()


def session_cwd():
    """The session's frozen working directory (a run's is its work dir), or None when it has none; never the gateway's."""
    try:
        from agent.runtime_cwd import scoped_session_cwd
    except ImportError:  # no gateway runtime: this process is the client, so its cwd is the session's
        return os.getcwd()
    return scoped_session_cwd() or None
