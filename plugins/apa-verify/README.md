# apa-verify: deterministic executor for flows

`apa-verify` checks one thing for a flow step and prints one turn result. It is not an Agent: it calls no model, holds no APA key and never writes the ledger. The kernel starts it like any headless executor whose declaration sets `headless.report: stdout`, and records the last JSON object on its stdout as the turn result through the usual `flow.report` checks (main document §11.5, Appendix A.2 "Deterministic executors"). A playbook names a role such as `verifier`; the project maps that role to one of the executors below in `role_executor`. Nothing in the kernel, the packs or the playbooks knows this program.

## Build and install

```sh
go build -o ~/.local/bin/apa-verify ./plugins/apa-verify
```

APA starts the program without a shell, so declarations name it by absolute path (`declare` fills it in).

## Subcommands

Every verifying subcommand takes `--input <turn-input.json>` (the kernel's `{turn_input}`) and `--run-dir <dir>` (`{run_dir}`).

| Subcommand | What it checks | Pass | Fail | Pending |
|---|---|---|---|---|
| `ci [--required-only] [--none-after 10m] [--api-url <url>]` | The checks (check runs and commit statuses) on the head of `apa/<item>` in `repo`, and whether its open pull request into `base_branch` (default branch when empty) can merge. With `--required-only`, only the checks the base branch requires count; a required check not reported yet is pending (with none required, all checks count) | All counted checks succeeded, were neutral or skipped | Any counted check failed; no checks at all `--none-after` past the head commit; the pull request has a merge conflict (`conflict:` finding) | Otherwise, including mergeability still being computed |
| `run --script <path> [--sandbox host\|container --image <img> [--runtime docker]] [--timeout 30m] [-- <args>]` | Runs the script in a temporary detached worktree of the newer of the local and remote `apa/<item>` in `checkout`; a relative script path is inside the worktree | Exit 0 | Non-zero exit or time limit reached (the whole process group is killed) | — |
| `probe --url <url> [--expect-status <code>]` or `probe --script <path> …` | An HTTP GET (no redirects followed; any 2xx, or the given code), or a reconciliation script run like `run` (in an empty temporary directory when the turn has no checkout) | Expected status / exit 0 | Anything else, including no response | — |
| `merged` | Read-only: in a bare mirror of every repository, whether the source head is in the target branch, by ancestry or by the squash trailers `APA-Merged-Branch` and `APA-Merged-Head`. A unit turn checks `apa/<item>` into `integration`; a parent flow turn checks `integration` into each repository's default branch (`repos`) | Merged everywhere | — | Some repository not merged yet |
| `merge [--strategy merge\|ff-only\|squash] [--flow-via git\|pr]` | Merges, one repository after the other: a unit turn merges `apa/<item>` into `integration` (always with git); a parent flow turn merges `integration` into each repository's default branch. Per repository: fetch the mirror → already merged (the `merged` rule) is a pass without pushing, so a repeated turn skips what an earlier one merged → if the verify step's `verification` names a head (`…=pass@<sha>`) and the source head is another one, `head_moved:<sha8>` → merge in a temporary detached worktree of the mirror (`merge` makes a merge commit, `ff-only` only fast-forwards, `squash` makes one commit; merge and squash commits carry the `APA-Merged-Branch` and `APA-Merged-Head` trailers) → `git push origin HEAD:refs/heads/<target>`; a non-fast-forward push is fetched and redone once → the target is fetched again and checked like `merged`. With `--flow-via pr` a parent flow turn reuses or opens the pull request `integration` → default branch with the platform's official CLI, merges it (`--merge` or `--squash`, the trailers in the body, `--match-head-commit`) once the platform reports it clean (mergeable and required checks passed) and waits until the target contains it; `ff-only` is not available there | Merged everywhere; evidence per repository: `how`, merge commit, push result or pull request | Conflict: `conflict:<sig8>` of the conflicting paths (a non-fast-forward under `ff-only` is a conflict too), nothing resolved or pushed; `head_moved:<sha8>`. The first repository that does not pass ends the run | Pushed twice and rejected twice; with `--flow-via pr`, the platform not at the source head yet, checks running or failing (`UNSTABLE`), required checks or reviews missing, or mergeability not computed yet |
| `declare [--config <file>] [--bin <path>] [--submit [--apa apa] [--as <agent>]]` | Prints, or submits with `apa declare -`, one declaration per profile | | | |

Pending blocks inside the run first, polling every `--poll` (30 s) for at most `--block` (600 s) and never past the turn deadline minus 60 s; if still pending it reports `wait` until 60, then 120, then 300 seconds later (the count is read back from the step's previous result in the turn input, so the program keeps no state between turns). The flow's `max_idle` and `max_turns` bound how long a step can wait.

### Output and exit codes

| Outcome | Exit | stdout (last line) |
|---|---|---|
| pass | 0 | `{"conclusion":"advance","summary","verification":"<check>=pass@<head>; …","evidence":[…],"progress":{"progressed":true}}` |
| fail | 0 | `{"conclusion":"again",…,"findings":[{"id":"<check>:<sig8>","severity":"blocker","status":"open","evidence":"<failure summary or log tail>"}],"progress":{"progressed":true}}` |
| pending | 0 | `{"conclusion":"wait","wait":{"until":"<RFC 3339>"},…,"progress":{"progressed":false}}` |
| cannot verify (usage, configuration, missing branch or repository, credential refused) | 2 | — |
| temporarily unreachable (network, 5xx) | 75 | — (`exit_codes.unreachable`) |
| rate limited | 76 | `{"retry_after_sec": n}` (`exit_codes.capacity`, `capacity_reset.after_sec`) |

`<sig8>` is the first 8 hex digits of the SHA-256 of the check name, the sorted failing jobs or test cases (Go `--- FAIL:` and package `FAIL` lines, pytest `FAILED` lines) and the first error line with times, absolute path prefixes, hex ids and numbers removed. The same failure coming back after a fix keeps its id, so the flow's fingerprint breaker hands it to the owner; a new failure of the same check gets a new id and counts against `max_again`. A merge conflict found by `ci` is `conflict:<sig8>` of the base branch and its head commit; one found by `merge` is `conflict:<sig8>` of the sorted conflicting paths (with `--flow-via pr` they are found by a local trial merge).

## Declarations

Each action is its own declaration with a fixed argv, confirmed by the owner on the Web; `executor_args` and handles are not used. `declare` reads the profiles of this host from `~/.config/apa-verify/config.json` (without the file it declares only the standard CI check):

```json
{"profiles": [
  {"harness": "apa-verify-ci", "executor": "verify-ci", "label": "CI check", "name": {"zh": "CI 核验", "en": "CI check"},
   "args": ["ci", "--required-only"]},
  {"harness": "apa-verify-local", "executor": "verify-local", "label": "Local check",
   "args": ["run", "--script", "scripts/check.sh", "--sandbox", "container", "--image", "<image>"]},
  {"harness": "apa-verify-probe", "executor": "verify-probe", "label": "Health check",
   "args": ["probe", "--url", "https://<service>/health"]}
]}
```

`args` are checked against the subcommand's flags; `declare` appends `--input {turn_input} --run-dir {run_dir}` and writes `report: stdout`, `access: {"read": []}` (the permission card stays at the default `read`), `exit_codes: {"unreachable": [75], "capacity": [76]}` and `capacity_reset: {"after_sec": "$.retry_after_sec"}`, with no `session`. The program reads no executable content from the configuration at run time.

## Credentials, data and cleanup

- `merge` pushes with the git credentials of this host, and with `--flow-via pr` uses the platform's official CLI (`gh`) as it is logged in; what it can push to is what those credentials allow (blueprint §4.7). It works in temporary detached worktrees of the bare mirror under `tmp/`, removed after each repository.
- `ci` uses the REST API of the code hosting platform (Appendix D) with the token its official CLI holds for the repository host (`gh auth token --hostname <host>`), read per run and never stored; without one it reads public repositories unauthenticated. `run` and `merged` use the git credentials of the host.
- Under `<APA_HOME>/plugins/apa-verify/` (`APA_HOME` defaults to `~/.apa`): `tmp/` holds the worktrees of runs in progress (each run removes its own; residues of processes that are gone are removed at the next start, followed by `git worktree prune`); `mirrors/` holds one bare mirror per repository for `merged` and `merge`, fetched under a file lock; `logs/` holds the full script output of runs without `--run-dir`, kept 14 days and 500 MB in total (expired first, then oldest first). With `--run-dir` the full output goes to `apa-verify-<check>.log` in the run directory and follows its retention.

## Security notes

- Confirming a declaration gives its argv command execution on this host; that is the existing risk of the "Agents and executors" group (main document §14.3). Opening that group to an Agent lets it confirm new declarations.
- `--sandbox host` runs the script with the user's rights on the work branch's code. Prefer `--sandbox container` for code you have not reviewed; the choice is in the argv the owner confirms.
- The program receives no identity from APA and writes only its stdout; the kernel checks and records the result.

Replacing it changes only this directory and the declarations; the kernel, packs and playbooks stay the same. The worktree wrapper of the main design is not part of this program yet.
