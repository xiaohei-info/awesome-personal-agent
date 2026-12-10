import { useCallback, useEffect, useState, type FormEvent } from "react";
import { ErrorNote } from "../../app/errors";
import { locale, useT } from "../../app/i18n";
import { inFlight, since, useRunning } from "../../app/running";
import { useSession } from "../../app/session";
import { Disclosure, LongText } from "../../app/ui";
import { When } from "../briefs/ScheduleCard";
import { ExecutorPick } from "../executors/ExecutorPick";
import { SteerRun, StopRun } from "../executors/RunBits";
import { DAYS, browserZone, parseCron, toCron, type Days } from "../briefs/schedule";
import { strings as briefStrings } from "../briefs/strings";
import type { Item } from "./ItemsPage";
import { deadlineValue, useHostClock } from "./schedule";
import { strings } from "./strings";

// 目标（设计 §6.3、§7.3「目标跟进」，界面设计 §9.4）：普通事项「升为目标」，支持「定期关注（watch）」与「持续推进（drive）」。
// 升为目标是两步写入：POST /items/{id}/promote 改类型与目标说明，再 POST /instances 建 goal 包的安排（drive 模式可选 schedule，
// 勾选「开启后立即跑第一轮」时再 POST /instances/{id}/run）。目标详情顶部在 drive 模式展示实时推进状态栏（轮次进度、运行态、
// 递话、停止、倒计时/下一次唤醒时间、立即跑一轮、暂停/恢复）。

/** 不能升为目标的类型：委派跟随父事项、简报由包写、目标本身，以及每轮跟进。 */
const NOT_PROMOTABLE = new Set(["goal", "goal_round", "delegation", "brief"]);

export function promotable(it: Item): boolean {
  return !NOT_PROMOTABLE.has(it.kind) && !["proposed", "done", "dropped"].includes(it.phase);
}

interface DriveConfig {
  max_rounds?: number;
  cooldown_sec?: number;
  cwd_mode?: "project_checkout" | "run_dir" | "";
  reuse_session?: boolean;
}

interface GoalSpec {
  mode?: "watch" | "drive";
  watch?: string;
  until?: string;
  standing?: boolean;
  idle_limit?: number;
  drive?: DriveConfig;
  idle_rounds?: number;
  state?: {
    status?: string;
    strategy?: string;
    next_focus?: string;
    verification?: string;
    rounds_used?: number;
    next_at?: string;
    session_id?: string;
    round?: string;
    at?: string;
  };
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

/** Format remaining duration from now until target ISO timestamp using localized strings; empty if already due. */
function countdown(atIso: string, nowMs: number, fmt: (h: number, m: number, s: number) => string): string {
  const diff = Math.floor((Date.parse(atIso) - nowMs) / 1000);
  if (!Number.isFinite(diff) || diff <= 0) return "";
  const h = Math.floor(diff / 3600);
  const m = Math.floor((diff % 3600) / 60);
  const s = diff % 60;
  return fmt(h, m, s);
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

/** 普通事项的「升为目标」：支持定期关注（watch）与持续推进（drive）。 */
export function PromoteGoal({ item, onDone }: { item: Item; onDone: () => Promise<void> }) {
  const t = useT(strings).goal;
  const { api } = useSession();
  const { utc_offset: offset } = useHostClock(api);
  const [open, setOpen] = useState(false);
  const [mode, setMode] = useState<"watch" | "drive">("watch");
  const [watch, setWatch] = useState("");
  const [untilText, setUntilText] = useState("");
  const [days, setDays] = useState<Days>("*");
  const [time, setTime] = useState("09:00");
  const [standing, setStanding] = useState(!item.deadline);
  const [untilDate, setUntilDate] = useState(item.deadline ? item.deadline.slice(0, 10) : "");
  const [maxRounds, setMaxRounds] = useState(10);
  const [cooldownSec, setCooldownSec] = useState(120);
  const [idleLimit, setIdleLimit] = useState(2);
  const [cwdMode, setCwdMode] = useState<"" | "project_checkout" | "run_dir">("");
  const [reuseSession, setReuseSession] = useState(true);
  const [startNow, setStartNow] = useState(true);
  const [executor, setExecutor] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const path = "/items/" + encodeURIComponent(item.id);
  const isDrive = mode === "drive";
  const canSubmit = isDrive ? !!untilText.trim() && cooldownSec >= 15 && maxRounds >= 0 && idleLimit >= 0 : !!watch.trim();

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!canSubmit) return;
    setErr(null);
    setBusy(true);
    try {
      if (isDrive) {
        const drive: DriveConfig = {
          max_rounds: maxRounds,
          cooldown_sec: cooldownSec,
          reuse_session: reuseSession,
          ...(cwdMode ? { cwd_mode: cwdMode } : {}),
        };
        await api.post(path + "/promote", {
          spec: {
            mode: "drive",
            until: untilText.trim(),
            ...(watch.trim() ? { watch: watch.trim() } : {}),
            idle_limit: idleLimit,
            drive,
          },
          deadline: untilDate ? deadlineValue(untilDate, null, offset) : null,
          reason: t.reason,
        });
        const inst = await api.post<{ id: string }>("/instances", {
          pack: "goal",
          params: withExecutor({ goal: item.id }, executor),
        });
        if (startNow && inst?.id) {
          await api.post("/instances/" + encodeURIComponent(inst.id) + "/run", {});
        }
      } else {
        await api.post(path + "/promote", {
          spec: {
            watch: watch.trim(),
            ...(untilText.trim() ? { until: untilText.trim() } : {}),
            ...(standing ? { standing: true } : {}),
          },
          deadline: standing ? null : untilDate ? deadlineValue(untilDate, null, offset) : item.deadline ?? null,
          reason: t.reason,
        });
        await api.post("/instances", { pack: "goal", params: withExecutor({ goal: item.id, schedule: toCron(days, time, browserZone()) }, executor) });
      }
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
        <fieldset>
          <legend>{t.mode}</legend>
          <div className="actions">
            <label><input type="radio" name="goal-mode" checked={!isDrive} onChange={() => setMode("watch")} /> {t.modeWatch}</label>
            <label><input type="radio" name="goal-mode" checked={isDrive} onChange={() => setMode("drive")} /> {t.modeDrive}</label>
          </div>
        </fieldset>
        {isDrive ? (
          <>
            <label>{t.untilField} <textarea rows={3} value={untilText} placeholder={t.untilHint} required onChange={(e) => setUntilText(e.target.value)} /></label>
            {!untilText.trim() && <p className="sub">{t.untilRequired}</p>}
            <label>{t.watchOptional} <input type="text" value={watch} placeholder={t.watchHint} onChange={(e) => setWatch(e.target.value)} /></label>
            <RoundExecutor value={executor} onChange={setExecutor} />
            <Disclosure summary={<span>{t.drivePacing} · <span className="sub">{t.drivePacingSummary(maxRounds, cooldownSec, idleLimit)}</span></span>}>
              <div className="stack">
                <div className="actions">
                  <label>{t.maxRounds} <input type="number" min={0} value={maxRounds} onChange={(e) => setMaxRounds(Math.max(0, Number(e.target.value) || 0))} /></label>
                  <label>{t.cooldownSec} <input type="number" min={15} value={cooldownSec} onChange={(e) => setCooldownSec(Math.max(15, Number(e.target.value) || 15))} /></label>
                  <label>{t.idleLimit} <input type="number" min={0} value={idleLimit} onChange={(e) => setIdleLimit(Math.max(0, Number(e.target.value) || 0))} /></label>
                </div>
                <label>{t.cwdMode}{" "}
                  <select value={cwdMode} onChange={(e) => setCwdMode(e.target.value as "" | "project_checkout" | "run_dir")}>
                    <option value="">{t.cwdAuto}</option>
                    <option value="project_checkout">{t.cwdCheckout}</option>
                    <option value="run_dir">{t.cwdRunDir}</option>
                  </select>
                </label>
                <label><input type="checkbox" checked={reuseSession} onChange={(e) => setReuseSession(e.target.checked)} /> {t.reuseSession}</label>
              </div>
            </Disclosure>
            <label>{t.deadlineOptional} <input type="date" aria-label={t.deadlineOptional} value={untilDate} onChange={(e) => setUntilDate(e.target.value)} /></label>
            <label><input type="checkbox" checked={startNow} onChange={(e) => setStartNow(e.target.checked)} /> {t.startNow}</label>
          </>
        ) : (
          <>
            <label>{t.watch} <textarea rows={3} value={watch} placeholder={t.watchHint} required onChange={(e) => setWatch(e.target.value)} /></label>
            <label>{t.untilOptional} <input type="text" value={untilText} placeholder={t.untilHint} onChange={(e) => setUntilText(e.target.value)} /></label>
            <Cadence days={days} time={time} onDays={setDays} onTime={setTime} />
            <RoundExecutor value={executor} onChange={setExecutor} />
            <fieldset>
              <legend>{t.stop}</legend>
              <label><input type="radio" name="goal-stop" checked={!standing} onChange={() => setStanding(false)} /> {t.byDate}</label>
              {!standing && <input type="date" aria-label={t.byDate} value={untilDate} required onChange={(e) => setUntilDate(e.target.value)} />}
              <label><input type="radio" name="goal-stop" checked={standing} onChange={() => setStanding(true)} /> {t.standing}</label>
            </fieldset>
          </>
        )}
        {err != null && <ErrorNote error={err} />}
        <div className="actions">
          <button type="submit" className="primary" disabled={busy || !canSubmit}>{t.submit}</button>
          <button type="button" onClick={() => setOpen(false)}>{t.cancel}</button>
        </div>
      </form>
    </section>
  );
}

/** 目标详情顶部的状态卡：最新状态与指标、验证结果、策略与下轮重点，drive 模式含实时推进状态条与控制按钮。 */
export function GoalCard({ item, linked = [], onChanged }: { item: Item; linked?: Item[]; onChanged?: () => Promise<void> }) {
  const t = useT(strings).goal;
  const { api } = useSession();
  const { active, reload: reloadRunning } = useRunning();
  const spec = (item.spec ?? {}) as GoalSpec;
  const st = spec.state;
  const isDrive = spec.mode === "drive";
  const maxRounds = spec.drive?.max_rounds ?? 10;
  const cooldownSec = spec.drive?.cooldown_sec ?? 120;
  const roundsUsed = st?.rounds_used ?? 0;

  const [sched, setSched] = useState<Schedule | null | undefined>(undefined);
  const [editing, setEditing] = useState(false);
  const [days, setDays] = useState<Days>("*");
  const [time, setTime] = useState("09:00");
  const [executor, setExecutor] = useState("");
  const [editUntil, setEditUntil] = useState(spec.until ?? "");
  const [editMaxRounds, setEditMaxRounds] = useState(maxRounds);
  const [editCooldownSec, setEditCooldownSec] = useState(cooldownSec);
  const [editCwdMode, setEditCwdMode] = useState<"" | "project_checkout" | "run_dir">(spec.drive?.cwd_mode ?? "");
  const [editReuseSession, setEditReuseSession] = useState(spec.drive?.reuse_session ?? true);
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [nowMs, setNowMs] = useState(() => Date.now());

  const load = useCallback(async () => {
    const r = await api.get<{ instances: Schedule[] }>("/instances");
    setSched(r.instances.find((i) => i.params.goal === item.id) ?? null);
  }, [api, item.id]);
  // The goal ending or reopening turns its schedule off or lets it resume, so the card reloads on a phase or version change.
  useEffect(() => void load().catch(setErr), [load, item.phase, item.version]);

  // Lightweight countdown tick only when next_at is in the future (stops when tab is hidden or countdown finishes).
  const nextAt = st?.next_at;
  useEffect(() => {
    if (!nextAt || Date.parse(nextAt) <= Date.now()) return;
    const id = window.setInterval(() => {
      if (document.visibilityState === "hidden") return;
      setNowMs(Date.now());
    }, 1000);
    return () => window.clearInterval(id);
  }, [nextAt]);

  const roundIds = new Set(linked.filter((k) => k.kind === "goal_round").map((k) => k.id));
  const activeRun = (active ?? []).find((a) => a.run && inFlight(a.run.state) && (roundIds.has(a.run.target) || (a.item?.id && roundIds.has(a.item.id))));
  const openRound = linked.find((k) => k.kind === "goal_round" && (k.phase === "open" || k.phase === "needs_input"));
  const activeDelegations = linked.filter((k) => k.kind === "delegation" && !["done", "dropped"].includes(k.phase) && !k.status_label?.startsWith("blocked: "));

  const edit = () => {
    const p = sched?.params.schedule ? parseCron(sched.params.schedule) : null;
    setDays(p?.days ?? "*");
    setTime(p?.time ?? "09:00");
    setExecutor(sched?.params.executor ?? "");
    setEditUntil(spec.until ?? "");
    setEditMaxRounds(spec.drive?.max_rounds ?? 10);
    setEditCooldownSec(spec.drive?.cooldown_sec ?? 120);
    setEditCwdMode(spec.drive?.cwd_mode ?? "");
    setEditReuseSession(spec.drive?.reuse_session ?? true);
    setEditing(true);
  };
  const run = async (fn: () => Promise<unknown>) => {
    setErr(null);
    setBusy(true);
    try {
      await fn();
      setEditing(false);
      await load();
      reloadRunning();
      if (onChanged) await onChanged();
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  };
  const schedule = () => toCron(days, time, browserZone());
  const save = () => run(async () => {
    if (isDrive) {
      // Omit kernel-maintained fields (state, idle_rounds, wrap_asked) when saving settings; the kernel also enforces this.
      const { state: _st, idle_rounds: _ir, ...editable } = spec as GoalSpec & { wrap_asked?: unknown };
      delete editable.wrap_asked;
      const nextSpec: GoalSpec = {
        ...editable,
        mode: "drive",
        until: editUntil.trim(),
        drive: {
          max_rounds: editMaxRounds,
          cooldown_sec: editCooldownSec,
          reuse_session: editReuseSession,
          ...(editCwdMode ? { cwd_mode: editCwdMode } : {}),
        },
      };
      await api.patch("/items/" + encodeURIComponent(item.id), { spec: nextSpec, reason: "updated drive settings" });
      if (sched) {
        await api.patch("/instances/" + encodeURIComponent(sched.id), { params: withExecutor({ ...sched.params }, executor) });
      } else {
        await api.post("/instances", { pack: "goal", params: withExecutor({ goal: item.id }, executor) });
      }
      return;
    }
    if (sched) {
      await api.patch("/instances/" + encodeURIComponent(sched.id), { params: withExecutor({ ...sched.params, schedule: schedule() }, executor) });
    } else {
      await api.post("/instances", { pack: "goal", params: withExecutor({ goal: item.id, schedule: schedule() }, executor) });
    }
  });
  const ended = ["done", "dropped"].includes(item.phase);
  const nextAtLabel = nextAt ? new Date(nextAt).toLocaleString(locale()) : "";
  const remain = nextAt ? countdown(nextAt, nowMs, t.countdown) : "";

  return (
    <section className="panel stack" aria-label={t.title}>
      {isDrive && (
        <div className="stack" role="status" aria-label={t.driveTag}>
          <div className="actions">
            <span className="badge">{t.driveTag}</span>
            <span className="sub">{t.roundProgress(roundsUsed, maxRounds)}</span>
            {activeRun?.run && (
              <span>{t.drivingNow(roundsUsed + 1, maxRounds, since(activeRun.run.started_at, nowMs))}</span>
            )}
            {!activeRun && (item.phase === "waiting" || item.phase === "open") && activeDelegations.length > 0 && (
              <span>{t.waitingDelegations(activeDelegations.length)}</span>
            )}
            {!activeRun && item.phase === "needs_input" && <span>{t.waitingOwner}</span>}
            {!activeRun && !ended && item.phase === "open" && sched && !sched.enabled && <span>{t.drivePaused}</span>}
            {!activeRun && !ended && item.phase === "open" && sched?.enabled && nextAt && (
              <span>{t.nextWakeCountdown(remain, nextAtLabel)}</span>
            )}
            {!activeRun && !ended && item.phase === "open" && sched?.enabled && !nextAt && activeDelegations.length === 0 && (
              <span className="sub">
                {openRound
                  ? (openRound.phase === "needs_input" ? t.driveRoundNeedsInput : t.driveRoundOpen)
                  : t.driveNoNext}
              </span>
            )}
          </div>
          {!ended && (
            <div className="actions">
              {activeRun?.run?.steerable && <SteerRun run={activeRun.run.id} onSent={() => void onChanged?.()} />}
              {activeRun?.run && inFlight(activeRun.run.state) && (
                <StopRun
                  run={activeRun.run.id}
                  ask={t.stopDriveAsk}
                  onStopped={() => {
                    void load().catch(setErr);
                    void onChanged?.();
                  }}
                />
              )}
              {sched && !activeRun && (
                <button type="button" className="primary" disabled={busy} onClick={() => void run(() => api.post("/instances/" + encodeURIComponent(sched.id) + "/run", {}))}>
                  {t.runNow}
                </button>
              )}
              {sched && (
                <button type="button" disabled={busy} onClick={() => void run(() => api.patch("/instances/" + encodeURIComponent(sched.id), { enabled: !sched.enabled }))}>
                  {sched.enabled ? t.pauseDrive : t.resumeDrive}
                </button>
              )}
            </div>
          )}
        </div>
      )}
      <div className="facts">
        {isDrive && spec.until && <p><span className="sub">{t.untilTarget}</span> {spec.until}</p>}
        {spec.watch && <p><span className="sub">{t.watching}</span> {spec.watch}</p>}
        {!isDrive && spec.until && <p className="sub">{t.until(spec.until)}</p>}
        {spec.standing && <p className="badge plain">{t.standingTag}</p>}
      </div>
      <div>
        <h3>{t.latest}</h3>
        {st?.status ? <LongText source={st.status} lines={8} /> : <p className="sub">{isDrive ? t.noDriveRound : t.noRound}</p>}
        {st?.at && <p className="sub">{t.updated(new Date(st.at).toLocaleString(locale()))}</p>}
        {!!spec.idle_rounds && <p className="sub">{t.idle(spec.idle_rounds)}</p>}
      </div>
      {st?.verification && <div><h3>{t.verification}</h3><LongText source={st.verification} lines={6} /></div>}
      {st?.strategy && <div><h3>{t.strategy}</h3><LongText source={st.strategy} lines={4} /></div>}
      {st?.next_focus && <div><h3>{t.nextFocus}</h3><LongText source={st.next_focus} lines={4} /></div>}
      <div aria-label={t.schedule} role="group">
        <h3>{t.schedule}</h3>
        {sched === undefined ? null : editing ? (
          <form className="stack" onSubmit={(e) => { e.preventDefault(); void save(); }}>
            {isDrive ? (
              <>
                <label>{t.untilField} <textarea rows={2} value={editUntil} required onChange={(e) => setEditUntil(e.target.value)} /></label>
                <div className="actions">
                  <label>{t.maxRounds} <input type="number" min={0} value={editMaxRounds} onChange={(e) => setEditMaxRounds(Math.max(0, Number(e.target.value) || 0))} /></label>
                  <label>{t.cooldownSec} <input type="number" min={15} value={editCooldownSec} onChange={(e) => setEditCooldownSec(Math.max(15, Number(e.target.value) || 15))} /></label>
                </div>
                <label>{t.cwdMode}{" "}
                  <select value={editCwdMode} onChange={(e) => setEditCwdMode(e.target.value as "" | "project_checkout" | "run_dir")}>
                    <option value="">{t.cwdAuto}</option>
                    <option value="project_checkout">{t.cwdCheckout}</option>
                    <option value="run_dir">{t.cwdRunDir}</option>
                  </select>
                </label>
                <label><input type="checkbox" checked={editReuseSession} onChange={(e) => setEditReuseSession(e.target.checked)} /> {t.reuseSession}</label>
                <RoundExecutor value={executor} onChange={setExecutor} />
              </>
            ) : (
              <>
                <Cadence days={days} time={time} onDays={setDays} onTime={setTime} />
                <RoundExecutor value={executor} onChange={setExecutor} />
              </>
            )}
            <div className="actions">
              <button type="submit" className="primary" disabled={busy || (isDrive && !editUntil.trim())}>{t.save}</button>
              <button type="button" onClick={() => setEditing(false)}>{t.cancel}</button>
            </div>
          </form>
        ) : (
          <div className="actions">
            {isDrive ? (
              sched ? (
                <span>
                  {t.drivePacingSummary(maxRounds, cooldownSec, spec.idle_limit ?? 2)}
                  {sched.params.schedule && <> · <When schedule={sched.params.schedule} /></>}
                  {!sched.enabled && <> · {t.paused}</>}
                </span>
              ) : (
                <span className="sub">{t.noDriveSetup}</span>
              )
            ) : sched ? (
              <span><When schedule={sched.params.schedule} />{!sched.enabled && <> · {t.paused}</>}</span>
            ) : (
              <span className="sub">{t.noSchedule}</span>
            )}
            {!ended && <button type="button" onClick={edit}>{isDrive ? (sched ? t.changeDrive : t.setUpDrive) : (sched ? t.change : t.setUp)}</button>}
            {!isDrive && sched && !ended && (
              <button type="button" disabled={busy} onClick={() => void run(() => api.patch("/instances/" + encodeURIComponent(sched.id), { enabled: !sched.enabled }))}>
                {sched.enabled ? t.pause : t.resume}
              </button>
            )}
          </div>
        )}
        <p className="sub">{isDrive ? t.driveRounds : t.rounds}</p>
      </div>
      {err != null && <ErrorNote error={err} />}
    </section>
  );
}
