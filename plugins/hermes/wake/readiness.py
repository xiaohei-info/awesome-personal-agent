"""Whether apa-wake can wake the main session here, and what is missing if not.

The only place that decides it: apa-wake's register() starts its loop on it, and apa-headless declares
main_session.wake / wake_missing from it (appendix A.2). Read-only: it reads Hermes' plugin list and config and
whether the Agent's APA key file exists, and changes nothing. Texts are what the owner sees in Web; config keys appear only in `how`.
"""
import importlib.util
import pathlib

_spec = importlib.util.spec_from_file_location("apa_session", pathlib.Path(__file__).resolve().parents[1] / "tools" / "session.py")
session = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(session)

NAME = "apa-wake"
SESSION_KEY = "session_key"  # plugins.entries.apa-wake.settings.session_key

# Order is the order the owner fixes them in.
GAPS = {
    "plugin_off": {
        "zh": "Hermes 里还没启用唤醒插件", "en": "The wake-up plugin is not enabled in Hermes",
        "how": {"zh": "运行 hermes plugins enable apa-wake，再重启 Hermes 的 gateway",
                "en": "Run hermes plugins enable apa-wake, then restart the Hermes gateway"}},
    "no_session": {
        "zh": "还没指定要唤醒哪个对话", "en": "No chat is chosen to wake",
        "how": {"zh": "在 Hermes 的 config.yaml 里加 plugins.entries.apa-wake.settings.session_key: <要唤醒的会话>，再重启 gateway",
                "en": "Add plugins.entries.apa-wake.settings.session_key: <session to wake> to Hermes' config.yaml, then restart the gateway"}},
    "injection_denied": {
        "zh": "Hermes 还没允许插件在对话里开始一轮", "en": "Hermes does not let the plugin start a turn in the chat yet",
        "how": {"zh": "在 Hermes 的 config.yaml 里加 plugins.entries.apa-wake.allow_gateway_injection: true，再重启 gateway",
                "en": "Add plugins.entries.apa-wake.allow_gateway_injection: true to Hermes' config.yaml, then restart the gateway"}},
    "no_key": {
        "zh": "唤醒插件还没有连 APA 的钥匙", "en": "The wake-up plugin has no key for APA",
        "how": {"zh": "在 Hermes 所在的机器上运行 apa login --as hermes --url <APA 地址> --token -（钥匙在 APA 网页：设置 › Agent › 高级 › 钥匙），再重启 gateway",
                "en": "On the Hermes machine run apa login --as hermes --url <APA address> --token - (the key is in APA Web: Settings › Agents › Advanced › Keys), then restart the gateway"}},
}


def gaps(enabled, session_key, injection_allowed, has_key):
    """Missing items, in GAPS order; empty means waking works."""
    have = {"plugin_off": enabled, "no_session": bool(session_key), "injection_denied": injection_allowed, "no_key": has_key}
    return [code for code in GAPS if not have[code]]


def _plugin():
    """(enabled, registry key) of apa-wake as Hermes' plugin manager sees it."""
    try:
        from hermes_cli.plugins import get_plugin_manager
        for p in get_plugin_manager().list_plugins():
            if p.get("name") == NAME or p.get("key") == NAME:
                return bool(p.get("enabled")) and not p.get("error"), p.get("key") or NAME
    except Exception:  # noqa: BLE001 - no plugin runtime, or it changed shape: not enabled is the safe answer
        pass
    return False, NAME


def _injection_allowed(key):
    """Hermes' own condition (plugins.entries.<key>.allow_gateway_injection is True); unreadable config means no."""
    try:
        from hermes_cli.config import load_config_readonly
        entries = ((load_config_readonly() or {}).get("plugins") or {}).get("entries") or {}
        entry = entries.get(key) or entries.get(NAME) or {}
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


def current(enabled=None, key=None):
    """Missing items for this process. apa-wake passes enabled=True and its own key from register()."""
    if enabled is None:
        enabled, key = _plugin()
    key = key or NAME
    return gaps(enabled, session_key(key), _injection_allowed(key), session.key_file().is_file())


def session_key(key=NAME):
    """The Hermes session apa-wake opens turns in: plugins.entries.<key>.settings.session_key ("" when unset)."""
    return str(session.setting(key, SESSION_KEY, "") or session.setting(NAME, SESSION_KEY, ""))


def missing(codes):
    """The declaration's main_session.wake_missing for these codes."""
    return [GAPS[c] for c in codes]
