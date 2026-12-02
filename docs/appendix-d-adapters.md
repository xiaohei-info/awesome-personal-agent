# Appendix D: Adapted tools and field-verification conclusions

> The main document names only categories, never vendors or products (see the naming convention at the start of the main document). This appendix lists the adapted tools shipped with this release, the conventions specific to each, and their field-verification conclusions. Every name that appears here sits behind an APA generic contract and is replaceable, not unique: replacing any of them changes neither the kernel, nor capability pack rules, nor the HTTP API. Harness-side details are in [Appendix A](appendix-a-harness.md).

## D.1 Tools adapted in this release

| Name in the main document | Adapted in this release | Location | Generic contract it sits behind |
|---|---|---|---|
| First harness (called Agent in the UI) | Hermes | `plugins/hermes` (`plugins/hermes/README.md`) | Harness plugin interface (main document §11.2, Appendix A) |
| Native desktop harness (called Agent in the UI) | Alma | `plugins/alma` (`plugins/alma/README.md`) | Harness plugin interface (main document §11.2, Appendix A) |
| Instant-messaging channel ext | Telegram, using a mature Bot SDK | `ext/telegram` | Channel ext protocol (main document §10.3) |
| Push channel (built-in connector plugin) | Bark (the official service or a self-hosted server) | `connectors/bark` | Channel interface (main document §10.3); field mapping and items to verify in D.5 |
| Preset for how a note vault is opened | Obsidian: `obsidian://open?vault={vault}&file={path}` (selected by default) | `web/src/features/settings-vaults` | The note vault's `open_url` template (main document §12.8). It is only a preset string in the front end; the kernel does not know it. Switching apps changes only this entry, or a custom template can be written under Advanced. Encoding parameter values as URI components is what that app's help documentation requires; it was not checked directly against an official page. Actually opening it in the app is covered by local upgrade verification L22 |
| Code hosting platform source | GitHub (`source_type: github`) | `sources/` | Source execution contract (main document §9.2) |
| Mail CLI | himalaya | `sources/` | Source execution contract, custom script (main document §9.7) |
| Calendar CLI | gog calendar (Google Calendar) | `sources/` | Same as above |
| Mail, calendar and reminders apps that come with the desktop system | The three apple-pim CLIs (macOS) | `sources/applepim` | Same as above |
| webhook verification schemes | GitHub-style, GitLab-style, Slack-style, and a generic shared token | `packs/inbound-triage` | Declarative verification schemes in capability packs (main document §9.5, Appendix C.5) |

The four pull programs for RSS/Atom, subscribed calendars (iCalendar feeds, D.9), generic HTTP JSON polling and local directory watching do not correspond to a specific product and are not in this table.

**Source declarations and display names** (main document §9.1): every connected source must have a name. Each source program shipped in the repository carries a `source.yaml` in its own directory stating what the sources it registers are called. When a registration (Web, `apa source add`, `sources.json`) carries no name, the declared name is used; when it carries one, that name wins; when there is neither, the registration is refused. The declarations are embedded in the `apa` main program (`sources/declarations.go`), and release artifacts carry no separate file. The name is used only for display and is not passed to the source program over stdin, so adapters do not need to handle it.

| Source program | Declared name (Chinese / English) | How multiple instances of the same program are told apart |
|---|---|---|
| `apple-pim-source` | By `config.kind`: `mail` is "`{account}` 邮件 / `{account}` Mail" (for example "iCloud 邮件", "QQ 邮件"), `calendar` is "Apple 日历 / Apple Calendar", `reminders` is "提醒事项 / Reminders"; mail without an `account` is "Apple 邮件" | Mail by account name; when several calendars or reminder lists of the same kind are connected, they are named at registration |
| `mail-himalaya` | "`{account}` 邮件 / `{account}` Mail" (`account` is the account name in the mail tool, for example `gmail` gives "gmail 邮件"); without an `account` it is "邮件 / Mail" | By account name |
| `calendar` | "Google 日历 / Google Calendar" | Named at registration |
| `github-source` | "GitHub"; webhook sources whose `source_type` is `github` get the same name | Named at registration |
| `rss-source` | "RSS 订阅 / RSS feed" | Named at registration |
| `ics-source` | "订阅的日历 / Subscribed calendar" | Named at registration (the Web calendar's subscribe dialog defaults to the feed's host name) |
| `http-json` | "JSON 接口 / JSON endpoint" | Named at registration |
| `dir-watch` | "文件夹 / Folder" | Named at registration |

**Whether the sender is trusted** (main document §9.1): the `sender` section of the same `source.yaml`. The UI shows the owner only one conclusion, "Trusted" or "Needs checking", and the owner cannot change it.

| Source program | Conclusion | Per event type | Basis |
|---|---|---|---|
| `github-source`; webhooks whose `source_type` is `github` | Trusted, format hint "GitHub username", can derive the owner's identity (`identity` mode takes `login` from `GET /user`) | `*.opened`, `*.commented`, `pr.review_commented`, `pr.reviewed` are trusted; `*.updated`, `*.closed`, `*.merged`, `notification.*` carry no sender | The author is taken from `user.login` in the API response (for webhooks, from `sender.login` after signature verification), filled in by the platform. Aggregated update and close events do not know who acted, and the notifications API does not give the actor |
| `mail-himalaya` | Needs checking | — | No trustworthy authentication-results header can be obtained (D.3 `MEAS-MAIL-AR`) |
| `apple-pim-source` | Needs checking | Reminders carry no sender | Whether the mail authentication-results header can be obtained needs field verification (main document §21.3 `MEAS-MAIL-DMARC`); the calendar organizer is written by the other party |
| `calendar` | Needs checking | — | The organizer is written by the other party's invitation |
| `rss-source`, `http-json`, `ics-source` | Needs checking | — | Author, organizer and fields are written by the other party |
| `dir-watch` | Needs checking | None of them carry a sender | There is no sender |

How to write it:

```yaml
sender:
  trust: verified            # or unverified
  types: {"issue.updated": none, "notification.*": none}   # optional; values verified, unverified, none
  hint: {zh: GitHub 用户名, en: GitHub username}         # required when trust is verified
  self: identity             # optional: the program supports identity mode (main document §9.2)
```

When a program marked "named at registration" registers a second instance without a name, the declared name is already taken: the call returns 409 and asks for a name; no sequence number is added automatically. `hosted-reader` is the hosted document reader. It is not registered as a source and has no declaration. It ships with the main program; the kernel looks for it first in the main program's directory, then in `../sources/` of the release package, and when neither has it, by name on `PATH`.

**Source program authors**: when adding or replacing a source program, write a `source.yaml` in its directory; declaring a display name is required for integration. Fields: `program` (the file-name part of the first word of `command`), `default` (a name in each of Chinese and English, no placeholders, required), `name` (an optional name template; `{field}` takes the string value of the same name in `config`, and `default` is used when no value can be taken), `by` and `names` (optional: choose the template by the value of the `config` field named in `by`; takes precedence over `name`), `webhook_source_type` (optional: webhook sources with the same `source_type` are also named by this declaration). Example:

```yaml
program: apple-pim-source
by: kind
names:
  mail: {zh: "{account} 邮件", en: "{account} Mail"}
  calendar: {zh: Apple 日历, en: Apple Calendar}
  reminders: {zh: 提醒事项, en: Reminders}
default: {zh: Apple 邮件, en: Apple Mail}
```

`sources/declarations_test.go` requires every source program under `sources/*/cmd/*` to have a declaration, and the declaration to carry a `sender` section. Source programs outside the repository have no place for a declaration and must carry a name at registration (`name` in `sources.json`, `apa source add --name`, or the name field on the Web). The ledger stores the name in only one language, the Chinese one; the Web form for a new registration prefills it in the UI language, and the owner can change it.

**Backfilling names on upgrade**: sources registered before the upgrade have no name. When `apa serve` starts, it first fills them in from the declarations above. Those for which no declaration can be found (custom scripts and the like) are named by `source_type` for compatibility (`cli/serve/assemble.go:sourceKindNames`: `mail` 邮件 (Mail), `calendar` 日历 (Calendar), `reminder` 提醒事项 (Reminders), `github` GitHub; types not in that table are named by source kind as "定时拉取" (scheduled pull), "自定义脚本" (custom script), "外部推送" (pushed in)). Duplicate names get a sequence number, and the health view keeps a "suggest a name" note.

## D.2 Tool adaptation for mail and calendar

The shared conventions are in main document §9.7; this section gives each tool's way of fetching data and its specific conventions.

| Category | Scope | Tool | How data is fetched | Authentication (belongs to the tool) |
|---|---|---|---|---|
| Mail | This release | himalaya (IMAP, JMAP, Gmail, and others) | `himalaya envelope search`, `message read`, with `--json` | The password is obtained by the password command in the tool's configuration; OAuth is provided by an external token tool, and the tool's 2.x versions do not include an OAuth flow |
| Calendar (Google) | This release | gog calendar | `gog --no-input --json --enable-commands=calendar --account=<account> calendar events` | `gog auth`, which refreshes tokens itself; without a desktop environment it uses its encrypted file backend, and the password reaches the adapter through `credentials_path` |
| Mail, calendar, reminders (built-in macOS apps) | This release (adapter `apple-pim-source`) | apple-pim's `mail-cli`, `calendar-cli`, `reminder-cli` | `mail-cli messages`, `mail-cli get`, `calendar-cli events`, `reminder-cli items`, with `--format=json` | System permissions (automation and index reading for mail, calendar, reminders); no mailbox password is needed. The permission belongs to "the app that starts the tool"; when the background service launches it, this goes through a helper app |
| Mail (Google) | Later | gog | `gog --no-input --json --enable-commands=gmail --account=<account> gmail search` | Same as gog calendar |
| Calendar (CalDAV and others) | Later | vdirsyncer + khal | `vdirsyncer sync` to sync locally, then `khal list --json <fields>` | vdirsyncer configuration (password command or OAuth) |

In this release the calendar CLI covers only Google Calendar; other calendar services wait for later adapters, or the user connects them with their own script per main document §9.2.

**Conventions specific to each tool**:

| Convention | Content |
|---|---|
| gog credential file | The `KEY=VALUE` file that `credentials_path` points to is compatible with how gog's `keyring.env` is written. The adapter takes only `GOG_KEYRING_PASSWORD` (required) and `GOG_KEYRING_BACKEND` (default `file`) and ignores other keys. The file may be a symbolic link to gog's own `keyring.env`. When no `credentials_path` is registered, nothing is injected; this suits desktop environments where gog uses the system keychain |
| gog account | Registered in the source's `config.account` (an email address gog is logged in with, see `gog auth list`); the adapter passes it as `--account` |
| gog read-only | gog v0.9 has no read-only switch, and `--enable-commands` can only restrict top-level commands (such as `calendar`; `create` and `delete` under it remain usable). The calendar adapter passes `--enable-commands=calendar` to block other services; read-only is guaranteed by the adapter calling only `calendar events` |
| Google's time precision | Creation time is only to the second while update time has milliseconds, so only "update time later than creation time at second precision" counts as `event.updated` |
| himalaya versions | The JSON flag is `--output json` in some versions and `--json` in others; the adapter compares `--version` at run time |
| Apple apps | One adapter, `apple-pim-source`; `config.kind` selects `mail`, `calendar` or `reminders`, and each registers one source (`source_type` is `mail`, `calendar` and `reminder` respectively; it is advisable to give a `name`, such as "Apple Calendar", to tell it apart from the Google Calendar source). For `mail`, `account` is the account name in the mail app, one source per account; for `calendar`, `calendars` (names or IDs, default all) is used to receive only calendars that do not duplicate other calendar sources; for `reminders`, `lists` defaults to all and takes incomplete reminders with a due date, `upcoming` and `overdue`. Event types: mail `mail.received` (id is the Message-ID); calendar `event.created` / `event.cancelled` (the tool gives no update time; the id is the tool's event id, the instance date and a content digest, and the correlation key drops the digest); reminders `reminder.due` (id is the reminder id plus a content digest, correlation key is the reminder id), plus `reminder.completed` and `reminder.out_of_view` for reminders that leave the incomplete set (see "Reminders that leave the incomplete set" below). Mail uses `--engine=sqlite` to read the index and mail files read-only, without going through the app and without changing read flags; mail is fetched oldest first by `--since`, and the cursor advances to the part already read. The three tools have no version parameter; the output contract relies on validating required fields (a missing field or `success` false returns 2), and recorded samples are in `sources/applepim/testdata`. `config.bin_dir` specifies the tool directory (default: by `PATH`) |
| System permissions for Apple apps | System permissions for calendar and reminders belong to the app that starts the tool, and when the background service launches it there is no app that can be granted permission. `config.helper_app` names a helper app; once set, the adapter goes through `open -W -n -a` (`-n`: when several sources run concurrently, each opens its own instance, otherwise a running helper app does not receive the arguments) so that the helper app becomes the subject of the permission. Because `open` does not pass back the exit code, this path treats empty stdout as failure, and stderr containing permission-denied wording returns 2. The permission is given by the owner in the system dialog or System Settings; APA does not do it on their behalf |

How each mail adapter obtains the mail thread correlation key (main document §9.7): the event's `correlation_keys` contains `thread:<thread root Message-ID>`. The thread root is the first entry of `References`, otherwise `In-Reply-To`, and when neither exists it is the mail's own Message-ID; when no thread headers can be obtained, only its own is given, and a reply is handled as an ordinary event. himalaya (`sources/mail`, 1.x range) adds `-H Message-ID -H References -H In-Reply-To` to the same call that reads the body (still with `--preview`); the header block of the output is read by name and supports folded lines. The 2.x range has not been field-verified for thread headers and gives only its own Message-ID. apple-pim (`sources/applepim`, `config.kind=mail`) adds `--include-source` to `mail-cli get` (which returns the raw mail under `--engine=sqlite`), parses the headers with the standard library and takes the two thread headers. The keys written by both adapters always carry angle brackets and are generated by `sources/internal/content.MailKeys`; notification mails additionally give `owner/repo#N` after the thread key (taken from the object link below). Recorded samples: `sources/mail/testdata/1.1.0/thread/` (an original, a reply with References and In-Reply-To, a reply with only In-Reply-To, multi-level replies), `sources/applepim/testdata/messages-thread.json` and `get-mid-p*.json`.

**Object links in notification mails**: for notification mails sent by the code hosting platform (GitHub), both mail adapters fill the event's `link` with the canonical link of the object it refers to, `https://github.com/<owner>/<repo>/pull/<number>` (for an issue, `/issues/<number>`), character-for-character identical to the event link from the github source for the same object. Using the merge key "same link", the kernel merges the mail and the platform event into one when generating proposals (main document §9.3). It is filled only when the sender address is `@github.com` and the mail's own Message-ID, `References` or `In-Reply-To` contains the platform's form `<owner/repo/pull|issues/number[/…]@github.com>`; other mails do not get a `link`. The extraction is in `sources/internal/content.NotificationLink`, shared by both adapters; when the platform changes its Message-ID form, only this one place changes. Old events already in the ledger are not backfilled automatically; the owner can run the one-off backfill program `sources/internal/mailbackfill` (Appendix B.6), which fills in those whose thread headers are recognizable by the same extraction, and additionally recognizes the "view it on GitHub" footer in the body via `content.NotificationBodyLink` (only when the whole text refers to a single PR or issue); those it cannot resolve are not written. Recorded samples: `sources/mail/testdata/1.1.0/notify/`.

**Unified time fields** (main document §9.2): both calendar adapters fill `starts_at` and `ends_at`; all-day events additionally get `all_day: true` with start and end written as local dates (Google Calendar distinguishes by `start.date` versus `dateTime`, Apple Calendar by `isAllDay`). Reminders from `apple-pim-source` put the due date into `due_at` (date-only values keep date precision; those with a time are converted to RFC3339). The meaning of `occurred_at` is unchanged (still the event's own time of occurrence, or the due/start time given by the tool); due dates and start/end times follow the unified fields. Both still keep the original `headers` (`Due`, `Start`, `End`) for people to read; the kernel no longer reads them.

**Reminders without a due date** (main document §21.1 Decision 75): `reminders` in `apple-pim-source` has an additional setting `undated_lists` (an array of list names or IDs, empty by default). For lists named there, incomplete reminders produce events whether or not they have a due date: those with a due date are still `reminder.due`, those without are `reminder.open`, with `occurred_at` taken from the reminder's creation time (or the time of this pull when the tool does not give it) and `summary` set to the list name. Both types build event ids and correlation keys the same way (the correlation key is the reminder id), so a reminder whose title changes keeps the same correlation key, and when a due date is added later it is written back to the original item as an update of the source object. Lists not named in `undated_lists` behave as before. The source is read-only: when the item is done, nothing is written back and the reminder is not deleted. The tool parameter for "incomplete, regardless of due date" needs field verification (`MEAS-REM-UNDATED`); without a dedicated filter, all incomplete reminders of the list are taken and the adapter filters them. The built-in rule `reminder-open` lists them directly as proposals (Appendix C.14).

**Reminders that leave the incomplete set**: the reminders tool's "completed" filter returns the whole history, and fetching by it would hit the count limit, so the adapter finds changes by set difference and then checks each one. The cursor records a fingerprint of the pull scope (`lists` and `undated_lists`) and the incomplete reminders seen in the previous round (id to title). For each one not in the incomplete set this round, it checks once with a read-only read by id (`get`): if it reads as completed, it emits `reminder.completed` (`occurred_at` is the completion time); if it is still incomplete (the due date moved out of `upcoming`, the due date was removed, it moved to another list), or it cannot be found, or that one is not allowed to be read, it emits `reminder.out_of_view`, with `summary` stating the reason and noting that it does not mean completion. Both events use the reminder id as correlation key and keep the title from the previous round. The type itself distinguishes "completed" from "merely no longer visible", so even when the source's outbound scope gives only metadata, the brief does not read the latter as completed. At most 20 are checked per round; the rest stay in the cursor to be checked next round. If another read fails during checking (timeout, tool error), the whole round fails, the cursor does not advance, and the next round retries. The tool's read contract is in D.3 `MEAS-REM-GET`. On the first pull, with a pre-upgrade time-string cursor, or when the pull scope changes, this round only establishes a baseline and emits nothing. The built-in rule `reminder-status` records both events as attached messages on the item created from that reminder, without changing title or body and without closing the item; when there is no item it only records `ignored`. The tool cannot tell deletion apart from moving to a list that is not allowed to be read; both are recorded as unreadable.


## D.3 Field-verification conclusions for the tools

Versions: himalaya v1.1.0 (against a test IMAP mailbox), gog v0.9.0 (a real Google Calendar, touching only temporary events with a fixed test prefix, deleted after the test). Each row first states the proposition under test.

| Item | Conclusion | Notes and version tested |
|---|---|---|
| `MEAS-MAIL-SEEN` | Holds with conditions | Proposition: reading the body does not change the read flag. Before and after `message read --preview` the flag is unchanged; `message read` without `--preview` did not change the flag on this test mailbox either, but other IMAP servers may set it to read on a non-preview read, so the adapter always passes `--preview`. himalaya v1.1.0, field-verified on only one mail service |
| `MEAS-MAIL-MSGID` | Does not hold | Proposition: the JSON of `envelope list` carries the Message-ID. The only fields are `id` (IMAP sequence number), `flags`, `subject`, `from`, `to`, `date`, `has_attachment`, with no Message-ID; it is obtained with `message read --preview -H Message-ID <id>`, which outputs `Message-ID: <…>` followed by a blank line and the body, in the same call as reading the body. himalaya v1.1.0; 2.x not field-verified |
| `MEAS-MAIL-AR` | Does not hold | Proposition: the authentication-results header added by the receiving service can be obtained without changing the read flag. When there are several headers with the same name, `message read --preview -H Authentication-Results` outputs only the **last one**, which is the one closest to the sender and forgeable by the sender; the one the receiving service adds at the top cannot be obtained. `message export --full` can obtain all raw headers but sets the mail to read. So the mail source is declared as needing checking. himalaya v1.1.0, field-verified on a synthetic local mailbox (one receiver-side result on top, one forged result below), not run against a real mailbox; the IMAP backend was not tested |
| `MEAS-MAIL-AUTH` | Holds | Proposition: authentication failure is recognizable. A wrong password and an unreachable service both fail with exit code 1, with no dedicated exit code; the only difference is in stderr: the former contains `Invalid credentials`, the latter `Connection refused`. The adapter recognizes them by stderr text and returns 2. himalaya v1.1.0 |
| `MEAS-CAL-INCR` | Does not hold | Proposition: gog has incremental queries. `calendar events` has only window and paging parameters such as `--from/--to`, `--days`, `--query`, `--max`, `--page`, with no option to fetch increments by update time or sync token; the returned `nextPageToken` is only for paging. The approach is to fetch a look-ahead window each time, and the kernel deduplicates by event id. gog v0.9.0 |
| `MEAS-CAL-IDS` | Holds | Proposition: the JSON carries UID, RECURRENCE-ID and update time. Each event carries `iCalUID`, `updated`, `created`, `etag`; instances of recurring events additionally carry `recurringEventId` and `originalStartTime`, the latter being the RECURRENCE-ID. gog v0.9.0 |
| `MEAS-CAL-RECUR` | Holds | Proposition: recurring events are expanded into instances within the window. An event with `FREQ=DAILY;COUNT=3` lists 3 instances in the window, with ids being the main event id plus `_<start time>`, the same `iCalUID`, and different `originalStartTime`; after deletion they no longer appear in the window. The create command cannot turn off the calendar's default reminder. gog v0.9.0 |
| `MEAS-CAL-AUTH` | Holds | Proposition: authentication failure is recognizable. Account has no token: exit code 1, stderr `No auth for calendar <account>`; wrong keyring password: exit code 1, stderr contains `integrity check failed`. There is no dedicated exit code; the adapter recognizes them by stderr and returns 2. gog v0.9.0 |
| `MEAS-CAL-FLAGS` | Holds | Proposition: gog has no read-only switch. Passing `--readonly` fails with `unknown flag`; `--enable-commands` recognizes only top-level commands, and writing a subcommand such as `calendar.events` disables `calendar` as well. API commands need `--account` (or gog's own default account), and with the file keyring also `GOG_KEYRING_PASSWORD`. gog v0.9.0 |
| `MEAS-REM-GET` | Holds | Proposition: `reminder-cli get --format=json --id=<id>` returns a single reminder read-only, with completion status and completion time, and not-found is recognizable. The output is `{"success":true,"reminder":{…}}`; `reminder` contains `id`, `title`, `isCompleted`, `list`, `listId`, `priority`, and as applicable `dueDate`, `notes`, `alarms`; completed ones contain `completionDate` (UTC, in the form `2026-01-03T09:30:00Z`). When not found: exit code 1, empty stdout, stderr `Error: Reminder not found: <id>`; the adapter recognizes it by `reminder not found`. apple-pim's reminder-cli (no version parameter), field-verified locally and read-only on one completed reminder and one nonexistent id, without changing any reminder; samples with personal content removed are in `sources/applepim/testdata` |

Items not yet confirmed, and who confirms them:

| Item | Conclusion that needs field verification | Confirmed by |
|---|---|---|
| `MEAS-MAIL-THREAD` | Whether himalaya and `mail-cli` can obtain the `References` and `In-Reply-To` headers in the same call that reads the body | **Recorded-sample part (W1 development acceptance) has a conclusion**: the contract tests of both adapters assert that a reply's `correlation_keys` contain the original's `thread:<Message-ID>`. `mail-cli`: holds. `get --engine=sqlite --include-source` returns `message.source` (the raw mail, with all headers); without it there are no thread header fields at all; `message.attachments` has only sequence numbers and names. For himalaya 1.1.0 see the recorded samples in D.2 |
| `MEAS-MAIL-DMARC` | Whether `mail-cli get --include-source` returns raw headers under `--engine=sqlite`, whether it changes the read flag, and the field names; whether the receiving service's identifier is configured per account or inferred per service; whether `mail-cli accounts` carries email addresses. `mail-cli auth-check` only does DKIM and SPF and ships its own sender list; it is not used | Acceptance before declaring apple-pim mail as trusted (main document §21.3) |
| `MEAS-RAW-MAIL` | Whether himalaya and `mail-cli` can give the complete body, raw HTML, all headers and the attachment list without changing the read flag (D.8) | The recorded-sample part is confirmed by W17's contract tests; the real tools by local upgrade verification L15, L16 (main document §20.4) |
| `MEAS-RAW-ATTACH` | Whether the two mail tools can fetch a single attachment back by handle without changing the read flag | Local upgrade verification L16 |
| `MEAS-REM-UNDATED` | Whether `reminder-cli items` has a filter value for "incomplete, regardless of due date" | The recorded-sample part is confirmed by W23's contract tests; the real tool by local upgrade verification L23 |
| `MEAS-ADAPT-GMAIL` | The granularity of gog mail results (thread or message) and how to query them incrementally | Acceptance when that adapter is integrated |
| `MEAS-ADAPT-KHAL` | How to recognize updates when `khal list --json` has no update-time field; expansion of recurring events | Acceptance when that adapter is integrated |

**Field-verification conclusions for source originals** are written back to the table in D.8.

## D.4 Code hosting sources and webhook verification schemes

- **Pull program**: this release ships a pull program for GitHub that produces four kinds of events: Issue, PR, comment and notification. On every pull it also compares the blob sha of AGENTS.md at the root of the repository's default branch (main document §12.5). The source type is registered as `github`, and built-in rules match on it (Appendix C.14).
- **Comments**: per repository it additionally fetches `GET /repos/{owner}/{repo}/issues/comments?since=` and `GET /repos/{owner}/{repo}/pulls/comments?since=`, one event per comment (`issue.commented`, `pr.commented`, `pr.review_commented`; ordinary comments on a PR inside issues/comments are recognized as `pr.commented` by `html_url`). The id contains only the comment id, and a comment read again after editing is absorbed by deduplication. `sender` is the comment's `user.login` and is verified; the correlation key is the `owner/repo#number` of the issue or PR it belongs to, so it attaches to an existing item as an attached message. Each of the two kinds of comments has its own cursor stream and shares the per-run count limit with the issue list. The `updated`, `closed` and `merged` of Issues and PRs are inferred from time fields in the list; the actor is unknown and no `sender` is carried. On the webhook side, the `inbound-triage` pack has three more mappings: `github-issue-comments` (`created` of `issue_comment`, always `issue.commented`, because comments on issues and PRs have the same shape in the payload), `github-pr-reviews` (`submitted` of `pull_request_review`, `pr.reviewed`), and `github-pr-review-comments` (`created` of `pull_request_review_comment`, `pr.review_commented`). Edits and deletions are not mapped; `sender` is taken from `$.sender.login` and counts as verified only when the signature check passes.
- **Repository shorthand**: the read-only reader for hosted materials expands the `owner/repo` shorthand to a GitHub address. The default site is determined only in the reader; the kernel stores only the form as registered (main document §12.3).
- **Verification schemes** (declarative data in the `inbound-triage` pack, Appendix C.5):

| Scheme | How it works | Applies to |
|---|---|---|
| `hmac-sha256-header` | HMAC-SHA256 over the request body, signature in the `X-Hub-Signature-256` header, delivery id taken from `X-GitHub-Delivery` | GitHub-style |
| Platform token header | Compares the shared token in a fixed request header | GitLab-style |
| `slack-style` | HMAC-SHA256 over `v0:{timestamp}:{request body}`, and answers the URL verification handshake synchronously | Slack-style |
| Generic shared token | A shared token in a request header or query parameter | Other systems |

## D.5 Instant-messaging channel

The channel ext in this release is Telegram: a separate process that claims deliveries by long polling and sends and receives with a mature Bot SDK. When the owner's harness is also connected to Telegram, the ext uses a separate Bot, because one Bot cannot have several long-polling consumers at the same time. The channel is registered as `telegram` in the `channels` section of `/settings/policy`.

- **Answerer**: the ext always uses the numeric user ID assigned by Telegram (`from.id`) as the answerer, never the username, which can be changed and re-registered by someone else.
- **Identifying the ID**: the owner clicks "Find my ID" under "Settings › Channels", and the page gives a code. The owner sends `/start <code>` in the direct chat with the Bot (sending only the code also works); the ext reports `from.id` and `@username` through `POST /channels/identify` and replies "Received, confirm on the web page". Only when the owner clicks "Add" on the web page is it written into the list. When the code is invalid the Bot does not reply; identification is not handled in chats other than the direct chat. The identification lives only in kernel memory, is valid for 10 minutes, and becomes void when the kernel restarts.
- Answerer entries from older versions that are written as usernames no longer match after the upgrade; identify once per main document §16.5.

Other channels (enterprise collaboration tools, other chat apps, sending mail) are implemented against the same channel ext protocol without changing the kernel.

**Planned built-in channels** (main document §20.3 W25.2, W25.3): Telegram moves from the ext above into `connectors/telegram`; Feishu (long connection via the official `oapi-sdk-go/v3`, enterprise self-built apps only) goes into `connectors/feishu`. `SPIKE-IM-WS`, `SPIKE-IM-SETUP`, `SPIKE-IM-DEDUPE` and `SPIKE-IM-SIZE` in main document §21.3 refer to Feishu: receiving events and card callback interactions over the long connection and answering within 3 seconds, the minimum setup steps and permission names, `uuid` deduplication for sent messages, and the binary size increase the SDK brings. Not field-verified; field verification needs an enterprise self-built app dedicated to testing, and no production app is used.

**Built-in channel: Bark** (`connectors/bark`, main document §10.3). It pushes to Apple devices, calling the HTTP interface of the Bark push service with the standard library only: `POST <server>/push` (JSON), and `GET <server>/ping` for self-checks. The server side follows `bark-server` (MIT); the official public service is the default address, and when a self-hosted server has login verification enabled, the login name and password are sent with HTTP Basic Auth.

| Item | Content |
|---|---|
| Capabilities | All false, view only: decision reminders carry only a Web link that requires login (~~carry a one-time form link; web_only decisions carry only a Web link~~ **Cancelled (2026-11-20)**) |
| Configuration | Server address (default: the official service), whether reminders for decisions waiting for you use time-sensitive notifications (default yes); under Advanced, the notification group (default `APA`; empty also goes to `APA`) and the login name |
| Credentials | Device key; login password (when a self-hosted server has login verification enabled) |
| Field mapping | `title` ← title; `body` ← summary and recommendation (the kernel removes Markdown links and keeps only the text, truncated to 600 characters); `group` ← notification group (`APA` when empty); `url` ← form link, or the Web link when there is none; `level` ← `timeSensitive` for a decision when time-sensitive notifications are on; `id` ← idempotency key (delivery id + version). Fields without a value are not sent |
| Problem codes | 401, 403 → `auth_failed`; 429 → `rate_limited`; 5xx and cannot connect → `unreachable`; other non-2xx, or a response body whose `code` is not 200 → `rejected` (usually a wrong device key) |
| Known limitations | Apple devices only; a 200 from the server only means it was handed to Apple's push service; title and summary pass through the push server and Apple's push channel, including with a self-hosted server (the first version does not do end-to-end encrypted push); form links require the phone to be able to open APA's external address |
| Not field-verified | `SPIKE-PUSH-PARAMS`, `SPIKE-PUSH-FORM` (main document §21.3). The contract tests in the repository run only against a local test-double service and do not connect to the real service |

## D.6 Authentication friction on the provider side

Services such as Gmail, Google Calendar and Google Drive require the user to bring their own OAuth client, and authorization in test mode expires after about seven days. This friction remains after authentication is handed to the tool: configure according to the tool's documentation, for example by publishing the OAuth app out of test mode. When authentication fails, the source returns exit code 2, recorded as an authentication or configuration failure; the health view prompts to log in again, and no item is created (main document §9.2). Services that support app-specific passwords can also be connected over IMAP (main document §21.2 Risk 9).

## D.7 Model endpoints

The generate endpoint is called with the generation protocol the owner selected (main document §8.1; comparison table below). Judge endpoints have adapters per protocol (main document §8.8); this release has the native judgment interface `system-one` and the generic protocol for self-built services, `probability-judgment/1`, built in. Endpoints are provided by the user. The following conclusions are written back here by the v0.2.0 spikes and local upgrade verification (main document §20.4, §21.3):

| Item | What is written back | Status |
|---|---|---|
| `SPIKE-STRUCT` | The category of the generate endpoint under test (local inference service, externally hosted service), how it supports JSON Schema structured output, and how the built-in templates fare | To be confirmed in this release |
| `SPIKE-LOGPROB` | Whether the endpoint under test returns the log probability of the first output token, the ranking quality after conversion, and whether `chat-logprobs` is opened | The conversion path has been verified on the chat endpoint test double (main document §8.8); the real endpoint and ranking quality await local upgrade verification L8, and `chat-logprobs` is not opened before then |
| `SPIKE-CLS-BATCH` | The latency distribution and batch limit of the classification endpoint under test, and whether the defaults should change | Handling of timeouts, over-limit and batches has been verified on the classification endpoint test double (main document §8.8). `system-one` had one smoke test on the official interface (one batch of 3 Chinese questions, `jev-latest` → `jev-1.14.0`): a cold call took about 9.7 seconds (including connection setup, close to the `timeout_ms` default of 10000), a warm call about 0.2 seconds; the latency distribution and defaults await local upgrade verification L8 |

**Known implementation of `system-one`** (checked against the official documentation, 2026-11):

| Item | Content |
|---|---|
| Service | TypeSafe's System One interface, model Jev; documentation `https://docs.typesafe.ai/llms.txt` |
| Prefilled values | Address `https://api.typesafe.ai/v1`, model `jev-latest` (an alias; the response gives the actual version, such as `jev-1.14.0`; fill in a version number when a fixed version is needed) |
| Connecting through a gateway | Change the address to the gateway's API root (such as `http://<gateway>/v1`), and the model name follows the gateway's naming (such as `typesafe/jev-latest`) |
| Limits | No limit on the number of questions; 64k tokens per request (state plus all questions), 32k tokens per question; request body at most 32 MiB; rate limiting is per organization, exceeding it returns 429, possibly with `retry-after`; overload returns 529 |
| Regions | The official interface returns 451 for some regions (`Typesafe is not available in your region.`); the kernel records `region_unavailable`, and "Test connection" suggests switching to a reachable gateway address or proxy |
| Timeout | A cold call takes about 9.7 seconds; when newly configured on the Web, `timeout_ms` is prefilled with 30000 |

**Generation protocols and the interfaces they correspond to** (checked against the official documentation, 2026-11):

| Protocol | Name shown on the Web | Corresponding interface | How this release uses it |
|---|---|---|---|
| `chat-completions` | OpenAI Chat Completions | OpenAI Chat Completions, and local inference services and gateways that speak the same shape | See main document §8.1; a bare root address gets `/v1` appended by default |
| `responses` | OpenAI Responses | OpenAI Responses API (`/v1/responses`) | `instructions` holds the system part, `input` holds the user part, `store: false`; a bare root address gets `/v1` appended by default |
| `messages` | Anthropic Messages | Anthropic Messages API (`/v1/messages`), and gateways that speak the same shape | Version header `anthropic-version: 2023-06-01`, key in `x-api-key`; `max_tokens` fixed at 16384; output tool name `output`; a bare root address gets `/v1` appended by default |
| `generate-content` | Google Gemini native | Google Gemini native API (`/v1beta/models/{model}:generateContent`), and gateways that speak the same shape | Key in `x-goog-api-key`; `systemInstruction` holds the system part, `contents` holds the user part, `generationConfig` sets `responseMimeType: "application/json"` and `responseJsonSchema`; the response filters out `thought: true` thinking parts and reads `usageMetadata`, and a safety block or empty candidates is reported as an error; a bare root address gets `/v1beta` appended by default (one that already has `/v1` or `/v1beta` is kept as is) |

**Thinking effort and output limit of the `responses` protocol (field-verified, 2026-11-27, calling an externally hosted reasoning model through a self-hosted gateway)**: `reasoning.effort` is passed through to the upstream and takes effect; with `low` set, a single output drops from thousands to tens of thousands of tokens without it to about 235–1091 tokens and 3.7–11.9 seconds. `max_output_tokens` is silently dropped by the upstream (with a request limit of 64 it still output 1091 tokens with status `completed`), so the kernel does not send it.

**How structured output and thinking are handled in the messages interface**. Basis: [Thinking](https://platform.claude.com/docs/en/build-with-claude/thinking), [Thinking in tool and multi-turn workflows](https://platform.claude.com/docs/en/build-with-claude/thinking-tool-workflows), [Define tools](https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools), [Claude Haiku 5.5 migration guide](https://platform.claude.com/docs/en/models/haiku-5-5/migration-guide).

- Explicitly enabled manual thinking (`thinking: {type: "enabled"}`) does not accept forced tool calls (`tool_choice` of `any` or a named tool) and returns an error. So the kernel does not send the `thinking` field.
- Most Claude 5 models have adaptive thinking on by default. Under adaptive thinking, models such as Claude Haiku 5.5 accept forced tool calls, and the reply starts directly with the tool call without a thinking block; Claude Opus 5.5, Sonnet 5.5, Fable 5.1/5.2 and Mythos 5.1/5.2 always return 400 for forced tool calls. For these models, choose another protocol (through a gateway, choose the gateway's chat completions or responses interface); "Test connection" shows the 400 and the reason given by the endpoint.
- The kernel takes the result by block `type`, not by position: `thinking`, `redacted_thinking` and `text` blocks before the tool call are all ignored, and only the `input` of the `tool_use` block named `output` is taken. When `stop_reason` is `max_tokens`, it is treated as truncated, and possibly incomplete tool arguments are not used.
- The messages interface's JSON output (`output_config.format`) is not used: it is also a native mechanism, but gateways vary in how they forward this field, and tool calls are compatible more widely.

**Which protocol to choose when connecting through a gateway**. When a gateway converts between the chat completions interface and the messages interface, `response_format` has no corresponding field, so the structural constraint is lost, and thinking content may also leak into the body; this is the common cause of "the output of draft proposals did not pass". Choose the interface the gateway exposes that matches the upstream model's native one:

- The upstream is a Claude model and the gateway exposes `/v1/messages` (gateways such as New API and Magpie do): choose "Anthropic Messages" and fill in the gateway's `…/v1` as the address. When the upstream model returns 400 for forced tool calls (see above), choose "OpenAI Chat Completions" or "OpenAI Responses" instead and confirm that the gateway keeps the structural constraint for it.
- The upstream is an OpenAI model: choose "OpenAI Responses" or "OpenAI Chat Completions".
- The upstream is a Gemini model (such as `gemini-4-hydrogen`): choose "Google Gemini native"; for the official address fill in `https://generativelanguage.googleapis.com/v1beta` (or just the root domain, and `/v1beta` is appended automatically); through a gateway such as New API, fill in the gateway's root address or `…/v1beta` (`…/v1` also works).
- Local inference services generally speak only the chat completions interface: choose "OpenAI Chat Completions".

Whichever you choose, click "Test connection" first: it sends one request with the real constraints of the draft-proposal template, and the conclusion states the protocol and the native structured output method; when it does not pass, it states the shape of what was returned.

A self-built classification service can be connected by speaking `probability-judgment/1`; the classification endpoint test double used for acceptance in the repository (which speaks both protocols) can serve as a reference (main document §18).

## D.8 Source originals: how each source obtains them

The ledger keeps the complete original text of source events, and source programs do not truncate it (main document §6.10, §9.1, §9.2). The table below gives, for each built-in source, where it truncated before the workbench capability iteration, how this release obtains the original, and what this release still cannot obtain. The "Before" column also explains why events stored before the upgrade are marked "may be truncated".

| Source program | Before | How this release obtains it | Still not obtainable |
|---|---|---|---|
| `apple-pim-source` (mail) | Body truncated to 16 KiB by bytes, with no truncation marker; only subject, sender, time, body and two thread headers were taken | `mail-cli get` puts the full body into `detail`; headers go into `headers`, attachments into `attachments`; when the body is HTML it goes into `original` as is. Structured fields given by the tool are preferred; when the tool gives only the raw mail, the adapter parses headers and MIME structure with the standard library and does not write its own parser | The raw mail is obtained through `--include-source` (`MEAS-MAIL-THREAD`): headers are taken from it; when HTML can only be decoded from it while the tool gave a plain-text body, `detail` uses the tool's body and the HTML goes into `original` |
| `mail-himalaya` | Same as above, 16 KiB; only the three thread headers were requested | The body from `message read --preview` is not truncated; `-H` requests a fixed set of headers one by one (sender, recipients, CC, reply-to address, date, subject, Message-ID, `In-Reply-To`, `References`, list headers, content type) | All headers, the raw HTML and the attachment list require `message export --full`, which sets the mail to read (D.3 `MEAS-MAIL-AR`), so it is not used: `original` and `attachments` self-report as `partial`, and `has_attachment` in the envelope is used only to state "has attachments, list not fetched" |
| `github-source` | Summary truncated to 200 characters, body to 4000 characters; no `detail` when the body was 200 characters or fewer | The full body goes into `detail` (the Markdown itself is the original, so no separate `original` is given), always present; `summary` is still the first 200 characters; author, labels, state, repository and number go into `headers` | — |
| `rss-source` | Title and author truncated to 300, summary to 400, body to 4000 characters, with an ellipsis at the end | The entry body (the full-text field, otherwise the description) is converted to text into `detail`, and the HTML goes into `original` as is; title and author are not truncated; `summary` may still be shortened; files attached to the entry go into `attachments` (address, type and size only; fetching back is not supported) | When the feed itself gives only a summary, the full text cannot be obtained; this is the other side's limitation and does not count as `partial` |
| `ics-source` | New in this release | The event description goes into `detail` untruncated; start, end, location, organizer and status go into `headers`; only `summary` (time and location) is cut at 400 characters | — |
| `calendar`, `apple-pim-source` (calendar) | Description not truncated | Unchanged; start and end times, location, organizer, attendees and status go into `headers` | — |
| `apple-pim-source` (reminders) | Notes not truncated | Unchanged; list, due date and priority go into `headers` | — |
| `http-json` | Fields taken as is per the mapping, not truncated | Unchanged; the mapped JSON record goes into `original` as is | — |
| `dir-watch` | Events had only path, modification time and size | Unchanged. The event says "the file changed"; the original is the file itself, which stays where it is, and `link` points to it; the file content is not read into the ledger | Not applicable |
| webhook field mappings | When the mapping did not write `detail`, the raw payload was only in the receipt record and was cleared after 30 days | The request body is kept permanently as the `original` of the event's original text (main document §9.5) | — |
| Chat capture | The full text of the chat increment is in `detail` | Unchanged | — |
| Source scripts and conversion scripts outside the repository | Cannot be inventoried | The contract requires no truncation, checked by the script author; when the full text cannot be obtained, it self-reports `content` | — |

On the kernel side, the only limits related to original text are whole-record rejection or whole-run failure; there is no truncation:

| Limit | Value | When exceeded |
|---|---|---|
| Original text of a single event | `max_source_event_mb`, default 16 | That line is rejected with reason `event_too_large`; other events proceed as usual |
| stdout of one pull | `max_source_output_mb`, default 32 | Events parsed within the limit are stored, the cursor does not move, and it counts as a temporary failure; source programs should batch by bytes (main document §9.2). The kernel does not pass this value to source programs; the mail adapters batch by their own `config.max_output_mb` (default 32), and when `max_source_output_mb` is changed, it should be set to the same number |
| Aggregated messages in one event | 200 | That line is rejected; the source program should split it into several events |
| webhook request body | `max_webhook_body_mb`, default 1 | Returns 413, nothing is stored |
| A single fetched attachment | 32 MiB | Fetching fails, the list is unchanged |

Trimming when content is sent to a model or Agent is not in this list: it applies only to one call and does not change the ledger (main document §8.4, §14.14). Among these, 8000 characters per question for the judge endpoint, 24000 characters for the generate endpoint, the first 500 characters of the body when the outbound scope is an excerpt, and 2000 characters per attached message forwarded to an executor are all budgets on the calling side.

**HTML to text** is done by one package shared by source programs; the library choice is recorded in main document §18. Conversion requirements: links keep their addresses; lists, quotes and tables keep their structure; no scripts are executed and no remote resources are fetched. When conversion fails, `detail` is left empty, `original` is stored as usual, and it self-reports as `partial`.

**Source declarations** (`source.yaml`) gain an optional `content` section:

```yaml
content:
  attachments: fetch      # optional: the program supports fetch mode and fetches attachments back by handle (main document §9.2)
```

**Field-verification conclusions** (written here once `MEAS-RAW-MAIL` and `MEAS-RAW-ATTACH` are confirmed): none yet.

## D.9 Subscribed calendars: `ics-source`

The pull program for subscribed calendars (main document §9.1, §9.3 "Calendar only", Decision 121). It is bundled like `rss-source` (a delegate may register it); the Web calendar registers it with `source_type: calendar` and the handling mode `calendar_only`. It talks to the kernel only through the execution contract (§9.2).

| Convention | Content |
|---|---|
| Configuration | `config.url` (required): `http`, `https`, `webcal` or `webcals`; `webcal(s)` is fetched over `https`. Optional `past_days` (default 30, at most 365) and `horizon_days` (default 365, at most 730) set the window that recurrences are expanded in, counted from the time of the pull. A private token in the address is stored with the registration like any other `config` value |
| Where it may connect | Public internet addresses only. Every address the host name resolves to is checked when the connection is made — so redirects and DNS that changes between lookup and connection are covered too — and loopback, private, link-local, multicast, unspecified, carrier-grade NAT, documentation, benchmarking, reserved, discard and NAT64 ranges are refused (exit code 2, "refused to connect"). No proxy is used, so the check always sees the real destination. The host configuration `ics_allow_cidrs` (main document §16.2; empty by default) lists CIDR ranges that are allowed anyway — for a resolver that answers with fake-ip addresses or a calendar on the local network; the kernel passes them to this program, and only to it, as `APA_ICS_ALLOW_CIDRS` (comma-separated), and a malformed value is exit code 2 |
| Limits | 30 seconds per fetch including redirects; at most 5 redirects, to `http` or `https` only; at most 10 MiB after decompression (more is exit code 1). Diagnostics name only scheme, host and path, never the query or credentials of the address |
| Caching | The `ETag` and `Last-Modified` of the last full fetch are kept in the cursor and sent back; a `304` writes no events. A conditional request stands in for a full expansion for at most a day, because the window moves; after that the feed is fetched and expanded in full |
| Parsing | `github.com/arran4/golang-ical` with a tolerant property parser (a malformed content line is skipped, not the feed), Windows time zone names, and time zone ids with a vendor prefix; an unknown `TZID` falls back to host local time. An event without `UID` or a readable `DTSTART` is skipped and counted on stderr. A body that is not a `VCALENDAR` is exit code 1 |
| Recurrence | `github.com/teambition/rrule-go` expands `RRULE`, `RDATE` and `EXDATE` (DTSTART always counts as the first instance); an override with `RECURRENCE-ID` replaces that instance; at most 2000 instances per series, 200000 steps per rule, and 5000 instances per run (earliest first). A rule that cannot be read keeps only its first occurrence |
| Events | One event per instance overlapping the window. Correlation key: `UID` and `RECURRENCE-ID` joined by a vertical bar (`RECURRENCE-ID` empty for a single event; the instance's original start as RFC 3339 UTC, or the date for all-day ones); event id = correlation key + `#` + a digest of title, times, location, description, link, status and organizer. `starts_at`, `ends_at` and `all_day` carry the time (all-day: dates, end exclusive); `occurred_at` is the start. The cursor keeps each instance's digest: an unchanged instance is not written again, a changed one is `event.updated`, a new one `event.created`, `STATUS:CANCELLED` or an instance that disappeared from the feed while still in the window is `event.cancelled`; instances that age out of the window are forgotten quietly |
| Exit codes | 2 for bad configuration, a refused address, or HTTP 401/403; 3 for HTTP 404/410; 1 for everything else that fails (unreachable, timeout, 5xx, 429, too large, not iCalendar). On failure nothing is written to stdout, so the cursor stays |
| Replacing it | The parser and recurrence code are in `sources/ics/parse.go`; the fetch rules in `sources/ics/fetch.go`. Replacing either library changes only that file; the event contract above stays |

