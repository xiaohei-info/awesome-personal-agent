# Quickstart

Chinese version: [简体中文](quickstart.zh-CN.md)

Goal: install within an hour, see the first value, and know how to investigate when something breaks.

## 1. Install

Get the `apa` that matches your system from the release package (a single static binary containing the kernel, CLI, Web UI and built-in capability packs). Check the hash list first, then put it on your `PATH`:

```sh
sha256sum -c SHA256SUMS      # every file in the list should be OK
apa version                  # version number, build commit, each data structure version and the protocol versions
```

No compiler toolchain or source checkout is needed. Source programs, ext, plugin packages and deployment samples are all in the same release package.

## 2. Initialize and start

```sh
apa init      # create the data directory (default ~/.apa, override with APA_HOME) and set the Web login password
apa serve     # start the service; by default it listens on this machine only
```

The password must be at least 12 characters. By default `apa serve` listens only on the loopback address, and then no extra configuration is needed. On an always-on host, register `apa serve` as a system service; see `deploy/systemd/` in the release package for a sample.

## 3. See the first value

1. Open the local address printed by `apa serve` in a browser and log in with the password you just set.
2. On the Web, create a project and an item, and give it a deadline or a planned date (optionally also a time slot); scheduled items can be viewed by day, week or month under "Today › Calendar".
3. Open the "Today" view (on the Web, or `apa today` on the command line): items due or planned for today are here.
4. Set the item to "Waiting", and a follow-up reminder arrives when it is due; this step needs only the kernel, no model endpoint and no Agent.

## 4. Self-check

```sh
apa doctor
```

`apa doctor` is read-only. It gives a conclusion for each check (ok, warning, error) and the next step, and tells you which of the three run tiers you are on and what is missing to reach the next one. Exit code 0 means no error-level conclusions; 1 means there are some.

## 5. Go up a tier (optional)

- Model endpoints: configure a generate endpoint under "Settings › Models" on the Web; a judge endpoint is optional. After filling in the address and key, click "Fetch models" and pick from the list (if none can be fetched, type it in), then click "Test connection" to confirm it works, and save; for each endpoint choose whether it is on this machine or external (`locality`). An external endpoint lets source content leave your host, so first read "outbound scope" in the [security notes](security.md).
  - Generate endpoint: first choose the protocol, matching the interface the endpoint actually speaks: "OpenAI Chat Completions" (`/chat/completions`, the default, usually the choice for local inference servers), "OpenAI Responses" (`/responses`), "Anthropic Messages" (`/messages`) or "Google Gemini native" (`/v1beta/models/...:generateContent`). When you reach Claude models through a gateway such as New API or Magpie, choose "Anthropic Messages"; for Gemini models choose "Google Gemini native". When a gateway converts one interface into another, structured-output constraints may be lost and drafting fails item by item. "Test connection" tries once with the real constraints used for drafting proposals, and the result states the protocol and the native structured-output method; when it says "The endpoint may not support structured output; try another protocol", switch to another one and test again. See Appendix D.7 for details.
  - Judge endpoint: the protocol defaults to "TypeSafe Jev (System One API)", with the address prefilled as `https://api.typesafe.ai/v1` and the model `jev-latest`; fill in the key and you can "Test connection". When direct access is restricted by region ("Test connection" reports "The service is not available from this network location"), you can enter a compatible gateway address: change the address to the gateway's interface root (APA appends `/systemone`), and write the model name the way the gateway expects. The timeout is prefilled as 30000 milliseconds because the first call may take about 10 seconds. For a classification service you deploy yourself, choose "Self-hosted classifier (probability-judgment/1)" and enter the full path as the address. No conversion program needs to be written.
- Agent: under "Settings › Agents" choose "+ Connect a new program" for the Agent you use (for Hermes, paste `plugins/hermes/headless/declaration.json` from the release package; for Alma, `plugins/alma/headless/declaration.json`), then create its key on that Agent's page; install the APA plugin in the Agent with the APA address and that key ([Hermes plugins](../../plugins/hermes/README.md), [Alma plugin](../../plugins/alma/README.md); any other command-line Agent logs in with `apa login --url <url> --token -`, see [the install guide for Agents](install-for-agents.md)); then under "Settings › Agents" allow APA to start it in the background, and in the roles at the top of the "Executors" page choose its executor as the daily executor (the main executor that acts as your own Agent is chosen here too). Briefs and weekly reviews are scheduled by default (weekday brief at 08:30, weekly review on Fridays at 17:30), and after this step they start from the next scheduled time; open a card under "Today › Briefs" to change the time, projects and writing instructions.
- Sources: source programs that ship with the repository bring their own name when registered (such as "iCloud Mail", "Apple Calendar", "GitHub"), prefilled in the form and editable; your own scripts or programs must be named when registered. You can rename them later on the Sources page. Then choose the default project and the outbound scope; the bundled pull programs are authenticated with `apa source auth <id>`.

For what each tier can do, see [the three run tiers](run-tiers.md).
