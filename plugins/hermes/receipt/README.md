# receipt (part of the `apa` Hermes plugin)

Part of the single `apa` plugin: it is linked and enabled with the rest (`../README.md`), not on its own.
Needs `apa` on PATH (or `plugins.entries.apa.settings.apa_bin`) and Hermes' own key (`apa login --as hermes`, see `../README.md`).

Records dispatches and forwards results for external executors started through paseo (design §6.17). It keeps no
per-process memory of what the session delegated: which item a dispatch belongs to is the kernel's to know.

Hermes' own sub-agents are not captured: `delegate_task` calls are not recorded and no `subagent_stop` hook is registered.
The standing instructions tell the parent to create the child item and name it in the task, and the sub-agent to record its
own progress, dispatches and `apa report`; `apa_dispatch` with mech `delegate_task` records such a dispatch explicitly.

- `post_tool_call` on the paseo commands in `tools/README.md` records every dispatch it recognises with one
  `apa dispatch add <item named in the call, if any> --assignee <executor id> --executor <enrollment>`; the kernel records
  it on that item when it is the executor's open delegated child item, otherwise (naming none, the parent or another item)
  as an unattached dispatch under the executor id with the named item as `about`, instead of refusing it. The kernel shows unattached dispatches to the
  session every turn until the model attaches them (`apa dispatch attach`) or marks them untracked. `paseo send <agent>`
  records `--session <agent>` alone and the kernel continues the item that session's earlier dispatch is attached to (a
  session never attached to an item is refused, logged); when paseo says the
  agent is gone it sends `apa dispatch update --session <agent> --state lost` instead.
- Results: a `terminal` command that runs `paseo wait <id>` or `paseo logs <id>` and exits 0 reports by the session
  handle (`apa report --session <id>`); the kernel finds the item from the dispatch record and refuses (logged, not retried)
  while the dispatch is still unattached. Other terminal commands are not reports; `apa ...` itself is never captured.

Exit 0 reports `done` with the result as summary and the evidence found in it (`--pr`, `--commit`, `--branch`, `--link`);
with none found the summary itself is the result (still `done`). A wait that failed or timed out reports nothing.
The same session is reported once per process; the kernel also gets an idempotency key. The kernel writes each report
on a delegated item as progress on its parent too.

Every `apa` call runs with the plugin's minimal environment (`tools/session.py` `env()`: PATH, HOME, APA_HOME, locale, time
zone, temp and CA paths), never the gateway's.

Failures: every non-zero `apa` exit is written to `$APA_HOME/hermes-receipt.log` (`~/.apa` when unset), with APA_HOME read from
the environment of that call, so a detached retry after the caller's environment changed (tests included) never writes
elsewhere: command, item id, exit code, reason; no credentials or conversation text. Exit 7 (kernel unreachable) keeps the request
and its idempotency key and re-sends it at later hooks until the kernel answers (at most 5 re-sends, 50 pending); a refusal
(2, 4, 6, 23 ...) is only logged and not retried, also on a re-send. A success is never repeated. Pending requests live in memory.

No recognised call, no capture. The `apa` calls run in their own session on a background thread with all output discarded, so the
model sees nothing; any failure, missing binary or exception is swallowed. The kernel judges each call (credential binding, harness of
the session handle, exit 4 ...).

## Live gate

`APA_REQUIRE_LIVE=1 python3 -m pytest -q plugins/hermes/tests/receipt/test_receipt_live.py` (Hermes at `HERMES_SRC`, Go installed).
