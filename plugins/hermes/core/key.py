"""Missing-key notice: when Hermes' own APA key file is not saved, say so in the system prompt and the log instead of
letting every plugin call fail quietly. The model is asked to tell the owner what to do."""
import logging

from .apa import session

SECTION_ID = "apa.key"
log = logging.getLogger(__name__)


def render(session_info):
    path = session.key_file()
    if path.is_file():
        return ""
    name = session.agent()
    log.warning("apa-core: no APA key saved for %s (%s); plugin calls are refused until it is", name, path)
    return (f"[APA plugin] Hermes has no APA key saved ({path}), so APA calls from this session are refused. Tell the owner: "
            f"issue a key for Hermes in APA Web (Settings › Agents), then run `apa login --as {name} --url <url> --token -` "
            "as the account that runs Hermes.")


def register(ctx):
    ctx.register_system_prompt_section(SECTION_ID, render)
