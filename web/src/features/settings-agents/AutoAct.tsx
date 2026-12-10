import { EmptyState, Skeleton } from "../../app/ui";
import { useLang, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import type { Doc, Save } from "../../app/policy-cards";
import { entryOf } from "../../app/values";
import { ExecutorPick, type Runner } from "../executors/ExecutorPick";
import { RuleRow, SOURCE_RULES, useRules, type Rule } from "../rules/RuleRow";
import { strings as ruleStrings } from "../rules/strings";
import { autoAct as strings } from "./strings";

// 设置 › Agent ›「替我动手」（界面设计 §6.1、§9.8）：不跟来源绑定的动作类与其他规则，只切模式、选执行者，不编辑规则内容。
// 来源规则（source_rules）在消息来源页随来源管理（§9.7），不在这里重复；
// 提醒类规则（class: reminder）的模式由提醒与推送 › 自动规则的单选写（不提醒即关），也不在这里重复。
// 模式、用哪个执行者（rule_executor）、在哪里做都是即改即存，旁边写「已保存」；用哪个执行者默认收起成一行。
// 以你的身份运行的规则（runner=main_session）另可覆盖在哪里做：写 /settings/policy 的 main_session_launch.by_rule，
// by_harness 原样带回；没覆盖就沿用执行者所属 Agent 的设置（§13.6）。策略文档与本页其他卡片共用（pol、save），版本号不各记一份。

interface Launch { by_harness?: Record<string, string>; by_rule?: Record<string, string> }

function LaunchPick({ name, value, onChange }: { name: string; value: string; onChange: (v: string) => void }) {
  const t = useT(strings);
  return (
    <select aria-label={t.launchOf(name)} value={value || "inherit"} onChange={(e) => onChange(e.target.value === "inherit" ? "" : e.target.value)}>
      {["inherit", "headless", "wake"].map((v) => <option key={v} value={v}>{t.launchHow[v]}</option>)}
    </select>
  );
}

export function AutoAct({ pol, save }: { pol: Doc; save: Save }) {
  const lang = useLang();
  const t = useT(strings);
  const hint = useT(ruleStrings).hint;
  const rules = useRules();
  const ruleExecutors = (pol.rule_executor ?? {}) as Record<string, string>;
  const launch = pol.main_session_launch as Launch | undefined;

  async function write(key: string, body: unknown) {
    try {
      await save("policy", body);
      rules.setNote({ key });
    } catch (e) {
      rules.setNote({ key, error: e }); // 选择框的值仍是服务端未改动的原值
    }
  }
  function setExecutor(key: string, id: string) {
    const next = { ...ruleExecutors };
    if (id) next[key] = id;
    else delete next[key];
    return write(key, { rule_executor: next, version: pol.version });
  }
  function setRuleLaunch(r: Rule, v: string) {
    const by_rule = { ...(launch?.by_rule ?? {}) };
    if (v) by_rule[r.key] = v;
    else delete by_rule[r.key];
    return write(r.key, { main_session_launch: { by_harness: launch?.by_harness ?? {}, by_rule } });
  }

  const shown = (rules.rules ?? []).filter((r) => r.group !== SOURCE_RULES);
  const groups = (["action", "other"] as const)
    .map((g) => ({ g, list: shown.filter((r) => (r.class ?? "other") === g) }))
    .filter((x) => x.list.length);

  return (
    <>
      {rules.error != null && <ErrorNote error={rules.error} />}
      {!rules.rules && rules.error == null && <Skeleton shape="card" label={t.loading} />}
      {rules.rules && !groups.length && <EmptyState title={t.none} />}
      {groups.map(({ g, list }) => (
        <section key={g} aria-label={t.groups[g]} className="panel" id={"auto-" + g}>
          <h2>{t.groups[g]}</h2>
          <ul className="rows">
            {list.map((r) => (
              <RuleRow key={r.key} r={r} rules={rules} sub={entryOf(lang, "ruleGroup", r.group)?.label ?? r.group}>
                {r.runner && <ExecutorPick collapsed runner={r.runner as Runner} value={ruleExecutors[r.key] ?? ""} onChange={(id) => void setExecutor(r.key, id)} />}
                {r.runner === "main_session" && <LaunchPick name={rules.nameOf(r)} value={launch?.by_rule?.[r.key] ?? ""} onChange={(v) => void setRuleLaunch(r, v)} />}
              </RuleRow>
            ))}
          </ul>
          <p className="sub">{hint}</p>
        </section>
      ))}
    </>
  );
}
