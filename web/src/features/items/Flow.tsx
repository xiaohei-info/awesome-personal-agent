import { useCallback, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../app/errors";
import { locale, useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { ConfirmInline, Disclosure, LongText } from "../../app/ui";
import { ExecutorPick } from "../executors/ExecutorPick";
import type { Item } from "./ItemsPage";
import { strings } from "./strings";

// 流程（设计 §7.3「流程推进器」，界面设计 §9.4）：事项带 spec.flow 时显示流程视图；数据取 GET /flows/{id}
// （摘要、回合摘要、许可、等待与预算），回合结果正文经事项页读。开流程是 POST /flows（协调者、达成标准、可选节奏）。
// 刷新沿用现有轮询写法：防重入，后台标签页停轮询。

/** 不能开流程的类型：委派跟随父事项、简报由包写、回合属于它的流程、历史回合只读。 */
const NOT_STARTABLE = new Set(["delegation", "brief", "flow_turn", "goal_round"]);

/** 事项带 spec.flow 即为流程。 */
export function isFlow(it: Item): boolean {
  const f = (it.spec as { flow?: { driver?: string } } | undefined)?.flow;
  return !!f?.driver;
}

export function startable(it: Item): boolean {
  return !isFlow(it) && !NOT_STARTABLE.has(it.kind) && !["proposed", "done", "dropped"].includes(it.phase);
}

interface Wait { kind: string; until?: string }
interface FlowSpec {
  driver: string;
  coordinator?: string;
  until?: string;
  cadence?: string;
  budget: { max_turns: number; max_again: number; max_idle: number };
  state: { gen: number; turns: number; idle: number; again?: Record<string, number>; granted_turns?: number; step: string; wait?: Wait };
}
interface TurnView {
  id: string; no: number; gen: number; executor?: string; phase: string; conclusion?: string; summary?: string;
  supplement?: boolean; created_at: string; older?: boolean; history?: boolean;
}
interface Permit { id: string; effect: string; subject: string; state: string; via: string }
interface FlowView {
  id: string; phase: string; flow: FlowSpec; subjects: string[]; next_period?: string; turns: TurnView[]; permits: Permit[]; guaranteed: boolean;
}

const POLL_MS = 15000;

/** 流程视图：头部（驱动方式、世代、预算、等待、节奏）、回合列表、许可与控制。 */
export function FlowCard({ item, onChanged }: { item: Item; onChanged?: () => Promise<void> }) {
  const t = useT(strings).flow;
  const { api } = useSession();
  const [view, setView] = useState<FlowView | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [stopping, setStopping] = useState(false);
  const loading = useRef(false);

  const load = useCallback(async () => {
    if (loading.current) return; // 防重入
    loading.current = true;
    try {
      setView(await api.get<FlowView>("/flows/" + encodeURIComponent(item.id)));
    } finally {
      loading.current = false;
    }
  }, [api, item.id]);
  useEffect(() => void load().catch(setErr), [load, item.version]);
  useEffect(() => {
    const id = window.setInterval(() => {
      if (document.visibilityState === "hidden") return; // 后台标签页停轮询
      void load().catch(setErr);
    }, POLL_MS);
    return () => window.clearInterval(id);
  }, [load]);

  const act = async (path: string, body: object = {}) => {
    setErr(null);
    setBusy(true);
    try {
      await api.post(path, body);
      await load();
      if (onChanged) await onChanged();
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  };
  if (!view) return err != null ? <ErrorNote error={err} /> : null;
  const f = view.flow;
  const st = f.state;
  const ended = ["done", "dropped"].includes(view.phase);
  const paused = st.wait?.kind === "hold";
  const when = (iso?: string) => (iso ? new Date(iso).toLocaleString(locale()) : "");
  const base = "/flows/" + encodeURIComponent(view.id);
  return (
    <section className="panel stack" aria-label={t.title}>
      <div className="actions" role="status">
        <span className="badge">{t.title}</span>
        {f.coordinator && <span>{t.coordinatorTag(f.coordinator)}</span>}
        <span className="sub">{t.gen(st.gen)}</span>
        <span className="sub">{t.budget(`${st.turns}/${f.budget.max_turns + (st.granted_turns ?? 0)}`, `${st.again?.[st.step] ?? 0}/${f.budget.max_again}`,
          `${st.idle}/${f.budget.max_idle === 0 ? t.noLimit : f.budget.max_idle}`)}</span>
      </div>
      <div className="facts">
        {f.until && <p><span className="sub">{t.until}</span> {f.until}</p>}
        {f.cadence && <p className="sub">{t.cadenceLine(f.cadence, when(view.next_period))}</p>}
        {st.wait && <p className="sub">{t.wait(t.waitKind[st.wait.kind] ?? st.wait.kind, when(st.wait.until))}</p>}
        {view.subjects.length > 0 && <p className="sub">{t.subjects}{view.subjects.join(", ")}</p>}
        {!ended && !view.guaranteed && <p className="sub">{t.noGuarantee}</p>}
      </div>
      <div>
        <h3>{t.turns}</h3>
        {view.turns.length === 0 ? (
          <p className="sub">{t.noTurns}</p>
        ) : (
          <ol className="stack" aria-label={t.turns}>
            {view.turns.map((tv) => (
              <li key={tv.id} className={tv.older || tv.history ? "sub" : undefined}>
                <div className="actions">
                  <a href={"/items/" + encodeURIComponent(tv.id)}>{tv.history ? t.history : t.turnNo(tv.no)}</a>
                  {tv.supplement && <span className="badge plain">{t.supplement}</span>}
                  {tv.executor && <span className="sub">{tv.executor}</span>}
                  {tv.conclusion && <span className="badge plain">{t.conclusion[tv.conclusion] ?? tv.conclusion}</span>}
                  {tv.older && <span className="sub">{t.older}</span>}
                  <span className="sub">{when(tv.created_at)}</span>
                </div>
                {tv.summary && <LongText source={tv.summary} lines={3} />}
              </li>
            ))}
          </ol>
        )}
      </div>
      {view.permits.length > 0 && (
        <Disclosure summary={t.permits}>
          <ul className="stack">
            {view.permits.map((p) => (
              <li key={p.id} className="actions">
                <span>{p.effect}</span>
                <span className="sub">{p.subject}</span>
                <span className="badge plain">{t.permitState[p.state] ?? p.state}</span>
                {(p.state === "granted" || p.state === "asked") && (
                  <button type="button" disabled={busy} onClick={() => void act("/permits/" + encodeURIComponent(p.id) + "/revoke")}>{t.revoke}</button>
                )}
              </li>
            ))}
          </ul>
        </Disclosure>
      )}
      {!ended && (
        <div className="actions">
          {paused ? (
            <button type="button" className="primary" disabled={busy} onClick={() => void act(base + "/resume")}>{t.resume}</button>
          ) : (
            <button type="button" disabled={busy} onClick={() => void act(base + "/pause")}>{t.pause}</button>
          )}
          <button type="button" disabled={busy} onClick={() => void act(base + "/budget", { add_turns: 5 })}>{t.addTurns}</button>
          {stopping ? (
            <ConfirmInline consequence={t.stopAsk} action={t.stop} danger onCancel={() => setStopping(false)}
              onConfirm={() => { setStopping(false); void act(base + "/stop"); }} />
          ) : (
            <button type="button" className="danger" disabled={busy} onClick={() => setStopping(true)}>{t.stop}</button>
          )}
        </div>
      )}
      {err != null && <ErrorNote error={err} />}
    </section>
  );
}

/** 开流程：协调者（留空用主执行者）、达成标准与可选节奏；提交 POST /flows。 */
export function StartFlow({ item, onDone }: { item: Item; onDone: () => Promise<void> }) {
  const t = useT(strings).flow;
  const { api } = useSession();
  const [open, setOpen] = useState(false);
  const [coordinator, setCoordinator] = useState("");
  const [until, setUntil] = useState("");
  const [cadence, setCadence] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  if (!open) {
    return (
      <div className="actions">
        <button type="button" onClick={() => setOpen(true)}>{t.start}</button>
        <span className="sub">{t.startHint}</span>
      </div>
    );
  }
  const submit = async () => {
    setErr(null);
    setBusy(true);
    try {
      const body: Record<string, unknown> = { item: item.id, until: until.trim(), reason: t.reason };
      if (coordinator) body.coordinator = coordinator;
      if (cadence.trim()) body.cadence = cadence.trim();
      await api.post("/flows", body);
      setOpen(false);
      await onDone();
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="panel stack" aria-label={t.start} onSubmit={(e) => { e.preventDefault(); void submit(); }}>
      <label>{t.untilField} <textarea rows={2} value={until} required placeholder={t.untilHint} onChange={(e) => setUntil(e.target.value)} /></label>
      <ExecutorPick runner="main_session" value={coordinator} onChange={setCoordinator} label={t.coordinator} collapsed />
      <small className="sub">{t.coordinatorHint}</small>
      <label>{t.cadence} <input value={cadence} placeholder={t.cadenceHint} onChange={(e) => setCadence(e.target.value)} /></label>
      <div className="actions">
        <button type="submit" className="primary" disabled={busy || !until.trim()}>{t.submit}</button>
        <button type="button" onClick={() => setOpen(false)}>{t.cancel}</button>
      </div>
      {err != null && <ErrorNote error={err} />}
    </form>
  );
}
