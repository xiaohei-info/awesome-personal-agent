# tools (part of the `apa` Hermes plugin)

Part of the single `apa` plugin: it is linked and enabled with the rest (`../README.md`), not on its own.
Needs `apa` on PATH (or `plugins.entries.apa.settings.apa_bin`), Hermes' own key (`apa login --as hermes`, see
`../README.md`) and Hermes v0.23.0 or later.

## Identity and directories

Tools and hooks run in Hermes' shared gateway process, so its cwd and environment say nothing about a session. Nothing
about identity is taken from there (design §11.5): every `apa` call names Hermes' key and the session on the command
line, `apa --as <agent> --session <Hermes session_id> …` (`session.py`; `<agent>` is the `agent` setting, default
`hermes`). Whether a call belongs to a background run is the kernel's to know (it knows which runs of this Agent are in
flight); the plugin passes nothing about it. The working directory is the session's own (`ctx.session_cwd()`; for a run,
the run's working directory), and settings come from `ctx.get_config`.

Every `apa` child gets a minimal environment, never the gateway's (which carries every provider key): `PATH`, `HOME`,
`APA_HOME`, `LANG`, `LC_*`, `TZ`, `TMPDIR`, `SSL_CERT_FILE`, `SSL_CERT_DIR` (`session.py` `env()`). The apa CLI reads
`APA_HOME` and nothing else of APA from the environment; identity rides on `--as`.

apa takes an id (or a search query) as the first argument after the command and knows no `--`, so a positional value
that starts with `-` would pass for a flag: the tools refuse it before running apa.

Registers toolset `apa`: `apa_flow_start`, `apa_flow_show`, `apa_flow_permit`, `apa_flow_report`, `apa_propose`, `apa_ask`, `apa_decide`, `apa_accept`, `apa_dismiss`, `apa_executors`, `apa_delegate`, `apa_report`,
`apa_attach`, `apa_proposals_apply`, `apa_item_comment`, `apa_dispatch`, `apa_item_history`, `apa_item_transition`, `apa_reminder_list`, `apa_reminder_read`, query/source tools, and the read-tier set `apa_read_file`, `apa_list_dir`, `apa_item_update`, `apa_material_commit`. Every CLI tool runs `apa --as <agent> --session <id>` (originating writes — `apa_flow_start`, `apa_propose`, `apa_source_propose`, `apa_delegate`, `apa_dispatch` `attach`, `apa_item_comment` with `mention` — use the gateway `HERMES_SESSION_KEY` during interactive gateway turns so wake notifications can route back; other calls use the Hermes `session_id`),
so the ledger audits to the Agent's key and the session. The result is `{exit_code, ok, stdout, stderr}` with the kernel's verdict untouched
(exit 20 hard line, 21 executor not allowed, 23 tier closed, ... are the model's cue to stop; nothing is retried or faked).

## Delegation (design §6.17)

Hermes decides how to delegate, with its own tools. There is no "executor id -> invocation" table and nothing to configure.
`dispatch.py` holds Hermes' own shapes:

- **Executor ids are derived, not named by the model.** `apa_delegate` takes `mech` and its parameters and sends
  `apa delegate --assignee <id> --executor -` with the id, label, kind, host and executor handle below. Same way of delegating,
  same id; `harness` is the key's own (Hermes) and `host` is this machine unless paseo names another. A person is given
  with `assignee` and no `mech`.

  | mech | id | kind | label | executor handle |
  |---|---|---|---|---|
  | `delegate_task` | `hermes.delegate_task.<this host>` | native-subagent | `Hermes 子 agent @ <host>` | `{mech, host}` |
  | `paseo` + `profile` | `hermes.paseo.<host>.<profile>` | remote-agent | `Paseo · <profile> @ <host>` | `{mech, host, target?, profile}` |
  | `paseo` + `provider` [+ `model`] | `hermes.paseo.<host>.<provider>[.<model>]` | remote-agent | `Paseo · <provider>/<model> @ <host>` | `{mech, host, target?, provider, model?}` |

  Segments are lower-cased with anything outside `[a-z0-9_-]` turned into `-`; `<host>` is the machine part of paseo's
  `--host` (`user@mbp.local:22` -> `mbp`), kept verbatim as `target`. Ids over 64 characters keep a 55-character prefix plus
  8 hex of their SHA-1.
- **`apa_delegate` with `start`** asks APA to start the executor itself (`apa delegate --start`, design §13.6), for
  executors `apa_executors` lists as `startable`; `start_model` and `start_thinking` (passed as `--model`, `--thinking`)
  must be values that list shows, else the kernel refuses with exit 2. (`model` alone stays the paseo model of a `mech`.) Without `start` Hermes dispatches with its own tools as below.
- **Dispatches are captured after the call** (the receipt part's `post_tool_call`), every time, as one
  `apa dispatch add` carrying the item the call names (if any) together with `--assignee` and `--executor`. The kernel
  places it: on that item when it is the executor's open delegated child item, otherwise unattached under the executor id
  with the named item as `about` (never refused for naming the parent or another item):

  | Tool call | Dispatch record |
  |---|---|
  | `terminal`: `paseo run ...` or `paseo-profile-run [--host H] <profile> <prompt>` | session = the agent id printed under `AGENT ID` (or `agentId` in JSON, also when other output of the same call surrounds it), resumable when found, handle `{mech: paseo, host, target?, agent_id}`, `cwd` from `--cwd` |
  | `terminal`: `paseo send [--host H] <agent> ...` | `--session <agent>` alone (no item, no executor): the kernel puts it on the item that agent's earlier dispatch is attached to (the running record itself while it still runs, else a continuation); a session never attached to an item is refused (exit 2, logged); when paseo says the agent is not found, `apa dispatch update --session <agent> --state lost` instead |

  The record is written before any report, with an idempotency key; the kernel keeps one running record per item (or
  unattached executor), harness and session, so a manual `apa_dispatch` for the same dispatch adds nothing. Nothing is
  remembered in the Hermes process, so a restart loses nothing. Unattached dispatches come back in every injection with
  the commands to attach or untrack them; `apa_dispatch` with `action: attach` (`parent`, optional `title`) or
  `action: untrack` does that, and `action: add` covers dispatches Hermes does not recognise, `delegate_task` included:
  Hermes' own sub-agents are never captured, so for tracked work the parent or the sub-agent records the dispatch (handle
  `{mech: delegate_task, host}`, no session, not resumable) and the sub-agent reports with `apa report`.
- **Tracked dispatches are checked by handle** (design §6.17). the headless part declares `headless.check` as this
  Python running `tools/check.py` (`dispatch.check`) on the stored handle: `paseo [--host target] inspect <agent_id> --json`,
  exit 0 while the agent is `running`, 4 (`exit_codes.gone`) when it is `idle`, `closed`, `error` or not found, 75 when the
  daemon cannot be reached, 3 for handles it cannot check (`delegate_task`, no `agent_id`, not Hermes' shape). The kernel
  ends the record on 4 and marks it lost when nothing confirms it running within the run time limit.
- **Handles are data.** `apa_dispatch` refuses handles outside the shapes above before calling `apa`. `apa_item_history`
  returns `apa context --scope item` with a `hermes` hint per dispatch: for records Hermes wrote whose handles match these
  shapes, how to resume with `terminal` (`paseo send ...`) or start anew the same way; everything else is
  `reference only`. The hint is advice; the model still decides and Hermes' own permissions apply.

No tool takes the owner's words, a grant or a session kind: the kernel decides from the key's scope and the tier the owner opened for this Agent in Web, nothing the caller reports (design §14.3).

## Live gate

`APA_REQUIRE_LIVE=1 HERMES_SRC=<hermes checkout> python3 -m pytest -q plugins/hermes/tests/tools/test_tools_live.py`

## Read tier (`-t apa,no_mcp`)

Hermes has no read-only file toolset, and task runs with `access: read` (brief, review, guideline-draft) must still read
`{materials_path}` and write their result back. The `apa` toolset covers that without `file` or `terminal`:

- `apa_read_file` / `apa_list_dir`: read-only, confined (symlinks resolved) to the session's working directory (for a run,
  the run directory, or the project checkout for `cwd: project_checkout`) and the APA run-directory root `<APA_HOME>/runs`;
  relative paths start at the working directory. No run directory reaches the gateway, so the whole runs root is readable,
  sibling runs included (the owner's choice: no environment variable for it); anything else is refused. A session with no
  working directory is refused, never falling back to the process cwd. Secret-bearing files are refused by
  `apa_read_file`, by the name asked for and by the name it resolves to: `.env` and `.env.*`, private keys and keystores
  (`*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.jks`, `*.keystore`, `*.ppk`), SSH identities (`id_rsa`, `id_ed25519`, ...),
  credential stores (`.netrc`, `.pgpass`, `.npmrc`, `.pypirc`, `.git-credentials`, `.htpasswd`) and JSON files named for
  keys, tokens, secrets, credentials, auth or a service account; `apa_list_dir` still lists their names. Nothing is truncated silently: every `apa_read_file` result carries `total_bytes`, `returned_bytes`, `offset`, `has_more` and `next_offset` (before `content`, so a host preview still shows them) and a `notice` when bytes are left. A path-only read is unchanged (up to 200 KB, `truncated` flag). `offset`/`limit` page any file (default 30000 bytes, at most 60000, never splitting a UTF-8 character); pages stay under Hermes' per-result spill threshold (100K chars), because a spilled result lands in `cache/spillover`, outside the run's directories, where the run cannot read it. For the kernel's materials file, `catalog=true` returns the kernel-written catalog (entries, time range, bytes, fields, a sample per material) and `material=<name>` returns one material: entries selected by `since`/`until` on its `time_fields` (since inclusive, until exclusive) and/or `from`/`to` entry numbers, paged by `limit` with `next_from`; a material without entries comes whole, paged by `offset`. Results are JSON with `ensure_ascii=False` (escaped CJK is six times longer). There is no write tool.
- `apa_item_update`: `apa item update <id> --spec <json> --reason ...`; the kernel judges it by Hermes' key and permission card.
- `apa_material_commit`: `apa material commit [<id>] --from - --reason ... [--kind --title --project]`; the text travels on stdin, never in a shell. It only creates a pending revision the owner confirms.

## Chat disposal tools

`apa_attach` (`apa attach <id> --to <item>`) and `apa_proposals_apply` (`--recommended`, which must carry a scope: `source` or `project`; without one the kernel refuses with exit 2 and handles nothing, it never means "all proposals" (since 2026-11-23); or a list of `{id, do: accept|attach|dismiss, to?, reason?}` sent to `apa proposals apply --file -` on stdin, never a temp file) decide for the owner (tier 2): they only take effect if the owner opened the decide tier for this Agent, and each entry of a batch is judged on its own. `apa_item_comment` (`apa item comment <id> --text [--reply-to <comment id>] [--on]`) is tier 1 and always applies; `apa_item_thread` (`apa item thread <id>`) reads the discussion it replies into. On exit 23 the model must not retry: it asks the owner (`apa_ask`) or gives the Web link.
