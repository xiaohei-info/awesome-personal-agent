Chinese version: [简体中文](delivery-flows.zh-CN.md)

# Delivery flows

A delivery flow takes a requirement from design to merged code: APA splits it into units, runs each unit through implement → verify → review → integrate, and asks you only for the decisions that are yours. This page covers the built-in `flow` pack 2.0.0. How the flow engine works is in the design document (§7.3); here is only how to use it.

## Pick a playbook

| Playbook (Web name) | Use it when | What it does |
|---|---|---|
| `design-plan` (Design to delivery) | You start from a requirement and want the flow to write the design too | design → design review → acceptance document → decompose → plan review → you confirm → units → final acceptance → merge → release train |
| `doc-plan` (Delivery from a design) | You already have a finalized design document | An `intake` step excerpts your document into the structured design, then the same as `design-plan` from the acceptance document on. There is no design review: your document is taken as decided |
| `plan-units` (Plan & units) | The change is small and needs no design or acceptance document | plan → units → accept → merge → release train |

Each unit runs `unit-delivery`. Reviewers are always different executors from the planner and the implementer, and the verifier is never the implementer (separation of duties); if a role has no executor left that satisfies this, the flow hands back to you.

Every step of a flow keeps your project's own rules: each turn is pointed at the project guideline and at the `AGENTS.md` of the repository it works on, and the design, plan and code reviews have to answer whether they were kept and whether the work is no bigger than it needs to be (no surplus units, parallel old and new paths or heavy test scaffolding). To have a rule followed in every flow, write it in the project guideline; nothing else needs to be set.

To tell every verification and acceptance turn how your project is verified (commands, environment, what to look at), keep a project material of the kind `verify_guide` (*Verification guide*); it is optional.

## Before the first flow: executors

The playbooks name roles; a project maps each role to executors. Besides the roles your Agents already play (`planner`, `plan_reviewer`, `implementer`, `reviewer`, `acceptor`), two roles are best played by the deterministic executor `apa-verify`, which runs checks and merges without a model:

1. Build and declare it on the APA host (see [`plugins/apa-verify`](../../plugins/apa-verify/README.md) for the profile file):

   ```sh
   go build -o ~/.local/bin/apa-verify ./plugins/apa-verify
   apa-verify declare --submit
   ```

   Each action (CI check, local check, merge) is its own declaration with a fixed command. Confirm each one on the Web under Settings › Agents; the command is shown in full when you confirm.
2. On the project page, add the executors (for example `verify-ci` and `merge-git`) to the project's allowed executors.
3. In the project's automatic progression, map `verifier` to the CI or local check executor and `integrator` to the merge executor. "Fill from preset" can prefill the role pools from the pack; it writes a pending draft that you confirm.
4. If pushes and merges should happen without asking you each time, two things must both hold: your autonomy policy (*Settings › Autonomy policy*, or the project's override) sets the rows `push_branch` and `merge_own` to automatic (a new install starts at *Ask me first*, which asks for both), and the permission card of the Agent whose executor does the step has "Decide for me" open (it can be limited to projects). In `unit-delivery` the `implement` and `fix` steps push as the `implementer`, `integrate` pushes as the `integrator`, and the final `merge` merges as the `integrator`, so each of those executors' cards counts. Otherwise every push and merge is asked.

Optionally, prefix your LLM executors' declarations with the `apa-verify worktree` wrapper so every unit works in its own worktree and branch `apa/<item>` instead of the project's checkout; the plugin README shows the prefix.

## Start a flow

Create an item for the requirement in its project, then start the flow on it:

```sh
apa item add --kind task --title "Payment retries" --project <project> --phase open
apa flow start <item> --playbook design-plan
```

Every role of the playbook, and of the unit playbook it runs, needs an executor: mapped in the project (*Project settings › Automatic progression*), globally, or here with `--role`. If one is missing the start is refused and the error lists the missing roles; nothing falls back to the everyday executor. `--role <role>=<executor>` maps a role for this flow only, ahead of the project; `--budget max_fixes=<n>` and `--budget max_fixes_per_unit=<n>` set the fix budgets (defaults: 5 or 15% of the units, whichever is larger; 2 per unit).

`--model <role>=<model>` and `--thinking <role>=<level>` set what a role's turns run with in this flow; the values are the ones `apa executors` lists for the role's executors. To spend less on easy units, add the unit complexity to the role: the decompose step rates each unit `light`, `standard` or `heavy`, and a unit without settings for its complexity uses the role's own:

```sh
apa flow start <item> --playbook design-plan \
  --role implementer=<executor> --thinking implementer=high \
  --thinking implementer@light=low --role reviewer@light=<cheaper executor>
```

All of this can be changed while the flow runs. The next turn of the flow and of its units uses the new settings; the turn in flight is not stopped. An empty value removes a setting:

```sh
apa flow roles <flow> --role verifier=<executor> --thinking reviewer=low --thinking implementer@light=
apa flow amend <flow> --base-rev <n> --complexity <unit>=light   # correct a unit's rating
apa flow show <flow>                                             # "roles": who plays each role now
```

`--base <branch>` runs the flow on a branch other than the repository's default one, such as a personal branch: work starts from it and is merged back into it, never into the default branch, and no release follows. The branch must already exist on the remote.

When the project has several repositories, name the repository: `--base <repo>=<branch>`, once for each (`owner/repo` is enough). To use the same branches for every flow, set them once in the project (*Project › Repositories › Base branch*, or `apa project repos update <project> --remote <url> --base <branch>`); `--base` then overrides them for one flow, and `--base <repo>=` goes back to the default branch. If the machine APA runs on cannot reach a repository, such as one on an internal network, the flow starts anyway and the executor checks the branch: when it is missing the turn fails, and work never starts from the default branch instead.

### From a finalized design (`doc-plan`)

Register the document as a `design_source` material and relate it to the item as its basis, then start `doc-plan`. Several documents can be related; owned, repository-hosted and link materials all work:

```sh
apa material commit --from design.md --reason "finalized design" --kind design_source --title "Payment retries design" --project <project>
# or, for a document in a registered repository:
apa material add --repo <repo> --path docs/payment-retries.md --kind design_source
apa item relate <item> --to <material> --type basis
apa flow start <item> --playbook doc-plan
```

The `intake` turn reads each related document in full and only excerpts it; it does not rewrite the design. With no related `design_source`, the turn fails and the flow hands back.

## Follow the plan

On the flow's page, the **Plan** tab lists the units by depth with their state, repository and markers (Fix, Held, Parked), the fix budget used, and a collapsible revision history. Click a unit for its brief, contract, upstream and downstream units. The same from the CLI:

```sh
apa flow units <flow> [--state running] [--repo <repo>]
apa flow obligations <turn>      # what a review turn had to answer, and its verdict
```

A plan only grows or shrinks by revisions; done units never change. You can revise it from the drawer (abandon, hold, release, add a dependency, add units, submitted together as one batch) or from the CLI:

```sh
apa flow amend <flow> --base-rev <n> --hold <unit> --add-dep <upstream>:<downstream> --reason "wait for the schema change"
```

Revisions you submit from the Plan tab on the Web apply at once. `apa flow amend` uses an API key rather than your Web login, so a scope-changing revision from the CLI is handled like an Agent's: it is asked of you as a plan change question, which you answer on the Web. When an Agent's revision changes the scope (anything besides fixing a reported defect), it does not apply: you get a **plan change** question with the operations and a link to the full delta, and you choose Apply or Do not apply. Fix-only revisions apply automatically within the fix budgets.

## What you are asked

- **Confirm the plan** after the plan review (`design-plan`, `doc-plan`): the confirm step asks you to start on the plan or send it back, unless your autonomy policy settles accepting proposals (row `owner.accept.proposal`).
- **Plan changes** that alter the scope, as above.
- **Pushes and merges**, unless your autonomy policy sets `push_branch` and `merge_own` to automatic *and* the card of the Agent doing the step has "Decide for me" open (see step 4 of the setup above).
- **Hand-backs**: the fix budget is used up (raising it goes through `POST /flows/{id}/budget` with `add_fixes` or `add_fixes_per_unit`, or `apa flow budget`, which needs "Decide for me" open on the Agent's permission card, otherwise exit code 23; the flow page itself offers only *+5 turns*; to avoid it, start the flow with higher budgets, `--budget max_fixes=<n>` and `--budget max_fixes_per_unit=<n>`), the same defect came back after a fix (not converging), a fix unit itself reported an upstream defect (fixes are not chained), no executor can play a role without breaking separation of duties, or a turn kept failing.

## Defects found upstream

When a unit's review finds that the cause is in a unit it depends on, the unit is **parked** instead of reworked: it stops taking a parallel slot and waits. The parent flow's planner adds a fix unit for the upstream defect in its next increment turn, and the parked unit resumes once the fix is done. Fix units are counted against the fix budgets; the same defect returning after its fix is handed to you instead of fixed again.

## Runtime entry points and placeholders

When a change has real runtime entry points (a service, a CLI, a web page), the acceptance document declares each with how it really starts, the production dependencies it must be wired to and the boundaries the final acceptance must cross; a unit of the plan claims it and does the wiring (usually the unit that builds it; one unit may take several), the plan review checks the dependency chain is closed, and the final acceptance starts the assembled process from that entry point (running the repository's smoke command first), doubling only the outside world. A placeholder a unit has to leave for a later unit is registered as stub debt; while any is open the final acceptance and the merge do not pass, and the planner adds a unit to wire it. A placeholder a review or the final acceptance finds unregistered is sent back as an ordinary blocking finding.

## Accepting a result that did not pass

Some blockers cannot be fixed, for example acceptance flows that need a real outside environment nobody has here. The planner asks whether you accept them, and the question lists which blockers each option waives. Once you accept, those blockers (and only those) no longer hold a gate, and the flow goes straight on to the merge without judging the same change again; the flow keeps who answered and when. Blockers not listed, stub debt and merge conflicts are not affected. When a step sends the work back again although the plan has not changed, the flow also stops and asks you: accept what holds it, go on, change the executor or end the flow.

## Quotas and rate limits

When an executor reports a quota or rate limit, the turn moves to another executor of the role's pool; when none is left, the flow waits until the reported reset time (or backs off up to 30 minutes) and tries again. After 12 hours in all it hands the flow back to you.

## Upgrading existing flows

The first start after upgrading converts the plans of flows in progress once (`flow.migrate_plan`): their units become plan units and their dependencies plan edges; nothing else changes. Upgrade when no planning turn is running, since a planning turn's old-format result is refused afterwards.

Going back to v0.3.13 after this upgrade needs the ledger backup taken before upgrading: the old binary cannot read the converted flows, nor the newer ledger structure. Before taking the backup check free disk space (`df -h`) and keep only the latest one or two backups, deleting old ones first. The steps are in [upgrade.md](upgrade.md).
