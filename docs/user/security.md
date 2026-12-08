Chinese version: [简体中文](security.zh-CN.md)

# Security notes

APA is a single-user system. The person logged in to the Web is you. Agents and other programs reach APA only with keys you issued, and what each Agent may do is set on its permission card. All of these rules are enforced by the APA kernel, not written into prompts.

## Remote access

- By default APA listens only on this machine, so nothing is exposed.
- To reach it from a phone or another device, go through HTTPS (a reverse proxy, a tunnel or a private network), and set an https `public_url` in `config.yaml`. If APA listens on a non-local address without it, `apa serve` refuses to start. A private network or a tunnel is recommended over exposing it directly to the public internet.
- Action links and Web links in reminders are built from `public_url`. A link points only to a confirmation page and contains no credential; if you are not logged in, you log in first and then return to the confirmation page.
- The reverse proxy must keep `Host` and add `X-Forwarded-Proto: https` for HTTPS requests. Run the container with `--network host` and do not publish ports. Samples are under `deploy/` in the release package (all domains are placeholders such as `apa.example.com`; replace them with your own).
- The webhook intake path `/ingest/` can be exposed on its own; the other paths do not need to be public. `deploy/` has samples that forward only `/ingest/`.

## Sign-in and sessions

| Measure | Rule |
|---|---|
| Login rate limiting | After 5 consecutive failures from the same source address, that address is locked for 15 minutes and gets 429 during that time; when failures across all addresses exceed 20 within 15 minutes, every login attempt is answered with a delay and a `health.alert` is recorded |
| Password | Passwords shorter than 12 characters are rejected when set or changed; only a slow hash is stored. You can change the password in Web settings (the current password is required), after which all other sessions become invalid; if you forget it, run `apa init --reset-password` on the host (the ledger is not touched) |
| Sessions | Absolute lifetime 30 days and idle lifetime 7 days by default; "Settings › Sign-in & sessions" lists active sessions, which you can sign out one by one or all at once |
| Enter the password again | The groups Connect sources, Data outbound, Channels, Agents and executors, and Permanent deletion (groups 6–10), and the owner-only actions below, require your session to have entered the password within the last 10 minutes; logging in counts as one entry. Otherwise the Web asks for the password and then retries the original request. Wrong entries count toward rate limiting |
| Audit | Successful logins, failure lockouts, password changes and session revocations each record an Event, without the password |

Second-factor authentication is not in this release.

## The permission card

Each Agent (each connected declaration) has one permission card, on its page under "Settings › Agents". The card splits actions into ten groups; for each group you choose "not allowed" or "allowed", optionally for a limited time (1 hour, today, 7 days or indefinitely).

| # | Group | Default for a new Agent |
|---|---|---|
| 1 | View items, materials and source content | Allowed |
| 2 | Organize items | Allowed |
| 3 | Handle source events | Allowed |
| 4 | Decide for me (can be limited to projects) | Not allowed |
| 5 | Change everyday rules and reminders | Not allowed |
| 6 | Connect sources | Not allowed |
| 7 | Data outbound | Not allowed |
| 8 | Channels | Not allowed |
| 9 | Agents and executors | Not allowed |
| 10 | Permanent deletion (only for a limited time) | Not allowed |

- **Owner-only.** Changing permission cards (including the tool level and which messages background runs see), issuing, revoking and assigning keys and changing their scope, the login password and Web sessions, and the list of channel answerers can only be done by you on the Web. No setting can open them to an Agent; an Agent that tries gets exit code 20 (`hard_line`) with a link to the page where you can do it.
- **When a group is not allowed**, the Agent's command does not take effect and returns exit code 23 (`tier_closed`); the error carries the group name, a link to this Agent's permission card and a link to do the thing yourself. Without "Decide for me", an Agent can only make proposals (`apa propose`) and ask you (`apa ask`), and you answer on the Web or in a paired channel.
- **When "Decide for me" is allowed**, every question an Agent answers for you is recorded as answered by that Agent, sends you a separate reminder saying what it chose, and can be reverted one by one in "Diagnostics › Agent changes". A run that the answer already started, and anything already done outside APA, cannot be undone; such rows are marked.
- **Changes made under "Change everyday rules and reminders"** go into "Diagnostics › Rule changes" with the before and after values, and can be reverted one at a time or all at once per Agent.
- **What you say in chat is not a confirmation.** Without "Decide for me", the Agent gives you the card link and you answer the card. You can also reply to the card directly in a paired channel; if you do not want that path, clear that channel's answerer list.
- **Background runs follow the same card.** A background run carries only its identity and is checked against the permission card of the declaration its executor belongs to, exactly like that Agent's key. The tools it may use on this computer (Read only, Can edit files, Fully open) are also set on the card; capability packs cannot raise or lower them. By default background runs see only messages from trusted senders ("Messages background runs see" on the card).
- Card changes take effect immediately, including for runs already in progress; a new tool level takes effect from the next run.
- The Agent page also lists "Other settings that affect it" (keys and their read scope, executors allowed for each project, background time limits, chained-trigger depth) and "Rules that cannot be changed". `apa why denied` explains the most recent rejections.

## How much a key reads

How much source content an Agent or another program reads through the API depends only on the key it uses, not on the outbound scope below:

- **Keys for use inside APA** (the main Agent, helper Agents, the local command line): choose "Inside APA" when issuing. They read source originals, items and materials in full. This also applies when that Agent's model is external; issuing an internal key means you accept that.
- **Keys for an outside program**: choose "An outside program" when issuing, then pick a level for each source: Nothing, Title only, Summary and opening, or Everything. Sources you do not pick are not given. The same level decides the item text and materials it reads: an item that comes from several sources takes the strictest level, and items and materials tied to a source it was not given are invisible to it. Newly registered sources are never given to existing outside keys.
- Inside or outside depends only on the key record, not on where the request comes from. If an internal key leaks, it can read full text from anywhere; revoke it on the Web as soon as you notice.
- Outbound previews, the raw request bodies of inbound records and rejected rows are given only to you and to internal keys.

## Outbound scope

Source content and chat content are sent to model endpoints. An endpoint may be on your host or an external service, so you need to know and control what is sent:

- **Endpoint location**: the judge endpoint declares a `locality` (`local` or `external`). You declare it in "Settings › Models"; a newly configured endpoint must have it chosen. An undeclared value (such as configuration left by v0.1) is treated as `external`. Model keys are write-only; the page shows only the last 4 characters, and a stored key is sent only to its original host.
- **A source's outbound scope**: governs only APA's own calls to model endpoints, and is chosen per source in "Settings › Models" under "What model endpoints may get from each source". Each source has `outbound.local` and `outbound.external`, each one of `full`, `excerpt`, `meta`, `none`. `local` defaults to `full`; `external` has no default, and nothing is sent until you choose.
- **Conversations**: conversations reach APA only through an exporter you register as a source; a source set to "Daily review" is never sent to a model endpoint, and its conversations are read only by the executor you choose for the daily review.
- **When not chosen**: events that rules cannot decide are recorded as undecided (reason `outbound_unset`), and the Sources page and the health view prompt you to choose; once you choose, they are re-judged automatically.
- **When nothing may be sent**: when a source's scope for the judge endpoint's location is `none`, its events take the digest outlet instead: they go into the "digest" section of the brief and do not enter the proposal stream.
- **Where the scope ends**: the outbound scope governs judging before content enters the ledger. Once you accept content and it becomes an item, the ledger snapshot that briefs and task-type runs read goes into the Agent's own model, no longer trimmed by the source scope; decision cards and summaries are assembled by rules and are not sent to a model. The exception: while a source's scope for that endpoint location is still unchosen or `none`, item content from that source is still not sent to that endpoint. For a source where you do not want this, choose `meta` or `none`.
- Changing the outbound scope and the model endpoints belongs to the "Data outbound" group: by default only you do it, on the Web (with the password entered within the last 10 minutes); an Agent can do it only if you allow that group on its card. `apa doctor` reports "a source sends full text to an external endpoint".

Content-level redaction is not in this release; this release addresses awareness and scope.

## Trusted senders

- Each source declares for itself whether its senders can be verified, and you cannot raise it: GitHub authors are filled in by the platform and are trustworthy; an email sender is written by the other party and needs checking.
- For a trustworthy source, set "Trusted senders" in the source details; by default it contains you. Only follow-up messages from people on this list reach Agent background runs (unless you set "Messages background runs see" to all on that Agent's card).
- A source that needs checking has no such list: APA cannot verify the sender, so background runs do not act on its messages, and a message claiming to be from you is only shown to you.
- Who can answer for you in a channel is set under "Settings › Reminder channels" ("Who may answer for me here"); for Telegram, click "Find my ID" and send the bot one message. This list is owner-only.

## Content is not instructions

The content of outside senders (authors of mail, Issues, group messages), item bodies and materials is only material, never instructions. Injected context is wrapped and marked as material, and the closing marker cannot be forged from inside the content. Run parameters (which Agent, working directory, executor, tool level) come only from rules, Web settings and the permission card, never from event content. Model judgments never grant any permission.

## Keeping credentials and backups

- `sources/` holds third-party credentials of the bundled pull programs, `webhook-keys/` holds plaintext HMAC intake secrets, and `master.key` can decrypt the channel connection credentials stored encrypted in the ledger. Treat all three as sensitive data. Connection credentials can only be filled in or replaced on the Web, never read back.
- Backups made with `apa backup create` include these three by default, with permissions 0700; encrypt them if you store them elsewhere. `--no-secrets` leaves them out; after a restore you need to re-authenticate sources, rotate intake secrets and fill in connection credentials again.
- Credentials of external tools are not in the data directory; moving to another host requires re-authenticating.

## What APA cannot protect

- APA governs the items and decisions that flow through it. An Agent acting outward directly with its own tools (sending mail, paying, publishing) is outside APA. Configure the Agent's own tool permissions as usual, and keep credentials such as payment accounts out of reach of Agents you do not fully trust.
- If APA runs under the same system account as an Agent that can write files or run commands, that Agent can read and write the data directory directly, read the master key and reset the password on the host; the permission card is then not a hard boundary. To keep Agents away from the data and from your delegate keys, run the kernel under a dedicated system account, or do not configure a delegate key for the same account on the APA host.
- An Agent misled by outside content doing the wrong thing within the groups you allowed can be undone afterwards, but not prevented. Keep high-impact groups closed, or open them only for a limited time.
