# core (part of the `apa` Hermes plugin)

Part of the single `apa` plugin: it is linked and enabled with the rest (`../README.md`), not on its own.
Needs `apa` on PATH (or `plugins.entries.apa.settings.apa_bin`) and Hermes' own key (`apa login --as hermes`, see `../README.md`).

`register(ctx)` calls `register(ctx)` of every submodule; later plugin nodes only add a submodule.
Sections are callables rendered once per new session (Hermes freezes the result); any apa failure
or a read over 2 s yields no section and never blocks the session.

Submodules:

- `instructions`: the standing instructions (`apa guide --template`) as a system prompt section.
- `key`: when Hermes' key file (`<APA_HOME>/keys/<agent>.json`) is not saved, a one-line section asking the model to tell the owner to issue a key in Web (Settings › Agents) and run `apa login --as <agent>`, plus a warning in the log; empty once the file exists.

Settings (`plugins.entries.apa.settings` in Hermes' `config.yaml`), read by every part of the plugin (`tools/session.py`):
`agent`, the key name for `apa --as` (default `hermes`), and `apa_bin`, the `apa` executable (default `apa` on PATH).
Identity never travels through the environment: a plugin call names the key and the session on the command line
(`apa --as hermes --session <id> …`); a terminal `apa` the model runs uses the static `APA_AGENT=hermes` from Hermes'
`.env` and carries no session (design §11.5).

## Requirements

Hermes with `register_system_prompt_section` (callable content) and `hermes_cli.plugins.render_system_prompt_sections`.
Verified on Hermes Agent v0.22.5 (commit `eefc4148cb23`); older builds without that API are unsupported.

## Live gate

`APA_REQUIRE_LIVE=1 HERMES_SRC=<hermes checkout> python3 -m pytest -q plugins/hermes/tests/core/test_core_live.py`
fails (instead of skipping) when Hermes, Go, or the section API is missing. Without the flag it skips with the reason.
