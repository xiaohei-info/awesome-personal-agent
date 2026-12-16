# wake (part of the `apa` Hermes plugin)

Part of the single `apa` plugin: it is linked and enabled with the rest (`../README.md`), not on its own. Gateway only.
Needs Hermes' own key (`apa login --as hermes`, see `../README.md`): the plugin claims with `<APA_HOME>/keys/<agent>.json`.

Opt-in (default stays headless): set `plugins.entries.apa.settings.session_key` to the main session to wake and
allow injection with `plugins.entries.apa.allow_gateway_injection: true`. `readiness.py` is the one judgment of
whether waking works here: the session key is set (`ctx.get_config`), injection is allowed, and the key file exists.
That the plugin is enabled needs no check: the code only runs in an enabled plugin.
The loop starts only when nothing is missing (otherwise the log names what is missing), and the headless part declares `main_session.wake: true` or the same missing items as `wake_missing` when the
gateway starts. After the owner confirms that declaration, they pick "continue in our chat" on the Agent card in Web
(or per rule); the card shows what is missing otherwise. Switching back and forth needs no new declaration.

Gateway only, by Hermes' own signal: Hermes loads the plugin in every process of the profile (gateway, dashboard,
`hermes chat`, `--oneshot` runs). The loop claims only while `readiness.in_gateway()` is true, i.e. Hermes'
`GatewayRunner` has published its plugin message injector (`PluginManager.has_gateway_message_injector`). Elsewhere,
and while the gateway is still starting or already stopping, it only checks that flag locally and never calls
`/deliveries/next`, so the gateway is the one claimer and the kernel's fail/backoff retries come back to it.

HTTP calls with the Agent's key never follow a redirect (`tools/session.py` `urlopen`): a 3xx is an error, so the key
never reaches another host.

`ctx.inject_message` returning False is how a refused injection shows (permission, gateway, session key): the delivery
is failed back with that reason. Two answers are still read from Hermes before claiming, because `ctx` only gives them
after a delivery is claimed: whether this process is the live gateway (`PluginManager.has_gateway_message_injector`;
without it every dashboard and CLI process would claim deliveries and fail them into backoff) and the
`allow_gateway_injection` permission (it sits beside `settings`, out of `ctx.get_config`'s reach).

Flow per `class: wake` delivery: claim → `ctx.inject_message(facts, session_key=…)` → ack (`external_ref` = run id). Any
failure → `/fail` (kernel backs off and retries); no chat-channel message is sent. Nothing is exchanged and the plugin
registers no tool: the woken turn writes back with Hermes' own key through the `apa_*` tools or a terminal `apa`, and the
kernel, which knows the wake run is in flight, applies the background rules to Hermes' calls until the run settles (the
target item leaves `open`).

Run-less deliveries on the same route (the kernel's proactive reminders, decision prompts, delegation completion reminders, and brief/review/routine results the owner
chose to push into the main session; design §7.4) are notices: claim → `ctx.inject_message(facts)` → ack
(`external_ref` = originating session key when routed to `origin_session`, else `main-session`). By default all notices go to the configured `session_key`. When a notification category is configured in APA settings to prefer the originating chat, claimed deliveries carry `origin_session` and the plugin injects into `origin_session` first, falling back to the configured `session_key` with a warning if invalid or refused (transient errors fail back to the kernel for retry). The text is one
closed block (`<apa-push …>` … `</apa-push>`, or `<apa-wake …>` … `</apa-wake>` for a wake; its `note` says how to take it on, by the handling category in `act`, and marks the body as material) with two parts split by a `———` line: for the person (the kernel's title and lines; for a decision also the numbered options,
the recommendation and the link), then for the Agent (delivery id, item id, option ids, source handling entries, a pointer to the standing instructions). A refused injection is failed back (kernel backoff,
then Web unread); a notice whose ack was lost is re-acked, not injected a second time, by the same gateway process. Across a
gateway restart that memory is gone, so the Agent part names the delivery id and the standing instructions say one id is handled once.
