# How APA and Agent memory divide the work

Chinese version: [简体中文](memory.zh-CN.md)

APA is the context library for your working context: projects, items, progress and discussion, decisions, project guidelines and materials are all in the ledger, and any connected Agent uses `apa` commands to drill down step by step to what it needs. Many Agents also have their own memory: some use memory files built into the host, others an external memory service (such as Hindsight). The two coexist, each handles its own half, and neither replaces the other.

## What belongs where

| Content | Where it goes | Why |
|---|---|---|
| The current state, history, progress, decisions and trail of projects and items | APA | The ledger is the single source of truth, so what you read is the current state; task state in memory goes stale and conflicts with the ledger |
| Project conventions you have confirmed (how this project is done, the rules to follow) | APA's project guideline | A guideline takes effect after you confirm it, is versioned, is rendered into the repository's AGENTS.md, and can be read by any other Agent you connect |
| Environment facts you are willing to write up (services, directories, machines) | APA materials, or leave them in memory | In APA they are visible, editable and versioned; in memory they need no writing up |
| Your personal preferences, communication habits and personal background | The Agent's memory | APA does not keep personal memory or persona profiles, and does not infer a profile from conversations |
| The Agent's own lessons learned | The Agent's memory | Unrelated to your working context |

## When an Agent checks APA first

The standing instructions (`apa guide --template`, installed automatically by the plugin) already say: whenever something concerns your work, past or present, the Agent first checks APA with `apa search <terms>`, then looks at its own memory; item state it finds is not copied into memory. The lookup steps are:

1. `apa search <terms>`: ranked by relevance across projects, in Chinese or English, whole sentences work too; it can be filtered by project, phase, time and type.
2. `apa item show <id>`: the summary, the first 2000 characters of the body, and the 5 most recent progress entries; for earlier progress use `apa item thread <id>`, and for the trail use `apa why <id>`.
3. When it doesn't know what to look for, it drills down step by step: `apa project list` → `apa project show <id>` (counts per phase, recent items, this project's guideline) → `apa item list --project <id>`.

The output of every step is capped, and `next` gives the command for the next level down.

## How project conventions get into APA

When you confirm a project convention in a conversation, the Agent writes it into that project's guideline (`apa material commit`). Guideline revisions always wait for you to confirm them on the Web, and do not take effect until you do. Personal preferences are not written into the guideline; they stay in the Agent's memory.

## If you also use an external memory service

APA does not read, write or call any memory service. Adjustments you may make on the memory service side (all optional, and you can do them one at a time):

1. Have the Agent check APA first when a question involves projects, tasks, progress or decisions (the standing instructions already say so; you can add the same sentence to the memory service's recall instructions).
2. Remove from the memory service's "what to remember" instructions the parts about task state and project progress, keeping only preferences, corrections, the personal side and assistant experience.
3. Go through cross-session project conventions already in memory yourself, and write them into the guideline of the matching project.

## Zero-hit statistics

The "Search" field on the "Diagnostics › Status" page shows since which day how many searches ran, how many found nothing, and how many found only some of the terms (`search` in `apa health` shows the same). It is for deciding whether semantic search should be added; it is not a fault.
