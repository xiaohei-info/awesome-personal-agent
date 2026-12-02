# herdr wrappers for APA

Three scripts that let APA run its executors in herdr terminals (`hc`) instead of Paseo.
The herdr declaration (`harness: herdr`) calls `~/.local/bin/herdr-apa`; `install.sh` puts the links there, and
`deploy/launchd/update.sh` re-points them with each release (`install.sh --if-linked`).

| Script | Role |
|---|---|
| `herdr-apa` | `launch` / `await` / `cancel` / `steer` / `inspect` for the declaration. Reads the profile's template (`~/.config/herdr-core/templates/<profile>.md` on the machine), applies the model and thinking overrides, passes the declaration's `--env` words (the static `APA_AGENT=<declaration name>`, which tells the `apa` CLI in that terminal which key file `<APA_HOME>/keys/<name>.json` to use; no run credential or run context) through `/usr/bin/env`, starts it as `hc run --bg --name apa-<run>` with the labels `apa_run`, `profile`, `herdr.space` and `title`, and waits until a turn has finished (turn ≥ 1). Exit codes as Paseo's: 75 unreachable, 4 gone, 3 not started. |
| `herdr-acp` | Runs an ACP agent (the Hermes team roles) as a terminal program: the same Hermes command Paseo runs (`~/.config/herdr-core/acp-agents.json`), status to `hc` as OSC 7501, a line sent during a turn interrupts it like Paseo's steer, `--session-id` loads an earlier Hermes session. Paseo's own MCP toolbox is not passed, on purpose. Records the run ↔ Hermes session link in `~/.local/state/herdr-acp/<run>.jsonl`. |
| `herdr-apa-usage` | Writes `<run_dir>/usage.json` (unchanged format) for pi, claude and hermes only. Hermes is read from its own `state.db` `session_model_usage` (auxiliary calls included); only the session set (with descendants) and this run's share (end − start reading) are computed. On another machine it runs there through `hc exec --on <m> -i`. |

Session ids: pi `--session-id <run>`, claude `--session-id uuid5(run)`, hermes through `herdr-acp --run-id <run>`.

Each script has `--selftest` (stdlib only, Python 3.9+); `go test ./plugins/herdr` runs all three.

Host settings stay out of the repo, in `~/.config/herdr-core/herdr-apa.json`:
`{"space": "<this machine's herdr.space label>", "remote_cwd": {"<machine>": "<working directory there>"}}`.
Without it the label is the short host name and remote runs start in that machine's home.
