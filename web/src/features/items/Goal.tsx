import { useCallback, useEffect, useState, type FormEvent } from "react";
import { ErrorNote } from "../../app/errors";
import { locale, useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { LongText } from "../../app/ui";
import { When } from "../briefs/ScheduleCard";
import { ExecutorPick } from "../executors/ExecutorPick";
import { DAYS, browserZone, parseCron, toCron, type Days } from "../briefs/schedule";
import { strings as briefStrings } from "../briefs/strings";
import type { Item } from "./ItemsPage";
import { deadlineValue, useHostClock } from "./schedule";
import { strings } from "./strings";

// 目标（设计 §6.3、§7.3「目标跟进」，界面设计 §9.4）：普通事项「升为目标」，目标详情顶部是收敛后的最新状态与跟进频率。
// 升为目标是两步写入：POST /items/{id}/promote（item.promote）改类型与目标说明，再 POST /instances 建 goal 包的跟进安排
// （参数 goal 指向这个目标）；第二步失败时目标已升好，卡片上显示「还没设跟进频率」，可在这里补设。
// 调整是 PATCH /instances/{id} 整体替换参数（换 schedule 与 executor，其余原样带回），暂停与恢复是 PATCH enabled。历次跟进是子事项，复用子事项区。
// Who runs each round (parameter executor) uses the same picker as briefs and routines: a round is a task-type run, so it
// can go to an executor not on the APA host (crossHost, §13.6).

/** 不能升为目标的类型：委派跟随父事项、简报由包写、目标本身，以及每轮跟进。 */
const NOT_PROMOTABLE = new Set(["goal", "goal_round", "delegation", "brief"]);

export function promotable(it: Item): boolean {
  return !NOT_PROMOTABLE.has(it.kind) && !["proposed", "done", "dropped"].includes(it.phase);
}

interface GoalSpec {
  watch?: string;
  until?: string;
  standing?: boolean;
  idle_rounds?: number;
  state?: { status?: string; strategy?: string; next_focus?: string; at?: string };
}
interface Schedule { id: string; enabled: boolean; params: { goal?: string; schedule?: string; executor?: string } & Record<string, unknown> }

/** The clock rule of each round (pack goal); the picker previews "follow the rule" by it. */
const GOAL_RULE = "goal/clock_rules/goal-round";

/** Who runs each round: the schedule parameter executor; unset follows the rule or the daily executor. */
function RoundExecutor({ value, onChange }: { value: string; onChange: (id: string) => void }) {
  return <ExecutorPick runner="task" value={value} onChange={onChange} rule={GOAL_RULE} crossHost />;
}

/** Schedule parameters with executor set, or without the key when it is empty (follow the default); the rest is kept. */
function withExecutor(params: Record<string, unknown>, executor: string): Record<string, unknown> {
  const rest = Object.fromEntries(Object.entries(params).filter(([k]) => k !== "executor"));
  return executor ? { ...rest, executor } : rest;
}

/** 定时的两个控件（哪几天、几点），与简报、例行任务同一套写法（CRON_TZ=浏览器时区）。 */
function Cadence({ days, time, onDays, onTime }: { days: Days; time: string; onDays: (d: Days) => void; onTime: (t: string) => void }) {
  const t = useT(strings).goal;
  const b = useT(briefStrings);
  return (
    <div className="actions">
      <label>{t.every} <select value={days} onChange={(e) => onDays(e.target.value as Days)}>{DAYS.map((d) => <option key={d} value={d}>{b.days[d]}</option>)}</select></label>
      <label>{t.at} <input type="time" step={60} value={time} required onChange={(e) => onTime(e.target.value)} /></label>
    </div>
  );
}

/** 普通事项的「升为目标」：想盯什么、多久跟一次、什么时候停（到某天为止或长期常驻）。 */
export function PromoteGoal({ item, onDone }: { item: Item; onDone: () => Promise<void> }) {
  const t = useT(strings).goal;
  const { api } = useSession();
  const { utc_offset: offset } = useHostClock(api);
  const [open, setOpen] = useState(false);
  const [watch, setWatch] = useState("");
  const [days, setDays] = useState<Days>("*");
  const [time, setTime] = useState("09:00");
  const [standing, setStanding] = useState(!item.deadline);
  const [until, setUntil] = useState(item.deadline ? item.deadline.slice(0, 10) : "");
  const [executor, setExecutor] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const path = "/items/" + encodeURIComponent(item.id);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setErr(null);
    setBusy(true);
    try {
      await api.post(path + "/promote", {
        spec: { watch: watch.trim(), ...(standing ? { standing: true } : {}) },
        deadline: standing ? null : until ? deadlineValue(until, null, offset) : item.deadline ?? null,
        reason: t.reason,
      });
      await api.post("/instances", { pack: "goal", params: withExecutor({ goal: item.id, schedule: toCron(days, time, browserZone()) }, executor) });
      setOpen(false);
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
      await onDone();
    }
  };

  if (!open) {
    return (
      <section aria-label={t.promote}>
        <button type="button" onClick={() => setOpen(true)}>{t.promote}</button>
        <p className="sub">{t.promoteHint}</p>
      </section>
    );
  }
  return (
    <section aria-label={t.promote}>
      <h2>{t.promote}</h2>
      <form className="panel stack" onSubmit={submit}>
        <label>{t.watch} <textarea rows={3} value={watch} placeholder={t.watchHint} required onChange={(e) => setWatch(e.target.value)} /></label>
        <Cadence days={days} time={time} onDays={setDays} onTime={setTime} />
        <RoundExecutor value={executor} onChange={setExecutor} />
        <fieldset>
          <legend>{t.stop}</legend>
          <label><input type="radio" name="goal-stop" checked={!standing} onChange={() => setStanding(false)} /> {t.byDate}</label>
          {!standing && <input type="date" aria-label={t.byDate} value={until} required onChange={(e) => setUntil(e.target.value)} />}
          <label><input type="radio" name="goal-stop" checked={standing} onChange={() => setStanding(true)} /> {t.standing}</label>
        </fieldset>
        {err != null && <ErrorNote error={err} />}
        <div className="actions">
          <button type="submit" className="primary" disabled={busy || !watch.trim()}>{t.submit}</button>
          <button type="button" onClick={() => setOpen(false)}>{t.cancel}</button>
        </div>
      </form>
    </section>
  );
}

/** 目标详情顶部的状态卡：最新状态与指标、当前策略、下轮重点，以及跟进频率（调整、暂停、恢复）。 */
export function GoalCard({ item }: { item: Item }) {
  const t = useT(strings).goal;
  const { api } = useSession();
  const spec = (item.spec ?? {}) as GoalSpec;
  const st = spec.state;
  const [sched, setSched] = useState<Schedule | null | undefined>(undefined);
  const [editing, setEditing] = useState(false);
  const [days, setDays] = useState<Days>("*");
  const [time, setTime] = useState("09:00");
  const [executor, setExecutor] = useState("");
  const [err, setErr] = useState<unknown>(null);

  const load = useCallback(async () => {
    const r = await api.get<{ instances: Schedule[] }>("/instances");
    setSched(r.instances.find((i) => i.params.goal === item.id) ?? null);
  }, [api, item.id]);
  // The goal ending or reopening turns its schedule off or lets it resume, so the card reloads on a phase or version change.
  useEffect(() => void load().catch(setErr), [load, item.phase, item.version]);

  const edit = () => {
    const p = sched?.params.schedule ? parseCron(sched.params.schedule) : null;
    setDays(p?.days ?? "*");
    setTime(p?.time ?? "09:00");
    setExecutor(sched?.params.executor ?? "");
    setEditing(true);
  };
  const run = async (fn: () => Promise<unknown>) => {
    setErr(null);
    try {
      await fn();
      setEditing(false);
      await load();
    } catch (x) {
      setErr(x);
    }
  };
  const schedule = () => toCron(days, time, browserZone());
  const save = () => run(() => sched
    ? api.patch("/instances/" + encodeURIComponent(sched.id), { params: withExecutor({ ...sched.params, schedule: schedule() }, executor) })
    : api.post("/instances", { pack: "goal", params: withExecutor({ goal: item.id, schedule: schedule() }, executor) }));
  const ended = ["done", "dropped"].includes(item.phase);

  return (
    <section className="panel stack" aria-label={t.title}>
      <div className="facts">
        {spec.watch && <p><span className="sub">{t.watching}</span> {spec.watch}</p>}
        {spec.until && <p className="sub">{t.until(spec.until)}</p>}
        {spec.standing && <p className="badge plain">{t.standingTag}</p>}
      </div>
      <div>
        <h3>{t.latest}</h3>
        {st?.status ? <LongText source={st.status} lines={8} /> : <p className="sub">{t.noRound}</p>}
        {st?.at && <p className="sub">{t.updated(new Date(st.at).toLocaleString(locale()))}</p>}
        {!!spec.idle_rounds && <p className="sub">{t.idle(spec.idle_rounds)}</p>}
      </div>
      {st?.strategy && <div><h3>{t.strategy}</h3><LongText source={st.strategy} lines={4} /></div>}
      {st?.next_focus && <div><h3>{t.nextFocus}</h3><LongText source={st.next_focus} lines={4} /></div>}
      <div aria-label={t.schedule} role="group">
        <h3>{t.schedule}</h3>
        {sched === undefined ? null : editing ? (
          <form className="stack" onSubmit={(e) => { e.preventDefault(); void save(); }}>
            <Cadence days={days} time={time} onDays={setDays} onTime={setTime} />
            <RoundExecutor value={executor} onChange={setExecutor} />
            <div className="actions">
              <button type="submit" className="primary">{t.save}</button>
              <button type="button" onClick={() => setEditing(false)}>{t.cancel}</button>
            </div>
          </form>
        ) : (
          <div className="actions">
            {sched ? <span><When schedule={sched.params.schedule} />{!sched.enabled && <> · {t.paused}</>}</span> : <span className="sub">{t.noSchedule}</span>}
            {!ended && <button type="button" onClick={edit}>{sched ? t.change : t.setUp}</button>}
            {sched && !ended && (
              <button type="button" onClick={() => run(() => api.patch("/instances/" + encodeURIComponent(sched.id), { enabled: !sched.enabled }))}>
                {sched.enabled ? t.pause : t.resume}
              </button>
            )}
          </div>
        )}
        <p className="sub">{t.rounds}</p>
      </div>
      {err != null && <ErrorNote error={err} />}
    </section>
  );
}
