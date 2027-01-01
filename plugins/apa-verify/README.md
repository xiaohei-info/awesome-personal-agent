# apa-verify: deterministic executor for flows

`apa-verify` checks one thing for a flow step and prints one turn result, and also provides the `worktree` wrapper that isolates flow runs into per-item git worktrees. It is not an Agent: it calls no model, holds no APA key and never writes the ledger. The kernel starts the verifying subcommands like any headless executor whose declaration sets `headless.report: stdout`, and records the last JSON object on stdout as the turn result through the usual `flow.report` checks (main document §11.5, Appendix A.2 "Deterministic executors"). A playbook names a role such as `verifier` or `integrator`; the project maps that role to one of the executors below in `role_executor`. Nothing in the kernel, the packs or the playbooks knows this program.

## Build and install

```sh
go build -o ~/.local/bin/apa-verify ./plugins/apa-verify
```

APA starts the program without a shell, so declarations name it by absolute path (`declare` fills it in).

## Subcommands

Every verifying subcommand takes `--input <turn-input.json>` (the kernel's `{turn_input}`) and `--run-dir <dir>` (`{run_dir}`).

| Subcommand | What it checks | Pass | Fail | Pending |
|---|---|---|---|---|
| `ci [--required-only] [--none-after 10m] [--api-url <url>]` | The checks (check runs and commit statuses) on the head of `apa/<item>` in `repo`, and whether its open pull request into its target (a unit turn: `integration`; else `base_branch`, else `flow_base`, else the default branch) can merge. With `--required-only`, only the checks the base branch requires count; a required check not reported yet is pending (with none required, all checks count) | All counted checks succeeded, were neutral or skipped | Any counted check failed; no checks at all `--none-after` past the head commit; the pull request has a merge conflict (`conflict:` finding) | Otherwise, including mergeability still being computed |
| `run --script <path> [--sandbox host\|container --image <img> [--runtime docker]] [--timeout 30m] [-- <args>]` | Runs the script in a temporary detached worktree of `apa/<item>` as freshly fetched from `origin` in `checkout` (a local branch behind it takes the remote; diverged branches take the remote; commit dates never decide; without an `origin` remote the local branch); a relative script path is inside the worktree. When the turn input carries `unit.scope`, the files `git diff --name-only <base>...<head>` lists against `base_branch` (else `integration`) must each equal or lie under a scope key, before the script runs | Exit 0 | Non-zero exit or time limit reached (the whole process group is killed); `unpushed:<sha8>` when `apa/<item>` has local commits `origin` lacks; `scope:<sig8>` listing the files outside the scope | — |
| `probe --url <url> [--expect-status <code>]` or `probe --script <path> …` | An HTTP GET (no redirects followed; any 2xx, or the given code), or a reconciliation script run like `run` (in an empty temporary directory when the turn has no checkout) | Expected status / exit 0 | Anything else, including no response | — |
| `merged` | Read-only: in a bare mirror of every repository, whether the source head is in the target branch, by ancestry or by the squash trailers `APA-Merged-Branch` and `APA-Merged-Head`. A unit turn checks `apa/<item>` into `integration`; a parent flow turn checks `integration` into each repository's base branch (`repos`; its entry in `flow_bases`, else `flow_base`, else its default branch) | Merged everywhere | — | Some repository not merged yet |
| `merge [--strategy merge\|ff-only\|squash] [--flow-via git\|pr]` | Merges, one repository after the other: a unit turn merges `apa/<item>` into `integration` (always with git); a parent flow turn merges `integration` into each repository's base branch (its entry in `flow_bases`, else `flow_base`, else its default branch); a missing integration branch is created from the same branch. Per repository: fetch the mirror → already merged (the `merged` rule) is a pass without pushing, so a repeated turn skips what an earlier one merged → if the `verification` of the verify or acceptance step (`verify`, `accept`, `final_accept`) names a head (`…=pass@<sha>`), or the `review` step reported a `reviewed_commit`, and the source head is another one, `head_moved:<sha8>` (with several repositories only the checks naming the repository count, and `reviewed_commit`, which names none, is not compared) → merge in a temporary detached worktree of the mirror (`merge` makes a merge commit, `ff-only` only fast-forwards, `squash` makes one commit; merge and squash commits carry the `APA-Merged-Branch` and `APA-Merged-Head` trailers) → `git push origin HEAD:refs/heads/<target>`; a non-fast-forward push is fetched and redone once → the target is fetched again and checked like `merged`. With `--flow-via pr` a parent flow turn reuses or opens the pull request `integration` → that branch with the platform's official CLI, merges it (`--merge` or `--squash`, the trailers in the body, `--match-head-commit`) once the platform reports it clean (mergeable and required checks passed) and waits until the target contains it; `ff-only` is not available there | Merged everywhere; evidence per repository: `how`, merge commit, push result or pull request | Conflict: `conflict:<sig8>` of the conflicting paths and the target head (a non-fast-forward under `ff-only` is a conflict too), nothing resolved or pushed; `head_moved:<sha8>`. The first repository that does not pass ends the run | Pushed twice and rejected twice; with `--flow-via pr`, the platform not at the source head yet, checks running or failing (`UNSTABLE`), required checks or reviews missing, or mergeability not computed yet |
| `worktree [--item <id>] [--repo <remote>] [--checkout <dir>] [--base <branch>] [--worktrees-dir <dir>] -- <program> [args…]` | Wrapper for LLM executors (not a verifying subcommand): passes through in the current directory when `--item` is empty (or both `--repo` and `--checkout` are empty); otherwise prepares or reuses `<worktrees-dir>/<repo-key>/<item>` on branch `apa/<item>` (a new one starts from `--base`; a base branch that does not exist is exit code 2, except an integration branch no unit has created yet, which stands for the default branch), reclaims idle/excess worktrees, holds a per-worktree lock while `<program>` runs, forwards stdio and signals, and returns the child's exit code unchanged | — | — | — |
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

`<sig8>` is the first 8 hex digits of the SHA-256 of the check name, the sorted failing jobs or test cases (Go `--- FAIL:` and package `FAIL` lines, pytest `FAILED` lines) and the first error line with times, absolute path prefixes, hex ids and numbers removed. The same failure coming back after a fix keeps its id, so the flow's fingerprint breaker hands it to the owner; a new failure of the same check gets a new id and counts against `max_again`. A merge conflict found by `ci` is `conflict:<sig8>` of the base branch and its head commit; one found by `merge` is `conflict:<sig8>` of the sorted conflicting paths and the target head's short SHA, so the same hot files conflicting on a newer integration head are a new conflict (with `--flow-via pr` they are found by a local trial merge).

## Declarations

Each action is its own declaration with a fixed argv, confirmed by the owner on the Web; `executor_args` and handles are not used. `declare` reads the profiles of this host from `~/.config/apa-verify/config.json` (without the file it declares only the standard CI check):

```json
{"profiles": [
  {"harness": "apa-verify-ci", "executor": "verify-ci", "label": "CI check", "name": {"zh": "CI 核验", "en": "CI check"},
   "args": ["ci", "--required-only"]},
  {"harness": "apa-verify-local", "executor": "verify-local", "label": "Local check",
   "args": ["run", "--script", "scripts/check.sh", "--sandbox", "container", "--image", "<image>"]},
  {"harness": "apa-merge", "executor": "merge-git", "label": "Deterministic merge", "name": {"zh": "确定性合并", "en": "Deterministic merge"},
   "args": ["merge", "--strategy", "merge", "--flow-via", "git"]},
  {"harness": "apa-verify-probe", "executor": "verify-probe", "label": "Health check",
   "args": ["probe", "--url", "https://<service>/health"]}
]}
```

`args` are checked against the verifying subcommands (`ci`, `run`, `probe`, `merged`, `merge`) and their flags; `declare` appends `--input {turn_input} --run-dir {run_dir}` and writes `report: stdout`, `access: {"read": []}` (the permission card stays at the default `read`), `exit_codes: {"unreachable": [75], "capacity": [76]}` and `capacity_reset: {"after_sec": "$.retry_after_sec"}`, with no `session`. The program reads no executable content from the configuration at run time.

## Worktree wrapper

To give each flow item (and each parallel unit of a flow) its own git worktree and branch `apa/<item>` instead of sharing the project's checkout directory (blueprint §2.4, §4.5, §4.6, Appendix A.2), prepend `apa-verify worktree` to an LLM harness declaration's `headless.command`:

```json
{
  "headless": {
    "command": [
      "/path/to/apa-verify", "worktree",
      "--item", "{item_id}",
      "--repo", "{repo}",
      "--checkout", "{checkout}",
      "--base", "{base_branch}",
      "--",
      "<harness-cli>", "<subcommand>", "{prompt}"
    ]
  }
}
```

How it behaves:

- **Argument forwarding**: APA's command builder (`executors.Target.Build`) expands `{item_id}`, `{repo}`, `{checkout}`, `{base_branch}` in `headless.command` and appends `no_persona`, `effort`, `output`, `access`, `remote_args`, and `resume` after the template. Because `--` terminates `apa-verify worktree`'s flags, all appended flags reach `<harness-cli>` unchanged.
- **Non-flow and `run_dir` runs**: when `--item` is empty (rule runs, schedules, non-flow background runs) or when both `--checkout` and `--repo` are empty (flow turns with `cwd_mode: run_dir` or projects without a repository), `apa-verify worktree` executes `<program>` directly in the current working directory.
- **Isolation and reuse**: for a non-empty `--item` with `--checkout`, `--item` is validated as a safe single path segment (rejecting `..`, slashes, NUL bytes, leading `-`/`.`, and `.lock`) and `--repo` is normalized into a collision-free `<repo-key>` directory name under `<worktrees-dir>` (default `<APA_HOME>/worktrees`, i.e. `~/.apa/worktrees`). If `<worktrees-dir>/<repo-key>/<item>` already exists as a valid worktree of the repository, it is reused as-is; otherwise `apa-verify` fetches `origin` (tolerating local-only repositories) under the per-repository checkout lock and creates branch `apa/<item>` from the first available start point among `origin/apa/<item>` (continuing pushed work), `origin/<base>` / local `<base>`, and the default branch.
- **Locking and stdio**: `apa-verify worktree` holds an exclusive per-worktree `flock` (`.locks/<item>.lock`) for the lifetime of the child process while holding the per-repository checkout lock only during preparation and cleanup, so distinct items in the same repository run in parallel while concurrent runs for the same item serialize cleanly. `stdin`, `stdout`, `stderr`, `SIGINT`/`SIGTERM`/`SIGHUP`, and the child's exact exit code are passed through unchanged.
- **Startup reclamation**: on every non-empty start under the repository lock, unlocked worktrees of that repository idle for more than 24 hours are removed (`git worktree remove --force` followed by `git worktree prune`; local branch `apa/<item>` is deleted only if every commit on it is already pushed to `origin` or merged into another branch). If more than 128 worktrees remain for that repository, the least-recently-used unlocked worktrees (never the current item) are evicted down to 128. A worktree with uncommitted changes, untracked files or a head no other local or `origin` branch contains is never removed, idle or not. A reused worktree is fetched and, when it is clean, on `apa/<item>` and behind `origin/apa/<item>`, fast-forwarded to it. A repository with no commits fails with a diagnostic naming it empty.
- **Harness examples**: for a local harness declaration (for example Hermes, Alma, or another local CLI wrapper), prepend `["/path/to/apa-verify", "worktree", "--item", "{item_id}", "--repo", "{repo}", "--checkout", "{checkout}", "--base", "{base_branch}", "--"]` before the existing `headless.command` elements, submit the updated declaration, and confirm it on the Web. For a cross-host executor, invoke the same wrapper on the executor's host inside its launch wrapper using the forwarded `--apa-item`, `--apa-repo`, `--apa-checkout`, and `--apa-base` values.

## Credentials, data and cleanup

- `merge` pushes with the git credentials of this host, and with `--flow-via pr` uses the platform's official CLI (`gh`) as it is logged in; what it can push to is what those credentials allow (blueprint §4.7). It works in temporary detached worktrees of the bare mirror under `tmp/`, removed after each repository.
- `ci` uses the REST API of the code hosting platform (Appendix D) with the token its official CLI holds for the repository host (`gh auth token --hostname <host>`), read per run and never stored; without one it reads public repositories unauthenticated. `run` and `merged` use the git credentials of the host.
- Under `<APA_HOME>/plugins/apa-verify/` (`APA_HOME` defaults to `~/.apa`): `tmp/` holds the worktrees of runs in progress (each run removes its own; residues of processes that are gone are removed at the next start, followed by `git worktree prune`); `mirrors/` holds one bare mirror per repository for `merged` and `merge`, fetched under a file lock; `locks/` holds per-repository checkout locks shared by `run` and `worktree`; `logs/` holds the full script output of runs without `--run-dir`, kept 14 days and 500 MB in total (expired first, then oldest first). With `--run-dir` the full output goes to `apa-verify-<check>.log` in the run directory and follows its retention.
- Under `<APA_HOME>/worktrees/<repo-key>/<item>` (overridable with `--worktrees-dir`): persistent per-item git worktrees created by `worktree`, with per-worktree locks in `.locks/`. Reclaimed on wrapper startup when unlocked and idle over 24 hours, or LRU when a repository exceeds 128 worktrees; never one holding uncommitted or unpushed work.

## Security notes

- Confirming a declaration gives its argv command execution on this host; that is the existing risk of the "Agents and executors" group (main document §14.3). Opening that group to an Agent lets it confirm new declarations.
- `--sandbox host` runs the script with the user's rights on the work branch's code. Prefer `--sandbox container` for code you have not reviewed; the choice is in the argv the owner confirms.
- The program receives no identity from APA and writes only its stdout; the kernel checks and records the result.

Replacing it changes only this directory, the deterministic executor declarations, and any harness declarations using the `worktree` wrapper prefix; the kernel, packs and playbooks stay the same.
