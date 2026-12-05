"""APA plugin for Hermes: the whole integration as one plugin (name: apa).

One register(ctx) wires every part; each part is a subpackage with its own register(ctx) and docstring:
  core      standing instructions and the missing-key notice (system prompt sections)
  tools     the apa CLI as native Hermes tools that name Hermes' key and the session
  inject    session-start and pre-message context (pre_llm_call, post_compaction)
  capture   asynchronous conversation-candidate capture (post_llm_call, on_session_end)
  receipt   dispatch records and receipts for paseo (post_tool_call)
  wake      gateway loop that claims wake deliveries and opens a turn (opt-in)
  headless  the background-run declaration (post_api_request, tool apa_declare_headless)
The parts share only tools/session.py (settings, key, session working directory, the apa child environment and the
no-redirect HTTP opener); register binds Hermes' ctx there first.
"""
from . import capture, core, headless, inject, receipt, tools, wake

_PARTS = (core, tools, inject, capture, receipt, wake, headless)


def register(ctx):
    tools.session.bind(ctx)
    for part in _PARTS:
        part.register(ctx)
