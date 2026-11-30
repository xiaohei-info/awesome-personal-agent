# apa-tools (Hermes plugin)

Install: `ln -s "$PWD" ~/.hermes/plugins/apa-tools`, then `hermes plugins enable apa-tools`.
Needs `apa` on PATH (or `APA_BIN`) plus `APA_URL` / `APA_TOKEN`, Hermes v0.23.0 or later, and in the profile's `config.yaml`:

```yaml
terminal:
  client_env_passthrough: [APA_RUN_CONTEXT, APA_RUN]
```

Without both names `apa_declare_headless` refuses to declare. If runs start anyway (the line removed later, a session created before it, `apa declare` run by hand), the session's `APA_RUN` (set by the kernel on every run) or the run's PATH marker gives them away: file tools, CLI tools, hooks and a bare `apa` in `terminal` all error instead of using the gateway's credential. A new run is needed after adding the line, because Hermes freezes the client environment with the session.

A session without the marker cannot be told from an ordinary one and keeps the gateway's credential, by design: that is the owner's chat. The check reads the profile the tool call runs in, and `apa declare` run by hand bypasses it.

## Run identity

Tools and hooks run in Hermes' shared gateway process, so its cwd and environment say nothing about the run (a gateway started by a run's client even keeps that run's `APA_RUN` / `APA_TOKEN`). `run_context.py` is the single source: the session's bound `APA_RUN_CONTEXT` (Hermes freezes it from the client's environment and binds it for that session's turns) names the file the kernel wrote at launch with the run's id, credential, `run_dir` and `work_dir` (design §7.7). Every `apa` call in these plugins gets that path and never the inherited run variables; a session with no run uses the gateway's own credential. A session whose client env has `APA_RUN`, or whose client PATH has the kernel's marker (`.apa-run`), but no context is a run that lost it, and gets an error. The marker alone is not enough: a launcher script that sets PATH instead of extending it drops it.

Registers toolset `apa`: `apa_propose`, `apa_ask`, `apa_decide`, `apa_accept`, `apa_dismiss`, `apa_executors`, `apa_delegate`, `apa_report`,
`apa_attach`, `apa_proposals_apply`, `apa_item_comment`, `apa_dispatch`, `apa_item_history`, and the read-tier set `apa_read_file`, `apa_list_dir`, `apa_item_update`, `apa_material_commit`. Every CLI tool runs `apa` with `APA_SESSION=<Hermes session_id>`,
so the ledger audits to the session. The result is `{exit_code, ok, stdout, stderr}` with the kernel's verdict untouched
(exit 20 hard line, 21 executor not allowed, 23 tier closed, ... are the model's cue to stop; nothing is retried or faked).

## Delegation (design §6.17)

Hermes decides how to delegate, with its own tools. There is no "executor id -> invocation" table and nothing to configure.
`dispatch.py` holds Hermes' own shapes:

- **Executor ids are derived, not named by the model.** `apa_delegate` takes `mech` and its parameters and sends
  `apa delegate --assignee <id> --executor -` with the id, label, kind, host and executor handle below. Same way of delegating,
  same id; `harness` travels as `APA_HARNESS=hermes` and `host` is this machine unless paseo names another. A person is given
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
- **Dispatches are captured after the call** (apa-receipt's `post_tool_call`), every time: on the delegated item the
  arguments name, otherwise unattached under the executor id (an item the call names that is not that executor's
  delegated item becomes `about`):

  | Tool call | Dispatch record |
  |---|---|
  | `delegate_task` | no session, not resumable, handle `{mech: delegate_task, host}` |
  | `terminal`: `paseo run ...` or `paseo-profile-run [--host H] <profile> <prompt>` | session = the agent id printed under `AGENT ID` (or `agentId` in JSON, also when other output of the same call surrounds it), resumable when found, handle `{mech: paseo, host, target?, agent_id}`, `cwd` from `--cwd` |
  | `terminal`: `paseo send [--host H] <agent> ...` | `--session <agent>` with no item: the kernel puts it on the item that agent's earlier dispatch is attached to, as a continuation; when paseo says the agent is not found, `apa dispatch update --session <agent> --state lost` instead |

  The record is written before any report, with an idempotency key; the kernel keeps one running record per item (or
  unattached executor), harness and session, so a manual `apa_dispatch` for the same dispatch adds nothing. Nothing is
  remembered in the Hermes process, so a restart loses nothing. Unattached dispatches come back in every injection with
  the commands to attach or untrack them; `apa_dispatch` with `action: attach` (`parent`, optional `title`) or
  `action: untrack` does that, and `action: add` covers dispatches Hermes does not recognise.
- **Tracked dispatches are checked by handle** (design §6.17). apa-headless declares `headless.check` as this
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

- `apa_read_file` / `apa_list_dir`: read-only, confined (symlinks resolved) to this run's `work_dir` (the run directory, or
  the project checkout for `cwd: project_checkout`) and `run_dir`; relative paths start at `work_dir`. Sibling runs and anything else are refused. With no run context (not a run, the config line above missing, the run ended) they refuse and say why, and never fall back to the process cwd. Nothing is truncated silently: every `apa_read_file` result carries `total_bytes`, `returned_bytes`, `offset`, `has_more` and `next_offset` (before `content`, so a host preview still shows them) and a `notice` when bytes are left. A path-only read is unchanged (up to 200 KB, `truncated` flag). `offset`/`limit` page any file (default 30000 bytes, at most 60000, never splitting a UTF-8 character); pages stay under Hermes' per-result spill threshold (100K chars), because a spilled result lands in `cache/spillover`, outside the run's directories, where the run cannot read it. For the kernel's materials file, `catalog=true` returns the kernel-written catalog (entries, time range, bytes, fields, a sample per material) and `material=<name>` returns one material: entries selected by `since`/`until` on its `time_fields` (since inclusive, until exclusive) and/or `from`/`to` entry numbers, paged by `limit` with `next_from`; a material without entries comes whole, paged by `offset`. Results are JSON with `ensure_ascii=False` (escaped CJK is six times longer). There is no write tool.
- `apa_item_update`: `apa item update <id> --spec <json> --reason ...`; the kernel's run identity still limits it to the run's own item.
- `apa_material_commit`: `apa material commit [<id>] --from - --reason ... [--kind --title --project]`; the text travels on stdin, never in a shell. It only creates a pending revision the owner confirms.

## Chat disposal tools

`apa_attach` (`apa attach <id> --to <item>`) and `apa_proposals_apply` (`--recommended`, which must carry a scope: `source` or `project`; without one the kernel refuses with exit 2 and handles nothing, it never means "all proposals" (since 2026-11-23); or a list of `{id, do: accept|attach|dismiss, to?, reason?}` sent to `apa proposals apply --file -` on stdin, never a temp file) decide for the owner (tier 2): they only take effect if the owner opened the decide tier for this Agent, and each entry of a batch is judged on its own. `apa_item_comment` (`apa item comment <id> --text [--reply-to <comment id>] [--on]`) is tier 1 and always applies; `apa_item_thread` (`apa item thread <id>`) reads the discussion it replies into. On exit 23 the model must not retry: it asks the owner (`apa_ask`) or gives the Web link.
