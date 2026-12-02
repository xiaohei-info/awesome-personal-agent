# Troubleshooting

Chinese version: [简体中文](troubleshooting.zh-CN.md)

The first step is always `apa doctor`: it is read-only and changes no configuration. It covers the data directory and versions, run configuration, run tier, model endpoints, sources, capability packs, Agent plugins, duplicate reminders, channels and export. `apa doctor --json` gives structured results. The Web health page shows the same checks from the kernel side.

## Symptoms and fixes

| Symptom | Cause | Fix |
|---|---|---|
| Every `apa` command exits with code 2 and mentions `APA_URL` or `APA_TOKEN` | The environment still carries an old address or token; the CLI no longer reads them, so it refuses instead of guessing | Remove them from the shell or the harness's configuration (restart a long-lived gateway so it forgets them) and save the key with `apa login` or `apa login --as <name>` |
| `apa` says no credential, or `apa whoami` shows the wrong Agent | The selected key file does not exist: `--as <name>` or `APA_AGENT=<name>` names a key that was never saved; the CLI never falls back to another key | Run `apa login --as <name> --url <url> --token -` on that host, or fix the name |
| `apa` prints `apa: warning: ... uses the default login` on stderr | No `--as` and no `APA_AGENT`, so the call used `<APA_HOME>/credentials.json`, which is another Agent's key; the ledger records the call as that Agent | In a harness, set `APA_AGENT=<name>` in its configuration and save its own key with `apa login --as <name>`; for yourself, log in with a key that is not an Agent's. `apa doctor` lists Agents whose key is missing or saved under the wrong name |
| `apa serve` refuses to start and mentions `public_url` | The listen address is not this machine, but no https `public_url` is configured | Write an https `public_url` into `config.yaml`, or go back to listening on this machine only |
| `apa serve` refuses to start and mentions the data structure version | The binary is older than the ledger; an older version refuses to open a ledger with a higher version | Use the matching newer binary; to go back to an older version, see [upgrade and rollback](upgrade.md) |
| Login returns 429 | After 5 consecutive failures from the same source address, login is locked for 15 minutes | Wait 15 minutes; if you forgot the password, run `apa init --reset-password` on the host; the ledger is untouched |
| You have to log in again after upgrading | All existing login sessions are invalidated by the upgrade | Log in once more with your existing password |
| An event stays "Not judged" with reason `outbound_unset` | The source has not yet chosen an outbound scope for external endpoints | Choose an outbound scope for that source once under "Settings › Models" on the Web; it is rejudged automatically once chosen |
| An Agent or script reads an empty item body or one carrying `content_scope`, or reading a source returns 403 `out_of_scope` | It uses an outside-program key that was not given this source or was given only "Title only"; after upgrading, every old key is an outside-program key | Change keys used inside APA to "Inside APA" on the Web; give outside-program keys the sources they need |
| An event stays "Not judged" with reason `model_unavailable` | No model endpoint is available, or the endpoint is temporarily unavailable | Check "Model endpoints" in `apa doctor`; once the endpoint recovers it is rejudged automatically (controlled by `unjudged_rejudge_days`) |
| Drafting proposals fails item by item, and "Test connection" or `apa doctor` reports `draft_schema` ("Drafted suggestions fail the output check") | The generate endpoint does not honor the structured-output constraint; common when a gateway converts one interface into another (for example chat completions into the messages interface) and drops the constraint | Under "Settings › Models › Writing model", switch the protocol to the interface the endpoint actually speaks (for Claude models through a gateway choose "Anthropic Messages", for Gemini models choose "Google Gemini native"), then click "Test connection"; the shape note in the result says what the endpoint returned (Appendix D.7) |
| An event stays "Not judged" with reason `models_paused` | You paused the models under "Settings › Models" | Switch it back to "Running"; new events are judged immediately afterwards, and these events are rejudged automatically per `unjudged_rejudge_days`, or handled by releasing the backlog |
| Shadow scoring or release rejudging returns exit code 6, `models_paused` | The models are paused, and these two steps need to call a model | Resume under "Settings › Models" first, then run it; running rules only is not affected |
| An Agent's operation is rejected with exit code 23, `tier_closed` | This Agent's tier does not open this level (by default only organizing) | Click the link in the error to do it yourself; to open it for the long term, change the tier on the card under "Settings › Agents" |
| An Agent's operation is rejected with exit code 20, `hard_line` | This creates new power (issuing keys, filling in credentials, changing tool permissions and so on), which only you can do on the Web | Click the link in the error to go to the settings page and do it yourself |
| The Web UI pops up "Enter your password again" | Operations that create new power require the password to have been entered within the last 10 minutes | Enter your login password and the operation is retried automatically |
| Fewer reminders than before | The daily cap `disturb.daily_cap` (default 20) is in effect, and reminders beyond it stay only as unread on the Web; or a mute is set | Check unread items on the Web; if you don't want a cap, set `disturb.daily_cap` to `0` |
| A user capability pack does not take effect | The pack uses a removed field (such as `confidence_threshold` or `escalate_to`) or a judge-type template lacks `on_undecided`; the whole pack is rejected and the built-in pack of the same name is used | Rewrite the fields listed by the health view or `apa doctor` |
| Source authentication fails (exit code 2) | The source credential has expired | Re-authenticate with `apa source auth <id>`; log in to external tools with the tools' own commands |
| A task-type run cannot be started | The Agent is not installed, not logged in or not executable, or you have not yet allowed it to run in the background under "Settings › Agents" | The item moves to `needs_input`; check "Agent plugins" in `apa doctor` |

## Seeing why something is the way it is

On the Web: expand a source under Sources; clicking a row in "Recent messages" shows that message's processing trail: where it came in, whether the sender was verified, which rule matched or how confident the judgment model was, the result, whether drafting succeeded, and what you and Agents did afterwards. The "Original" column shows the complete original text of the message as recorded in the ledger, and marks how many characters were sent to the model and whether it was trimmed. The "What happened" section of the item detail continues from the message it came from. Turn on "Settings › General › Show raw values" to see the raw record behind each row.

On the command line: `apa why <item or run id>` replays the whole story by Event: the source event, the matched rules, the result of each judgment level and who settled it, who accepted it, and the final decision. Whether an inbound judgment was "low confidence" is also shown here.

## What to include when reporting a problem

The output of `apa version` and the result of `apa doctor --json`. They contain no user content from the ledger. Do not attach data-directory files other than `config.yaml`: `sources/` and `webhook-keys/` contain credentials.
