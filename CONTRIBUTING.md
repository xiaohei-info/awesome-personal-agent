# Contributing to APA

Thanks for your interest. The fastest way in is a plugin: a data source, an Agent harness adapter or a notification
channel. Issues that are ready to pick up are labelled
[`good first issue`](https://github.com/xiaohei-info/awesome-personal-agent/labels/good%20first%20issue) and
[`help wanted`](https://github.com/xiaohei-info/awesome-personal-agent/labels/help%20wanted).

Be kind and constructive in issues and reviews; assume good intent.

## Before you start

- Read [`AGENTS.md`](AGENTS.md). It holds the architecture red lines and engineering rules, and applies to human and AI
  contributors alike.
- The [design documents](docs/README.md) are authoritative: `docs/` > `AGENTS.md` > code > `README.md`. If the code and
  the design disagree, the design is changed first. A change in behavior updates `docs/` in the same pull request
  (the table under "Documentation maintenance" in `AGENTS.md` says which section).
- For anything larger than a small fix, comment on the issue (or open one) first, so we can agree on the shape before
  you write code.

## Development setup

| Tool | Version | Used for |
|---|---|---|
| Go | as pinned in [`go.mod`](go.mod) | kernel, CLI, sources, connectors, tests |
| Node.js | 22 | the Web console in `web/` |
| Python 3 + `pytest`, `sqlite3` CLI, a git identity | any recent | only for the end-to-end tests (Hermes plugin contract tests, ledger checks) |

```bash
git clone https://github.com/xiaohei-info/awesome-personal-agent.git
cd awesome-personal-agent
npm --prefix web ci
```

### Build and test

These are the commands CI runs on every pull request (`build` job in
[`.github/workflows/ci.yml`](.github/workflows/ci.yml)); run them before you push:

```bash
npm --prefix web run build                 # type-check and build the Web console
npm --prefix web run test -- --run src/app # Web unit tests
go build ./...
go test ./...                              # unit tests, including the site/ homepage checks
go run ./tools/redline                     # architecture red-line check
.github/e2e/pkgs.sh check                  # every e2e package is listed in a group
```

CI runs on Linux. On macOS, `TestPromptHangChildStaysAliveAndNeverReceipts` in `tests/doubles/stubharness` fails
because it reads `/proc`; everything else is expected to pass. Known end-to-end failures, some of them local to macOS,
are listed in [`docs/known-failures.md`](docs/known-failures.md).

The smoke end-to-end tests (`e2e-smoke` job) start a real `apa serve`, so build the Web console first:

```bash
go test -tags e2e -count=1 -timeout 12m $(.github/e2e/pkgs.sh smoke)
```

The full end-to-end suite runs only for releases. A new e2e package must be added to one of `.github/e2e/full-*.txt`;
flow-level cases also go into `smoke.txt`.

### Run a local instance

Use a throwaway data directory so you never touch a real one:

```bash
go build -o bin/apa ./cli/apa
export APA_HOME=$(mktemp -d)
printf '%s\n' 'a-local-dev-password' | bin/apa init --password-stdin
bin/apa serve                              # prints the local address; open it and sign in
```

`apa init` writes `config.yaml` into `APA_HOME` with `listen: 127.0.0.1:7777`; if you already run APA on this machine,
change the port there before `apa serve`. The CLI takes its address and key only from key files under `APA_HOME`
(`apa login`, or `apa login --as <name>` plus `--as <name>`) and refuses to run while `APA_URL` or `APA_TOKEN` is set, so
point `APA_HOME` at your development instance and unset those two if your shell still exports them.

## Branches, commits and pull requests

- Fork the repository, branch from the latest `main`, and open the pull request against `main`. `main` only changes
  through pull requests.
- Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/): `<type>(<scope>): <description>`
  with `feat`, `fix`, `docs`, `refactor`, `test`, `build`, `ci` or `chore`; the scope is a module or directory, such
  as `fix(sources/rss): …`. Mark breaking changes with `!` and say what they break.
- One commit does one thing.
- Never commit credentials, tokens, personal names or e-mail addresses, host names, local paths or internal addresses.
  Use placeholders in examples and strip metadata from images.
- In the pull request, say what changed and why (point to `file:function`), how you verified it, and what you did not
  verify. The template asks for this.
- CI must be green (`build` and `e2e-smoke`) before a pull request is merged.
- Repository docs, design notes and new code comments are in English. User docs under `docs/user` and the README also
  have a Chinese version (`*.zh-CN.md`); if you cannot write it, say so and a maintainer will add it.

## Building a plugin

### Data source

A source is a program that reads one JSON document on stdin and prints events as JSON lines on stdout, with the new
cursor on the last line. The contract is in [§9.2 Execution contract](docs/solution-design.md#92-execution-contract);
exit codes say whether a failure is temporary (1), needs a re-login or a config fix (2), or is permanent (3).

**Your own script** needs no change to this repository. A minimal one:

```python
#!/usr/bin/env python3
import json, sys

req = json.load(sys.stdin)              # {"source_id", "config", "cursor", "window", "run_id", "credentials_path"}
since = req.get("cursor") or ""
# fetch what is new since `since` here; this example emits one fixed event
print(json.dumps({"id": "demo-1", "type": "note.created", "subject": "Hello from my source",
                  "occurred_at": "2026-12-01T09:00:00Z", "summary": "One line about it"}))
print(json.dumps({"cursor": "demo-1"}))
```

Try it with `echo '{"source_id":"src_demo","config":{}}' | python3 my_source.py`, then register it as a custom script
on the Sources page of the Web console. `id`, `type`, `subject` and `occurred_at` are required, and `id` must be stable
so the kernel can deduplicate. Instant-messaging services have no built-in source on purpose (see
[§9.1](docs/solution-design.md#91-three-types)); collect chats with a script like this, using the `chat.window`
convention described there.

**A built-in source** ships with the release and lives in `sources/<name>/`. Copy the shape of
[`sources/rss`](sources/rss) (`source.yaml` declaration, `cmd/<program>/main.go`, the logic with tests over recorded
samples in `testdata/`). Sources wrapping an existing CLI follow
[§9.7](docs/solution-design.md#97-tool-adapters-mail-and-calendar). A new program must also be:

- listed in `bundledPull` in [`cli/serve/assemble.go`](cli/serve/assemble.go), or in `notBundled` in
  `cli/serve/serve_test.go` with a reason (the test fails otherwise);
- documented in [Appendix D](docs/appendix-d-adapters.md) (D.1 name and sender trust, D.8 how it gets the full text).

Sources are read-only, never truncate content, and never mark a sender as verified unless the platform guarantees it.

### Agent harness adapter

Hermes is the only harness supported today; its plugin in [`plugins/hermes`](plugins/hermes) is the reference.
An adapter lives entirely in `plugins/<harness>/` (harness names may not appear anywhere else; the red-line check
enforces this) and must not need kernel changes. Start with:

- [§11.2 Integration capabilities](docs/solution-design.md#112-integration-capabilities): what a plugin provides;
- [Appendix A.1](docs/appendix-a-harness.md#a1-plugin-implementation-conventions): conventions for each capability;
- [Appendix A.2](docs/appendix-a-harness.md#a2-headless-run-declaration): the headless run declaration that lets APA
  start the Agent in the background;
- [Appendix A.6](docs/appendix-a-harness.md#a6-how-the-remaining-harnesses-would-be-integrated-research-findings):
  research notes and the field-verification items (`MEAS-H2-*`) for Claude Code, Codex CLI, Gemini CLI, OpenCode, Pi
  and OpenClaw.

Report what you verified on the real harness back into Appendix A.

### Notification channel

Two ways to reach the owner's phone or chat:

- **Built-in connector** in `connectors/<type>/`: a `connector.yaml` declaration plus a `conn.Plugin` that implements
  `Send` and `Test` (and `Listen` if it can take answers), from
  [`kernel/outcall/conn`](kernel/outcall/conn/conn.go). [`connectors/bark`](connectors/bark) is a small, standard
  library only example. Add it to `builtinConnectors` in [`cli/serve/assemble.go`](cli/serve/assemble.go) and to
  [Appendix D](docs/appendix-d-adapters.md).
- **Channel ext**: a separate program that talks to APA over HTTP only, claiming deliveries and relaying answers.
  [`ext/telegram`](ext/telegram) is the example; `apa ext check` tests the protocol.

Both follow [§10.3 Channel interface and ext contract](docs/solution-design.md#103-channel-interface-and-ext-contract).
Vendor names belong only in the plugin's own directory and in Appendix D.

## Questions and bugs

Use the [issue templates](https://github.com/xiaohei-info/awesome-personal-agent/issues/new/choose). Leave out
credentials, tokens and personal data from logs and screenshots.
