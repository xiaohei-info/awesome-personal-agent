# apa-core (Hermes plugin)

Install: `ln -s "$PWD" ~/.hermes/plugins/apa-core`, then `hermes plugins enable apa-core`.
Needs `apa` on PATH (or `plugins.entries.apa-core.settings.apa_bin`) and Hermes' own key (`apa login --as hermes`, see `../README.md`).

`register(ctx)` calls `register(ctx)` of every submodule; later plugin nodes only add a submodule.
Sections are callables rendered once per new session (Hermes freezes the result); any apa failure
or a read over 2 s yields no section and never blocks the session.

Submodules:

- `instructions`: the standing instructions (`apa guide --template`) as a system prompt section.
- `key`: when Hermes' key file (`<APA_HOME>/keys/<agent>.json`) is not saved, a one-line section asking the model to tell the owner to issue a key in Web (Settings › Agents) and run `apa login --as <agent>`, plus a warning in the log; empty once the file exists.

Settings (`plugins.entries.apa-core.settings` in Hermes' `config.yaml`), read by every APA plugin (`tools/session.py`):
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
