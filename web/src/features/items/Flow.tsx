import { useCallback, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { ErrorNote } from "../../app/errors";
import { flowRelated } from "../../app/flows";
import { locale, useT } from "../../app/i18n";
import { LEDGER_EVENT } from "../../app/running";
import { useSession } from "../../app/session";
import type { Item } from "./ItemsPage";
import { strings } from "./strings";

// Compact flow summary on the item detail page (§9.4). Full steps, timeline, inline unit progress,
// external approvals and controls live in the dedicated flow detail page (/flows/{id}).

/** 事项带 spec.flow 即为流程。 */
export function isFlow(it: Item): boolean {
  const f = (it.spec as { flow?: { driver?: string } } | undefined)?.flow;
  return !!f?.driver;
}

interface Wait { kind: string; until?: string; ref?: string }
interface Step { id: string }
interface FlowSpec {
  driver: string;
  coordinator?: string;
  playbook?: string;
  graph?: { steps: Step[] };
  until?: string;
  cadence?: string;
  budget: { max_turns: number; max_again: number; max_idle: number; deadline?: string };
  state: { turns: number; again?: Record<string, number>; granted_turns?: number; step: string; wait?: Wait };
}
interface Permit { id: string; state: string }
interface UnitView { id: string; state: string; phase?: string }
interface FlowView {
  id: string;
  phase: string;
  flow: FlowSpec;
  subjects: string[];
  next_period?: string;
  permits: Permit[];
  guaranteed: boolean;
  units?: UnitView[];
}

export function FlowCard({ item }: { item: Item }) {
  const t = useT(strings).flow;
  const { api } = useSession();
  const [view, setView] = useState<FlowView | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const loading = useRef(false);
  const dirty = useRef(false);
  const mounted = useRef(true);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    if (loading.current) {
      dirty.current = true;
      return;
    }
    loading.current = true;
    try {
      do {
        dirty.current = false;
        try {
          const next = await api.get<FlowView>("/flows/" + encodeURIComponent(item.id));
          if (mounted.current) {
            setView(next);
            setErr(null);
          }
        } catch (e) {
          if (mounted.current) setErr(e);
        }
      } while (dirty.current && mounted.current);
    } finally {
      loading.current = false;
    }
  }, [api, item.id]);

  useEffect(() => {
    void load();
  }, [load, item.version]);

  // Refresh reactively from the shell's single GET /v1/events long-poll (no separate polling timer).
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const onLedger = (e: Event) => {
      const types = ((e as CustomEvent<string[]>).detail ?? []) as string[];
      if (!flowRelated(types)) return;
      clearTimeout(timer);
      timer = setTimeout(() => void load(), 300);
    };
    const onVisible = () => {
      if (document.visibilityState === "visible") void load();
    };
    window.addEventListener(LEDGER_EVENT, onLedger);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      clearTimeout(timer);
      window.removeEventListener(LEDGER_EVENT, onLedger);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [load]);

  if (!view) return err != null ? <ErrorNote error={err} /> : null;
  const f = view.flow;
  const st = f.state;
  const ended = ["done", "dropped"].includes(view.phase);
  const when = (iso?: string) => (iso ? new Date(iso).toLocaleString(locale()) : "");
  const stepIdx = f.graph?.steps ? f.graph.steps.findIndex((s) => s.id === st.step) : -1;
  const stepTotal = f.graph?.steps?.length ?? 0;
  const units = view.units ?? [];
  const unitsDone = units.filter((u) => u.state === "done").length;
  const unitsNeeds = units.filter((u) => u.state === "running" && (u.phase === "needs_input" || u.phase === "review")).length;
  const unitsRunning = units.filter((u) => u.state === "running").length - unitsNeeds;
  const rework = st.again?.[st.step] ?? Object.values(st.again ?? {}).reduce((m, n) => (n > m ? n : m), 0);

  return (
    <section className="panel stack" aria-label={t.title}>
      <div className="actions" role="status">
        <span className="badge">{t.title}</span>
        {f.coordinator && <span>{t.coordinatorTag(f.coordinator)}</span>}
        {f.playbook && <span>{t.playbookTag(f.playbook)}</span>}
        {f.driver === "playbook" && st.step && (
          <span className="badge plain">
            {stepIdx >= 0 && stepTotal > 0 ? `${st.step} · ${stepIdx + 1}/${stepTotal}` : st.step}
          </span>
        )}
        <span className="sub">
          {t.budget(`${st.turns}/${f.budget.max_turns + (st.granted_turns ?? 0)}`, `${rework}/${f.budget.max_again}`)}
        </span>
        <Link className="btn primary" to={"/flows/" + encodeURIComponent(view.id)}>
          {t.openDetail}
        </Link>
      </div>
      <div className="facts">
        {f.until && <p><span className="sub">{t.until}</span> {f.until}</p>}
        {units.length > 0 && (
          <p className="sub">
            {t.unitsSummary(unitsDone, units.length, unitsRunning, unitsNeeds)}
          </p>
        )}
        {st.wait && <p className="sub">{t.wait(t.waitKind[st.wait.kind] ?? st.wait.kind, when(st.wait.until))}</p>}
        {f.budget.deadline && <p className="sub">{t.deadline(when(f.budget.deadline))}</p>}
        {f.cadence && <p className="sub">{t.cadenceLine(f.cadence, when(view.next_period))}</p>}
        {view.subjects.length > 0 && <p className="sub">{t.subjects}{view.subjects.join(", ")}</p>}
        {view.permits.length > 0 && <p className="sub">{t.permitsSummary(view.permits.length)}</p>}
        {!ended && !view.guaranteed && <p className="sub">{t.noGuarantee}</p>}
      </div>
      {err != null && <ErrorNote error={err} />}
    </section>
  );
}
