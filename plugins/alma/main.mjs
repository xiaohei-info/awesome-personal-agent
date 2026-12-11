/**
 * APA native plugin entrypoint for Alma.
 *
 * Loaded by Alma from `~/.config/alma/plugins/apa-alma/manifest.json` (`main: "main.mjs"`).
 * Exports `activate(context)` returning `{ dispose() }`.
 */
import { agentName, keyProblem, runApa } from "./lib/apa.mjs";
import { SETUP_HINT, createInjector, keyOwnerProblem, setupProblem } from "./lib/inject.mjs";
import { createReceiptCapturer } from "./lib/receipt.mjs";
import { createUsageRecorder } from "./lib/usage.mjs";
import { createStanding } from "./lib/standing.mjs";
import { buildDeclaration, createToolbox, discoverModels } from "./lib/tools.mjs";
import { createTurnEndTracker } from "./lib/turn_end.mjs";
import { createWakeService } from "./lib/wake.mjs";

export async function activate(context) {
  const logger = context?.logger || console;
  // Live view of the plugin settings (manifest `contributes.configuration`): a change applies without a restart.
  const setting = (key) => context?.settings?.get?.(key);
  const pluginConfig = {
    get agentName() {
      return setting("agentName");
    },
    get apaBin() {
      return setting("apaBin");
    },
    get preferDelegate() {
      return setting("preferDelegate");
    },
    get modelChoices() {
      return setting("modelChoices");
    },
    get standingInUserMd() {
      return setting("standingInUserMd");
    },
    get reinjectAfterCompaction() {
      return setting("reinjectAfterCompaction");
    },
    get wakeMode() {
      return setting("wakeMode");
    },
    get wakeThreadId() {
      return setting("wakeThreadId");
    },
    get routeDelegationToOrigin() {
      return setting("routeDelegationToOrigin");
    },
  };
  const disposables = [];

  const standing = createStanding({ logger, config: pluginConfig });
  const injector = createInjector({ logger, config: pluginConfig, standing });
  const usage = createUsageRecorder({ logger });
  const receipts = createReceiptCapturer({ logger, config: pluginConfig });
  const turnEnd = createTurnEndTracker({ logger, config: pluginConfig });
  const wake = createWakeService({ logger, config: pluginConfig, notify: (m) => context?.ui?.showWarning?.(m), onTurnPosted: turnEnd.posted, onTurnWithdrawn: turnEnd.withdraw });
  const toolbox = createToolbox({
    config: pluginConfig,
    getWakeStatus: () => wake.readiness(),
  });

  // 1. Register APA native tools
  if (context?.tools?.register) {
    disposables.push(...toolbox.registerAll(context));
  }

  // 2. Register Alma lifecycle & chat hooks
  if (context?.events?.on) {
    // Per-turn ledger injection
    disposables.push(
      context.events.on("chat.message.willSend", (input, output) => injector.onMessageWillSend(input, output), { priority: 10 }),
    );

    // Per-run token usage.json
    disposables.push(context.events.on("chat.message.didReceive", (input) => usage.onMessageDidReceive(input)));
    // Flow turns woken in the main session report their end (apa flow turn-ended) once the thread's answer is final
    disposables.push(context.events.on("chat.message.didReceive", (input) => turnEnd.onMessageDidReceive(input)));

    // Tool access gating (read/edit/full) + per-call thread keys for apa_* tools
    disposables.push(
      context.events.on("tool.willExecute", (input, output) => toolbox.onToolWillExecute(input, output), {
        priority: 20,
      }),
    );

    // Tool dispatch receipt capture + cleanup
    disposables.push(
      context.events.on("tool.didExecute", async (input) => {
        toolbox.forgetCall(input?.args);
        await receipts.onToolDidExecute(input);
      }),
    );

    disposables.push(
      context.events.on("tool.onError", (input) => {
        toolbox.forgetCall(input?.args);
      }),
    );

    // Sub-agent token usage rollup (Task sub-agents are not captured or reported)
    disposables.push(
      context.events.on("chat.subagent.didComplete", (input) => receipts.onSubagentDidComplete(input)),
    );

    // Clean per-thread caches when threads are deleted
    disposables.push(
      context.events.on("thread.deleted", (input) => {
        if (input?.threadId) {
          injector.clearThread(input.threadId);
        }
      }),
    );

    // Auto-submit native Alma declaration once Alma is ready (if Alma's APA key is saved)
    disposables.push(
      context.events.on("app.ready", async () => {
        if (keyProblem(pluginConfig)) return; // checkSetup has said so
        try {
          const status = wake.readiness();
          const modelChoices = await discoverModels({ config: pluginConfig });
          const body = buildDeclaration({ wakeReady: status.ready, wakeMissing: status.missing, modelChoices });
          const res = await runApa(["declare", "-"], { config: pluginConfig, stdin: JSON.stringify(body) });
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

  // 3. Say clearly when the key is missing, and put the standing instructions into USER.md. Neither delays activation.
  const checkSetup = async () => {
    const missing = keyProblem(pluginConfig);
    let problem = missing ? `${missing}. ${SETUP_HINT}` : "";
    if (!problem) {
      const who = await runApa(["whoami"], { config: pluginConfig });
      problem = setupProblem(who) || keyOwnerProblem(who, agentName(pluginConfig));
    }
    if (!problem) {
      const unchosen = wake.readiness().missing.find((m) => m.how && /wakeMode/.test(m.how.en));
      if (unchosen) context?.ui?.showWarning?.(`APA plugin: ${unchosen.zh}。${unchosen.how.zh}`);
      return;
    }
    logger.warn?.(`[apa-alma] ${problem}`);
    context?.ui?.showWarning?.(`APA plugin: ${problem}`);
  };
  const ready = Promise.all([checkSetup(), standing.sync()]).catch((err) => logger.warn?.("[apa-alma] startup check:", err?.message || err));

  // 4. Start the wake poller (delivery mode comes from the plugin settings)
  wake.start();

  logger.info?.("[apa-alma] plugin activated");

  return {
    ready,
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
