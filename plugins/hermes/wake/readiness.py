"""Whether apa-wake can wake the main session here, and what is missing if not.

The only place that decides it: apa-wake's register() starts its loop on it, and apa-headless declares
main_session.wake / wake_missing from it (appendix A.2). Read-only: it reads the plugin's settings (ctx.get_config),
Hermes' injection permission and whether the Agent's APA key file exists, and changes nothing. That the plugin is enabled
needs no check: this code runs only in an enabled plugin. Texts are what the owner sees in Web; config keys appear only
in `how`.

Two answers come from Hermes beyond the public ctx, because both are needed before a delivery is claimed and ctx only
answers after one is (ctx.inject_message returning False): whether this process is the live gateway (in_gateway) and
whether the owner allowed injection (allow_gateway_injection sits beside settings, outside ctx.get_config's reach).
"""
from ..tools import session

SESSION_KEY = "session_key"  # plugins.entries.apa.settings.session_key
ROUTE_ORIGIN_KEY = "route_delegation_to_origin"  # plugins.entries.apa.settings.route_delegation_to_origin

# Order is the order the owner fixes them in.
GAPS = {
    "no_session": {
        "zh": "还没指定要唤醒哪个对话", "en": "No chat is chosen to wake",
        "how": {"zh": "在 Hermes 的 config.yaml 里加 plugins.entries.apa.settings.session_key: <要唤醒的会话>，再重启 gateway",
                "en": "Add plugins.entries.apa.settings.session_key: <session to wake> to Hermes' config.yaml, then restart the gateway"}},
    "injection_denied": {
        "zh": "Hermes 还没允许插件在对话里开始一轮", "en": "Hermes does not let the plugin start a turn in the chat yet",
        "how": {"zh": "在 Hermes 的 config.yaml 里加 plugins.entries.apa.allow_gateway_injection: true，再重启 gateway",
                "en": "Add plugins.entries.apa.allow_gateway_injection: true to Hermes' config.yaml, then restart the gateway"}},
    "no_key": {
        "zh": "唤醒插件还没有连 APA 的钥匙", "en": "The wake-up plugin has no key for APA",
        "how": {"zh": "在 Hermes 所在的机器上运行 apa login --as hermes --url <APA 地址> --token -（钥匙在 APA 网页：设置 › Agent › 高级 › 钥匙），再重启 gateway",
                "en": "On the Hermes machine run apa login --as hermes --url <APA address> --token - (the key is in APA Web: Settings › Agents › Advanced › Keys), then restart the gateway"}},
}


def gaps(session_key, injection_allowed, has_key):
    """Missing items, in GAPS order; empty means waking works."""
    have = {"no_session": bool(session_key), "injection_denied": injection_allowed, "no_key": has_key}
    return [code for code in GAPS if not have[code]]


def _injection_allowed():
    """Hermes' own condition (plugins.entries.<plugin id>.allow_gateway_injection is True); unreadable config means no."""
    try:
        from hermes_cli.config import load_config_readonly
        entries = ((load_config_readonly() or {}).get("plugins") or {}).get("entries") or {}
        entry = entries.get(session.plugin_id()) or {}
        return isinstance(entry, dict) and entry.get("allow_gateway_injection") is True
    except Exception:  # noqa: BLE001 - Hermes fails closed here too
        return False


def in_gateway():
    """True while this process hosts a live Hermes gateway: GatewayRunner has published its plugin message injector
    (the only host that can take inject_message(session_key=...)). Never true in the dashboard, `hermes chat` or
    `--oneshot` clients, and not yet true while the gateway is still loading plugins."""
    try:
        from hermes_cli.plugins import get_plugin_manager
        return bool(get_plugin_manager().has_gateway_message_injector)
    except Exception:  # noqa: BLE001 - no plugin runtime or another shape: not a gateway
        return False


def current():
    """Missing items for this process."""
    return gaps(session_key(), _injection_allowed(), session.key_file().is_file())


def session_key():
    """The Hermes session apa-wake opens turns in: plugins.entries.<plugin id>.settings.session_key ("" when unset)."""
    return str(session.setting(SESSION_KEY, ""))


def route_delegation_to_origin():
    """Whether delegation reminders route back to origin_session first (default False -> always session_key)."""
    v = session.setting(ROUTE_ORIGIN_KEY, False)
    if isinstance(v, bool):
        return v
    if isinstance(v, str):
        return v.strip().lower() in ("1", "true", "yes", "on")
    return bool(v)


def missing(codes):
    """The declaration's main_session.wake_missing for these codes."""
    return [GAPS[c] for c in codes]
