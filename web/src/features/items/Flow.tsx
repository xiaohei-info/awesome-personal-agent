import { useCallback, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { ErrorNote } from "../../app/errors";
import { locale, useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { ConfirmInline, Disclosure, LongText, StatusTag, statusOf } from "../../app/ui";
import { Val } from "../../app/values";
import type { Item } from "./ItemsPage";
import { strings } from "./strings";

// 流程（设计 §7.3「流程推进器」，界面设计 §9.4）：事项带 spec.flow 时显示流程视图；数据取 GET /flows/{id}
// （摘要、回合摘要、许可、等待与预算），回合结果正文经事项页读。页面不另设开流程的表单（apa flow start、来源规则、协调者）。
// 刷新沿用现有轮询写法：防重入，后台标签页停轮询。

/** 事项带 spec.flow 即为流程。 */
export function isFlow(it: Item): boolean {
  const f = (it.spec as { flow?: { driver?: string } } | undefined)?.flow;
  return !!f?.driver;
}

interface Wait { kind: string; until?: string; ref?: string }
interface Step { id: string; role?: string; gate?: string; wait?: string; expand?: { unit: string }; subflow?: string }
interface FlowSpec {
  driver: string;
  coordinator?: string;
  playbook?: string;
  graph?: { steps: Step[] };
  until?: string;
  cadence?: string;
  budget: { max_turns: number; max_again: number; max_idle: number; deadline?: string };
  state: { gen: number; turns: number; idle: number; again?: Record<string, number>; granted_turns?: number; step: string; wait?: Wait };
}
interface TurnView {
  id: string; no: number; gen: number; step?: string; executor?: string; phase: string; conclusion?: string; summary?: string;
  supplement?: boolean; created_at: string; older?: boolean; history?: boolean;
}
interface Permit { id: string; effect: string; subject: string; state: string; via: string }
interface UnitView { id: string; title: string; deps?: string[]; item?: string; state: string; phase?: string }
interface FlowView {
  id: string; phase: string; flow: FlowSpec; subjects: string[]; next_period?: string; turns: TurnView[]; permits: Permit[]; guaranteed: boolean;
  units?: UnitView[];
}

/** 环节的种类：回合（角色）、判定、等待、展开、子流程。 */
function stepKind(s: Step): string {
  if (s.role) return "turn";
  if (s.gate) return "gate";
  if (s.wait) return "wait";
  if (s.expand) return "expand";
  return "subflow";
}

const POLL_MS = 15000;

/** 流程视图：头部（驱动方式、世代、预算、等待、节奏）、剧本的环节、单元、回合列表、许可与控制。 */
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
        {f.playbook && <span>{t.playbookTag(f.playbook)}</span>}
        {st.gen > 1 && <span className="sub">{t.gen(st.gen)}</span>}
        <span className="sub">{t.budget(`${st.turns}/${f.budget.max_turns + (st.granted_turns ?? 0)}`, `${st.again?.[st.step] ?? 0}/${f.budget.max_again}`,
          `${st.idle}/${f.budget.max_idle === 0 ? t.noLimit : f.budget.max_idle}`)}</span>
        <Link className="btn" to={"/flows/" + encodeURIComponent(view.id)}>{t.openDetail}</Link>
      </div>
      <div className="facts">
        {f.until && <p><span className="sub">{t.until}</span> {f.until}</p>}
        {f.budget.deadline && <p className="sub">{t.deadline(when(f.budget.deadline))}</p>}
        {f.cadence && <p className="sub">{t.cadenceLine(f.cadence, when(view.next_period))}</p>}
        {st.wait && <p className="sub">{t.wait(t.waitKind[st.wait.kind] ?? st.wait.kind, when(st.wait.until))}</p>}
        {view.subjects.length > 0 && <p className="sub">{t.subjects}{view.subjects.join(", ")}</p>}
        {!ended && !view.guaranteed && <p className="sub">{t.noGuarantee}</p>}
      </div>
      {f.graph && (
        <div>
          <h3>{t.steps}</h3>
          <ol className="actions" aria-label={t.steps}>
            {f.graph.steps.map((s) => (
              <li key={s.id} aria-current={s.id === st.step && !ended ? "step" : undefined} className={s.id === st.step && !ended ? "badge" : "badge plain"}>
                {s.id} <span className="sub">{t.stepKind[stepKind(s)] ?? stepKind(s)}{s.role ? ` · ${s.role}` : ""}</span>
              </li>
            ))}
          </ol>
        </div>
      )}
      {(view.units?.length ?? 0) > 0 && (
        <div>
          <h3>{t.units}</h3>
          <ul className="stack" aria-label={t.units}>
            {view.units!.map((u) => (
              <li key={u.id} className="actions">
                {u.item ? <Link to={"/items/" + encodeURIComponent(u.item)}>{u.id}</Link> : <span>{u.id}</span>}
                <span>{u.title}</span>
                <span className="badge plain">{t.unitState[u.state] ?? u.state}</span>
                {u.phase && u.state === "running" && <StatusTag status={statusOf(u.phase)} />}
                {(u.deps?.length ?? 0) > 0 && <span className="sub">{t.deps(u.deps!.join(", "))}</span>}
              </li>
            ))}
          </ul>
        </div>
      )}
      <div>
        <h3>{t.turns}</h3>
        {view.turns.length === 0 ? (
          <p className="sub">{t.noTurns}</p>
        ) : (
          <ol className="stack" aria-label={t.turns}>
            {view.turns.map((tv) => (
              <li key={tv.id} className={tv.older || tv.history ? "sub" : undefined}>
                <div className="actions">
                  <Link to={"/items/" + encodeURIComponent(tv.id)}>{tv.history ? t.history : t.turnNo(tv.no)}</Link>
                  {tv.step && f.driver === "playbook" && <span className="sub">{tv.step}</span>}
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
                <span><Val k="askClass" id={p.effect} /></span>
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
