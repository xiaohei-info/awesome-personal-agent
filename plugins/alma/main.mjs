/**
 * APA native plugin entrypoint for Alma.
 *
 * Loaded by Alma from `~/.config/alma/plugins/apa-alma/manifest.json` (`main: "main.mjs"`).
 * Exports `activate(context)` returning `{ dispose() }`.
 */
import { runApa } from "./lib/apa.mjs";
import { createCapturer } from "./lib/capture.mjs";
import { createInjector } from "./lib/inject.mjs";
import { createReceiptCapturer } from "./lib/receipt.mjs";
import { buildDeclaration, createToolbox } from "./lib/tools.mjs";
import { createWakeService } from "./lib/wake.mjs";

export async function activate(context) {
  const logger = context?.logger || console;
  const pluginConfig = context?.config || null;
  const disposables = [];

  const injector = createInjector({ logger, config: pluginConfig });
  const capturer = createCapturer({ logger });
  const receipts = createReceiptCapturer({ logger });
  const wake = createWakeService({ logger });
  const toolbox = createToolbox({
    config: pluginConfig,
    getWakeStatus: () => wake.readiness(),
  });

  // 1. Register APA native tools + wake CLI tool
  if (context?.tools?.register) {
    disposables.push(...toolbox.registerAll(context));
    disposables.push(context.tools.register("apa_wake_cli", wake.wakeCliToolDef));
  }

  // 2. Register Alma lifecycle & chat hooks
  if (context?.events?.on) {
    // Standing instructions injection
    disposables.push(
      context.events.on("chat.system.transform", (input, output) => injector.onSystemTransform(input, output), {
        priority: 10,
      }),
    );

    // Record raw human prompt BEFORE incremental injection modifies output.content
    disposables.push(
      context.events.on(
        "chat.message.willSend",
        async (input, output) => {
          capturer.noteUserMessage(input);
          await injector.onMessageWillSend(input, output);
        },
        { priority: 10 },
      ),
    );

    // Conversation turn capture + per-run token usage.json
    disposables.push(
      context.events.on("chat.message.didReceive", (input) => capturer.onMessageDidReceive(input)),
    );

    // Tool access gating (read/edit/full) + threadId propagation for apa_* tools
    disposables.push(
      context.events.on("tool.willExecute", (input, output) => toolbox.onToolWillExecute(input, output), {
        priority: 20,
      }),
    );

    // Tool dispatch receipt capture + cleanup
    disposables.push(
      context.events.on("tool.didExecute", async (input) => {
        toolbox.cleanupThreadId(input?.tool);
        await receipts.onToolDidExecute(input);
      }),
    );

    disposables.push(
      context.events.on("tool.onError", (input) => {
        toolbox.cleanupThreadId(input?.tool);
      }),
    );

    // Subagent completion receipt + usage rollup
    disposables.push(
      context.events.on("chat.subagent.didComplete", (input) => receipts.onSubagentDidComplete(input)),
    );

    // Clean per-thread caches when threads are deleted
    disposables.push(
      context.events.on("thread.deleted", (input) => {
        if (input?.threadId) {
          injector.clearThread(input.threadId);
          capturer.clearThread(input.threadId);
        }
      }),
    );

    // Auto-submit native Alma declaration once Alma is ready (if APA_URL & APA_TOKEN are configured)
    disposables.push(
      context.events.on("app.ready", async () => {
        if (!process.env.APA_URL || !process.env.APA_TOKEN) return;
        try {
          const status = wake.readiness();
          const body = buildDeclaration({ wakeReady: status.ready, wakeMissing: status.missing });
          const res = await runApa(["declare", "-"], { stdin: JSON.stringify(body) });
          if (res.ok) {
            logger.info?.("[apa-alma] startup declaration synced");
          } else {
            logger.warn?.("[apa-alma] startup declaration sync skipped:", res.stderr || res.stdout);
          }
        } catch (err) {
          logger.warn?.("[apa-alma] startup declaration error:", err?.message || err);
        }
      }),
    );
  }

  // 3. Start opt-in wake poller if configured
  wake.start();

  logger.info?.("[apa-alma] plugin activated");

  return {
    dispose() {
      wake.stop();
      for (const d of disposables) {
        try {
          d?.dispose?.();
        } catch {}
      }
      logger.info?.("[apa-alma] plugin deactivated");
    },
  };
}

export default activate;
