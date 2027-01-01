# Paseo wrappers for APA

Two scripts that let APA run its executors as Paseo agents, on this machine or on remote Paseo daemons, and pick a run up again after APA has restarted. They are the reference implementation of an external-agent-manager declaration (appendix A §A.2): `harness: paseo`, runs started by `launch`, found again by the label `apa_run=<run_id>`. No session plugin: there is no injection, capture or wake, only the executor side. Chinese copy: [README.zh-CN.md](README.zh-CN.md).

| File | Role |
|---|---|
| `paseo-apa` | `launch` / `await` / `cancel` / `prepare` for the declaration. Needs Python 3.9+ (standard library only) and the `paseo` CLI (written against 0.17–0.21). |
| `paseo-apa-usage` | Called by `launch` and `await` / `cancel`; writes `<run_dir>/usage.json` (token totals of the run) from what the agents recorded on disk. Optional: without it runs just report no usage. |
| `declaration.example.json` | A declaration to start from: placeholders for providers and machines. Checked against the kernel's parser by `go test ./plugins/paseo`. |
| `install.sh` | Links both scripts into `~/.local/bin` (`PASEO_APA_BIN_DIR` to change). |

## Install

```sh
sh plugins/paseo/install.sh            # prints the links it set (use their absolute paths in the declaration)
```

`deploy/launchd/update.sh` re-points existing links with each release (`install.sh --if-linked`); a host without them is left alone. Copy the two files instead if you prefer; keep them side by side (`paseo-apa` finds `paseo-apa-usage` next to itself).

APA starts the scripts with a minimal environment (`PATH`, `HOME`, …). If `paseo` is not on that `PATH` (a launchd or systemd service often lacks `~/.local/bin`), set its path in the settings file below.

## Configure

**Settings file** `~/.config/paseo-apa/config.json` (all keys optional; `PASEO_APA_CONFIG` names another file for manual runs; environment variables of the APA service never reach the scripts, so settings live here; a file that is not valid JSON fails the call with exit 1 and the parse error):

```json
{
  "paseo": "/usr/local/bin/paseo",
  "remote_cwd": {"machine-a:6767": "/srv/work"},
  "usage_remotes": ["machine-a"],
  "hermes_home": "~/.hermes"
}
```

| Key | Meaning | Default |
|---|---|---|
| `paseo` | The Paseo executable. A wrapper that passes unknown arguments through works too (for instance one that expands `--profile` from a profile list; then declare `profile` instead of `provider` in `executor_args`). | `paseo` on `PATH` |
| `remote_cwd` | Working directory per `--host` value, for a remote run that has no project repository (see below). Set it for every remote host that runs such work. | none: falls back to the remote user's home directory via `ssh <host> pwd` (fails fast if unreachable/unconfigured instead of passing this machine's directory) |
| `usage_remotes` | ssh aliases of remote machines to ask for usage when this machine has no record of the run. | none |
| `hermes_home` | Where Hermes keeps `profiles/<name>/state.db`, to count Hermes-backed agents. Read on the machine that ran the agent. | `~/.hermes` |

**Declaration.** Copy `declaration.example.json`, replace the placeholders, and set the three `/home/user/.local/bin/paseo-apa` paths to the absolute path `install.sh` printed (APA runs the program without a shell, so `~` is not expanded). Submit it with `apa declare <file>` (or drop it into the host's `declarations/` directory); it takes effect after you confirm it on the Web (main document §14.12).

**Executors, i.e. how an executor points to the scripts.** The declaration's `headless.command`, `await` and `cancel` name `paseo-apa`; each entry of `executors` is one place to run: `handle.provider` (or `handle.profile`) becomes `--provider` (`--profile`) through `executor_args`, `handle.host` becomes `--host <host:port>` for a remote Paseo daemon, and `kind: remote-agent` marks the remote ones. Models and thinking levels you list under `overrides.*.choices` are offered on the Executors page.

`steer` and `inspect` in the example call `paseo` directly through `/bin/sh`: write the absolute path there too when `paseo` is not on APA's `PATH`.

## What the scripts do

- **`launch <run_dir> <run_id> run …`** starts `paseo run` (the declaration's `--label apa_run=<run_id>` is how every other command finds the agent), then writes `usage.json`. For remote hosts (`--host`), when `<run_dir>` contains read-only companion files (`guideline.md`, `report-schema.json`, `materials/**`), `launch` streams them over ssh into `~/.apa/runs/<run_id>/` on the remote host (pruning directories older than 7 days) and rewrites those file paths in the prompt so the remote executor can read full documents directly without APA credentials; `--output-schema` keeps its local path, since `paseo run` reads the schema on this machine. `--apa-prompt-file=<path>` (e.g. `{run_dir}/prompt.md`) reads the prompt from that file instead of `{prompt}`; the example declaration passes `--apa-prompt-file={prompt_file}` followed by `{prompt}`: APA leaves `{prompt}` out for a flow turn (which has the file), and a run that is not a flow turn gets an empty flag and the prompt inline; a prompt over 64 KiB (Linux refuses one argument over 128 KiB) is written to `<run_dir>/prompt.md` (for `--host`: `~/.apa/runs/<run_id>/prompt.md` there) and paseo gets a short prompt that tells the agent to read it. `paseo run` exiting 0 for an agent that ended in error is not a success: the agent's error is printed on stderr. If `paseo run` breaks while the agent keeps running (a steer interrupting the stream, a daemon hiccup), it checks the agent and carries on as `await` instead of reporting a failure.
- **`await <run_id> [--host H]`** finds the agent by label and waits for it. **The result is read from the daemon**: after the agent has finished, `await` prints `{"agentId": …}` and the agent's last reply (the last `assistant_message` of `paseo logs --filter text`), the report object when that reply contains one. If the last message is the user's own input, so the agent stopped without answering it, `await` exits 1; so does an agent that ended in error without a report, with its error on stderr: the one its last turn failed with (`paseo wait --json`), else the last `error` item of its timeline (`paseo logs --filter errors`), also when the timeline itself cannot be read. It reads no local report file, so a run that finished while APA was down, or one APA lost track of in a restart, is collected the same as one that is still running. An agent that is still running is waited for, reconnecting on interrupted waits; steering a run, or the agent waiting on a permission, does not end the wait early. When several agents carry the label (a repeated launch), the one that is running is used, else one that is not closed, the newest first.
- **`cancel <run_id> [--host H]`** stops every agent carrying the label, also when stopping one of them fails (the failure is the exit code).
- **`prepare [--host H] --apa-repo URL --apa-item ID`** makes (and prints) the working directory a launch would use on that machine; to warm a machine up or check it.

**Working directory** of a launch, first match: an explicit `--cwd`; the project's checkout for that machine (`--apa-checkout`); a per-item git worktree `~/.apa/workspaces/worktrees/<owner>/<repo>/<item>` on branch `apa/<item>` off the remote's default branch (or off `--apa-base`, the flow's base or integration branch that APA passes: a branch the remote does not have fails the launch, except the turn's own integration branch before the first unit created it, by `turn-input.json` in the run directory, when the worktree starts from the flow's base branch or, without one, the default branch; when the remote already has `apa/<item>` itself, a new worktree continues from it, so work pushed from another machine is kept), from a cached clone `~/.apa/workspaces/repos/<owner>/<repo>` (`--apa-repo` and `--apa-item`; only git runs, over ssh with the host name as alias for a remote daemon; a relaunch reuses the worktree and, when it holds no uncommitted changes or unpushed commits, resets it to `origin/apa/<item>` so a branch rebased elsewhere is followed, while one with local work is only fast-forwarded and otherwise fails the launch; git work on one repository is serialized per machine by a lock under `~/.apa/workspaces/locks/`, `flock` locally and `flock` or a `mkdir` lock over ssh; other worktrees of the repository that are clean, fully pushed and unused for 7 days are removed, keeping their branches; an empty repository fails with a message saying so); otherwise `remote_cwd` for that host. The `--apa-*` flags come from the declaration's `remote_args` and are never passed to paseo. Clone URLs and item ids that git or ssh could read as options are refused.

**Exit codes** (the declaration's `exit_codes`; anything else is passed through from paseo as a real failure): `75` the daemon is unreachable, timed out or answered nothing — APA retries with backoff and never fails or cancels the run for it; `4` the agent exists but its process is gone, so its timeline cannot be read; `3` no agent carries the label, so the launch never reached the daemon and APA launches again; `2` paseo rejected the launch for a reason no retry fixes (invalid option, unknown provider or model, authentication, a bad `--cwd`), never taken for the daemon being away or a provider limit; `1` with the provider's error on stderr for a rate limit or quota (the declaration's `exit_output.capacity`), else a real failure.

## Check

`python3 paseo-apa --selftest` and `python3 paseo-apa-usage --selftest` need no daemon (fake paseo answers, fake git, fake agent records); `go test ./plugins/paseo` runs both and parses the example declaration. `paseo-apa await run_unknown` against a live daemon exits 3.

## Remove

`rm ~/.local/bin/paseo-apa ~/.local/bin/paseo-apa-usage`, and remove the declaration on the Web. Runs already started keep running under Paseo.
