import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { ApiClient } from "./api";
import { COUNTS_EVENT } from "./page";
import { LEDGER_EVENT } from "./running";
import type { FlowSummary } from "../features/flows/types";

// Shared active-flow summaries for the sidebar badge and the Flows overview page.
// Refreshes reactively from the single GET /v1/events long-poll (LEDGER_EVENT) and explicit writes (COUNTS_EVENT),
// without starting a separate polling timer.
export const FLOW_EVENTS = ["flow.", "run.", "decision.", "permit.", "item."];
export const flowRelated = (types: string[]) => types.some((t) => FLOW_EVENTS.some((p) => t.startsWith(p)));

interface FlowsCtx {
  flows: FlowSummary[] | null;
  topLevelCount: number;
  reload: () => Promise<void>;
}

const Ctx = createContext<FlowsCtx>({
  flows: null,
  topLevelCount: 0,
  reload: async () => undefined,
});

export function FlowsProvider({ api, children }: { api: ApiClient; children: ReactNode }) {
  const [flows, setFlows] = useState<FlowSummary[] | null>(null);
  const inFlight = useRef(false);
  const dirty = useRef(false);
  const mounted = useRef(true);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  const reload = useCallback(async () => {
    if (inFlight.current) {
      dirty.current = true;
      return;
    }
    inFlight.current = true;
    try {
      do {
        dirty.current = false;
        try {
          const res = await api.get<{ flows?: FlowSummary[] }>("/flows");
          if (mounted.current) setFlows(Array.isArray(res?.flows) ? res.flows : []);
        } catch {
          if (mounted.current) setFlows((prev) => prev ?? []);
        }
      } while (dirty.current && mounted.current);
    } finally {
      inFlight.current = false;
    }
  }, [api]);

  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined;
    void reload();
    const onLedger = (e: Event) => {
      const types = ((e as CustomEvent<string[]>).detail ?? []) as string[];
      if (!flowRelated(types)) return;
      clearTimeout(timer);
      timer = setTimeout(() => void reload(), 300);
    };
    const onCounts = () => void reload();
    const onVisible = () => {
      if (document.visibilityState === "visible") void reload();
    };
    window.addEventListener(LEDGER_EVENT, onLedger);
    window.addEventListener(COUNTS_EVENT, onCounts);
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      clearTimeout(timer);
      window.removeEventListener(LEDGER_EVENT, onLedger);
      window.removeEventListener(COUNTS_EVENT, onCounts);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [reload]);

  const topLevelCount = useMemo(() => (flows ?? []).filter((f) => !f.parent_flow).length, [flows]);
  return <Ctx.Provider value={{ flows, topLevelCount, reload }}>{children}</Ctx.Provider>;
}

export const useFlows = () => useContext(Ctx);
