Chinese version: [简体中文](run-tiers.zh-CN.md)

# Three run tiers

APA works in three tiers depending on what you have. Each tier is a complete, usable product form and is accepted separately; the first two keep the product useful when there is no Agent, or when the Agent is temporarily unavailable.

| Tier | Requires | Available | Not available |
|---|---|---|---|
| Kernel only | APA itself | Ledger, web workbench, sources and rules (including condition watches and the digest outlet), deadline and follow-up reminders, stale-item questions, channel ext, the outward interface (event subscriptions and read-only API); decision cards and summaries assembled by deterministic rules | Semantic screening (events rules cannot decide stay in the backlog for the owner to handle), briefs, executing routines |
| Plus a judge endpoint | A judge endpoint (classification endpoint, §8.8) | All of the above, plus the inbound judge (handle it or not, urgent or not), backlog scoring and release, the web_only pre-screen of decision requests | Turning events into proposals, briefs and routines, tasks that need tools |
| Plus an Agent | An Agent supported in this release and its plugin | Everything, including session injection, answering on behalf in chat, delegation and report capture, the task type, Agent background runs | — |

This release is for people who already use an Agent. It supports one Agent; the interfaces are designed for several.

What an Agent may do in the third tier is not decided by the tier but by that Agent's permission card (see [security notes](security.md)). For example, answering questions on your behalf in chat needs the "Decide for me" group allowed on its card.

## How to tell which tier you are in

Run `apa doctor`. Its "Run tier" item gives the current tier and says what is missing to reach the next one.

## Pausing models

If the judge endpoint is configured but you do not want models to work for a while, switch the toggle at the top of "Settings › Models" to "Paused". Endpoint configuration and keys are kept. While paused, APA runs in the "Kernel only" tier, exactly as if no endpoint were configured: rules work as usual, events that rules cannot decide go into the backlog (reason `models_paused`), and cards use the rule content. "Test connection" and "Fetch models" still work. Switch back to "Running" and new events are judged with the original configuration right away; events that piled up while paused are re-judged automatically like any other backlog, within `unjudged_rejudge_days` (`0` turns automatic re-judging off), or you can hand them over with the four backlog-release steps. While paused, shadow scoring and release re-judging are rejected (`models_paused`, exit code 6). `apa doctor` and the health page show "Paused", which is not counted as a fault.

## Common questions

- **What happens to a model request already sent when I pause?** The call already started completes and is recorded as usual; later calls are not sent.
- **Without a judge endpoint, where do events go that rules cannot decide?** They stay in the backlog on the Sources page for you to handle; nothing is lost. After configuring the judge endpoint you can hand them to the model step by step with the four backlog-release steps (rules only, shadow scoring, setting the uncertainty band, releasing re-judging under the daily limit).
- **What if the Agent is temporarily unavailable?** A run that cannot be started is recorded as a run failure with a category code in the health view; the item's phase does not change and it does not show up as a question for you. A copy created by a rule is dropped instead of being left open. Fix the cause and use "Run once now" on the schedule, or start the work again. Other features are not affected.
- **Can I use outgoing channels without an Agent?** Yes. Channel ext does not depend on an Agent.
