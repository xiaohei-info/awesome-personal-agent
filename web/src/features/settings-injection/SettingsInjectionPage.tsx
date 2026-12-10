import { useCallback, useEffect, useState } from "react";
import { PreText } from "../../app/ui";
import { useSession } from "../../app/session";
import { errorText as msg, useT } from "../../app/i18n";
import { Card, PolicyPage, reject, useDraft } from "../../app/policy-cards";
import { strings } from "./strings";

// 设置 › 给 Agent 的说明（§11.6，决定 113）：GET /injections 是清单（每处的时机、触发条件、长度、版本、内置还是自定义与全文，
// 与内核实际渲染同一组函数）；GET/PUT /settings/injection 存常驻说明的自定义全文（空为跟随内置）、代办约定（决定 137，只有本人能改，
// 出厂为空）与等你处理的提醒节奏。校验以服务端为准。
export interface InjectionRow {
  id: string;
  timings: string[];
  trigger: string;
  customizable: boolean;
  custom: boolean;
  text: string;
  builtin: string;
  length: number;
  version: string;
}
export interface InjectionSettings {
  version: number;
  standing_instructions: string;
  standing_rules: string;
  pending_reminders: { due_window_hours: number; repeat_hours: number };
}

const MAX_STANDING = 12000;
const MAX_RULES = 4000;

// 清单按「给谁」分组（键是 kernel/inject 的登记键，不改内核）：主对话的 Agent、APA 派出的后台执行者、两边都用。
// 内核新登记、这里还没归组的放进「其他」，不丢。
const GROUPS = [
  { key: "main", ids: ["standing", "standing-rules", "turn", "push-notes", "push-acts", "push", "wake"] },
  { key: "run", ids: ["run-task", "run-task-remote", "run-task-remote-schedule", "resume"] },
  { key: "both", ids: ["envelope"] },
] as const;
const MAX_HOURS = 168;

export function SettingsInjectionPage() {
  const t = useT(strings);
  const { api } = useSession();
  const [rows, setRows] = useState<InjectionRow[] | null>(null);
  const [budget, setBudget] = useState(0);
  const [doc, setDoc] = useState<InjectionSettings | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    setError(null);
    try {
      const [list, settings] = await Promise.all([
        api.get<{ injections: InjectionRow[]; turn_budget: number }>("/injections"),
        api.get<InjectionSettings>("/settings/injection"),
      ]);
      setRows(list.injections);
      setBudget(list.turn_budget);
      setDoc(settings);
    } catch (e) {
      setError(msg(e));
    }
  }, [api]);

  useEffect(() => {
    void load();
  }, [load]);

  const save = async (body: Partial<InjectionSettings>) => {
    const next = await api.put<InjectionSettings>("/settings/injection", body);
    setDoc(next);
    const list = await api.get<{ injections: InjectionRow[]; turn_budget: number }>("/injections");
    setRows(list.injections);
    return next.version;
  };

  const standing = rows?.find((r) => r.id === "standing");
  return (
    <PolicyPage title={t.title} lede={t.lede} error={error} ready={!!rows && !!doc} onRetry={() => void load()}>
      {rows && doc && (
        <>
          <section aria-label={t.listTitle} className="panel stack">
            <h2>{t.listTitle}</h2>
            {[...GROUPS, { key: "other", ids: [] as string[] }].map((g) => {
              const known = GROUPS.flatMap((x) => x.ids as readonly string[]);
              const list = rows.filter((r) => (g.key === "other" ? !known.includes(r.id) : (g.ids as readonly string[]).includes(r.id)));
              if (!list.length) return null;
              return (
                <section key={g.key} aria-label={t.groups[g.key].title} data-testid={"injection-group-" + g.key}>
                  <h3>{t.groups[g.key].title}</h3>
                  <p className="sub">{t.groups[g.key].who}</p>
                  {t.groups[g.key].note && <p className="sub">{t.groups[g.key].note}</p>}
                  <ul className="rows">
                    {list.map((r) => <InjectionItem key={r.id} row={r} budget={budget} />)}
                  </ul>
                </section>
              );
            })}
            <p className="sub">{t.listHint}</p>
          </section>
          {standing && (
            <StandingCard value={doc.standing_instructions} builtin={standing.builtin} onSave={(text) => save({ standing_instructions: text })} />
          )}
          <RulesCard value={doc.standing_rules ?? ""} onSave={(text) => save({ standing_rules: text })} />
          <PacingCard doc={doc} save={save} />
        </>
      )}
    </PolicyPage>
  );
}

/** 清单的一行：产品语言的名称、时机与触发条件，长度、版本、内置还是自定义；点开看全文。 */
function InjectionItem({ row, budget }: { row: InjectionRow; budget: number }) {
  const t = useT(strings);
  const [open, setOpen] = useState(false);
  const name = t.names[row.id] ?? row.id;
  return (
    <li data-testid={"injection-" + row.id}>
      <strong>{name}</strong>
      <p className="sub">
        {t.hooks}{t.colon}{row.timings.map((x) => t.hook[x] ?? x).join(t.listSep)} · {t.trigger}{t.colon}{t.triggerText[row.trigger] ?? row.trigger}
      </p>
      {t.scope[row.id] && <p className="sub">{t.scope[row.id]}</p>}
      <p className="sub">
        {t.length(row.length)} · {t.version(row.version)} · {row.custom ? t.custom : t.builtin}
        {row.timings.includes("turn") && row.id === "envelope" && budget > 0 && <> · {t.turnBudget(budget)}</>}
      </p>
      <button type="button" className="quiet" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? t.hideText : t.showText}</button>
      {open && <PreText aria-label={name} data-testid={"injection-text-" + row.id}>{row.text}</PreText>}
    </li>
  );
}

// 存的值为空就是「跟随内置」（随升级更新）；与内置相同按没改过存；自定义时「恢复跟随内置」当场存空串（同来源处理的说明）。
function StandingCard({ value, builtin, onSave }: { value: string; builtin: string; onSave: (text: string) => Promise<number> }) {
  const t = useT(strings);
  const base = builtin.trim();
  const [text, setText, dirty] = useDraft(value, () => value || base);
  const custom = value !== "";
  const following = text.trim() === base;
  const submit = () => {
    const trimmed = text.trim();
    if (trimmed.length > MAX_STANDING) return reject(t.promptTooLong(MAX_STANDING));
    return onSave(trimmed === base ? "" : trimmed);
  };
  return (
    <Card title={t.standingTitle} hint={t.standingHint} dirty={dirty || (custom && following)} onSave={submit}>
      <p className="sub">{custom ? t.promptCustom : t.promptBuiltin}</p>
      <p className="sub">{t.tagHint}</p>
      <textarea rows={16} aria-label={t.standingTitle} value={text} onChange={(e) => setText(e.target.value)} />
      <div className="actions">
        {(custom || !following) && (
          <button type="button" className="quiet" data-save onClick={() => setText(base)}>{custom ? t.followBuiltin : t.resetDefault}</button>
        )}
      </div>
    </Card>
  );
}

// 代办约定：本人写的、Agent 可以不问就替本人办的事，一行一条；出厂为空。只有本人能改（服务端要求刚输过口令，api 层会弹出）。
function RulesCard({ value, onSave }: { value: string; onSave: (text: string) => Promise<number> }) {
  const t = useT(strings);
  const [text, setText, dirty] = useDraft(value, () => value);
  const submit = () => {
    const trimmed = text.trim();
    if (trimmed.length > MAX_RULES) return reject(t.promptTooLong(MAX_RULES));
    return onSave(trimmed);
  };
  return (
    <Card title={t.rulesTitle} hint={t.rulesHint} dirty={dirty} onSave={submit}>
      <p className="sub">{t.rulesWhat}</p>
      <p className="sub">{t.rulesAfter}</p>
      <textarea rows={6} aria-label={t.rulesTitle} placeholder={t.rulesPlaceholder} value={text} onChange={(e) => setText(e.target.value)} />
    </Card>
  );
}

function PacingCard({ doc, save }: { doc: InjectionSettings; save: (b: Partial<InjectionSettings>) => Promise<number> }) {
  const t = useT(strings);
  const p = doc.pending_reminders;
  const init = () => ({ window: String(p.due_window_hours), repeat: String(p.repeat_hours) });
  const [d, setD, dirty] = useDraft(p, init);
  const ok = (v: string) => Number.isInteger(Number(v)) && Number(v) >= 1 && Number(v) <= MAX_HOURS;
  const onSave = () => {
    if (!ok(d.window) || !ok(d.repeat)) return reject(t.hoursBad);
    return save({ pending_reminders: { due_window_hours: Number(d.window), repeat_hours: Number(d.repeat) } });
  };
  return (
    <Card title={t.pacingTitle} hint={t.pacingHint} dirty={dirty} onSave={onSave}>
      <p>
        <label>
          {t.windowLabel}{" "}
          <input type="number" min={1} max={MAX_HOURS} value={d.window} onChange={(e) => setD({ ...d, window: e.target.value })} /> {t.hours}
        </label>
      </p>
      <p>
        <label>
          {t.repeatLabel}{" "}
          <input type="number" min={1} max={MAX_HOURS} value={d.repeat} onChange={(e) => setD({ ...d, repeat: e.target.value })} /> {t.hours}
        </label>
      </p>
    </Card>
  );
}
