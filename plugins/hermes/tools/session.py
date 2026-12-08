"""What every APA plugin in Hermes shares: the session's working directory, the plugin settings, and how to call apa.

No identity travels through the environment (design §11.5). The Agent has one resident key, saved by
`apa login --as <agent>` in <APA_HOME>/keys/<agent>.json; every call the plugins make names it with `apa --as <agent>`
and names the Hermes session with `--session <id>`. Whether a call belongs to a background run is the kernel's
business (it knows which runs of this Agent are in flight), not something a plugin passes on.

Settings live in Hermes' own config.yaml, under plugins.entries.apa.settings, read through ctx.get_config:
  agent         the key name for `apa --as` (default "hermes")
  apa_bin       the apa executable (default "apa" on PATH)
  session_key   the Hermes session the wake loop opens turns in (wake/readiness.py)

On Hermes' one-gateway runtime (v0.23.0+) `hermes chat` is a thin client: tools and hooks run in the shared gateway
process, whose cwd is not the session's; ctx.session_cwd() is the calling session's own.

Every apa child gets env(), not the gateway's environment (which carries every provider key), and every HTTP call with
the Agent's key goes through urlopen(), which never follows a redirect (the key would go to whatever host it names).
"""
import json
import os
import pathlib
import urllib.request

DEFAULT_AGENT = "hermes"
STATE = "apa-state"  # under Hermes' home: per-session usage ledger and headless-session markers (headless/run.py; the exporter reads them)
# What an apa child may see of this process's environment: the apa CLI reads APA_HOME (identity rides on --as, never in
# the environment); the rest is what any program needs to find binaries, its home, locale, time zone, temp files and CA
# certificates. LC_* is kept as a family.
ENV_KEEP = ("PATH", "HOME", "APA_HOME", "LANG", "TZ", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR")

_ctx = None  # Hermes' PluginContext, bound by the plugin's register(ctx)


def bind(ctx):
    global _ctx
    _ctx = ctx


def plugin_id():
    """This plugin's registry key (plugins.entries.<id>)."""
    return _ctx.plugin_id


def setting(key, default=None):
    """plugins.entries.<plugin>.settings.<key> (ctx.get_config); default when unset or empty."""
    value = _ctx.get_config(key)
    return default if value in (None, "") else value


def agent():
    """The key name every plugin call uses (`apa --as <agent>`)."""
    return str(setting("agent", DEFAULT_AGENT))


def apa_bin():
    return str(setting("apa_bin", "apa"))


def env():
    """The environment for an apa child: ENV_KEEP and LC_* from this process, nothing else."""
    return {k: v for k, v in os.environ.items() if k in ENV_KEEP or k.startswith("LC_")}


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *_):
        return None  # a 3xx surfaces as HTTPError; the Authorization header never reaches the host it names


_opener = urllib.request.build_opener(_NoRedirect)


def urlopen(req, timeout):
    """urllib.request.urlopen for a request that carries the Agent's key, refusing every redirect."""
    return _opener.open(req, timeout=timeout)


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
    """Hermes' source label of the session this turn belongs to ("oneshot" for `hermes chat --oneshot`), or "".
    Read from the turn's bound session env: ctx.session_source() says the same but only exists from Hermes 0.23.5, and
    this plugin supports 0.23.0 and later."""
    try:
        from gateway.session_context import get_session_env
        return str(get_session_env("HERMES_SESSION_SOURCE", "") or "")
    except Exception:  # noqa: BLE001 - no gateway runtime
        return ""


def current_session_key():
    """Hermes gateway session key of the turn currently running (e.g. 'agent:main:telegram:dm:42'), or "" outside
    the gateway. Used as the session recorded on delegations so wake deliveries can route back to the originating
    conversation through ctx.inject_message(session_key=...)."""
    try:
        from gateway.session_context import get_session_env
        return str(get_session_env("HERMES_SESSION_KEY", "") or "")
    except Exception:  # noqa: BLE001 - no gateway runtime
        return ""


def is_headless(session_id):
    """True for a session APA's background run started (its wrapper marked it, or Hermes labels it a one-shot run).
    Such a session is a run, not the owner talking: capture leaves it out."""
    if session_source() == "oneshot":
        return True
    return bool(session_id) and headless_marker(state_dir(), session_id).exists()


def session_cwd():
    """The calling session's working directory (a run's is its work dir; ctx.session_cwd()), or None when it has none;
    never the gateway's."""
    return _ctx.session_cwd() or None
