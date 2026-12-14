import { useEffect, useRef, useState } from "react";
import { useSession } from "./session";

export interface RunLiveness {
  state: "fresh" | "stale" | "pending" | "unsupported" | "unreachable";
  last_activity_at?: string;
  last_action?: string;
  probed_at?: string;
  silent?: boolean;
}

export interface LivenessReport {
  silent_after_sec: number;
  runs: Record<string, RunLiveness>;
}

const LIVENESS_POLL_MS = 60_000;
const MAX_LIVENESS_IDS = 50;
const DEFAULT_SILENT_AFTER_SEC = 15 * 60;

/**
 * Polls GET /v1/runs/liveness for the given running APA run IDs every 60s while the tab is visible,
 * guarded against overlapping requests. IDs returning unsupported are remembered and skipped on future ticks;
 * request failures degrade silently so liveness never breaks the page.
 */
export function useRunLiveness(runIds: string[]): { runs: Record<string, RunLiveness>; silentAfterSec: number } {
  const { api } = useSession();
  const [map, setMap] = useState<Record<string, RunLiveness>>({});
  const [silentAfterSec, setSilentAfterSec] = useState(DEFAULT_SILENT_AFTER_SEC);
  const unsupportedRef = useRef<Set<string>>(new Set());
  const inFlightRef = useRef(false);

  const unique: string[] = [];
  const seen = new Set<string>();
  for (const id of runIds) {
    if (id && !seen.has(id)) {
      seen.add(id);
      unique.push(id);
    }
  }
  const key = unique.join(",");

  useEffect(() => {
    const ids = key ? key.split(",") : [];
    const currentSet = new Set(ids);
    setMap((prev) => {
      let changed = false;
      const next: Record<string, RunLiveness> = {};
      for (const [k, v] of Object.entries(prev)) {
        if (currentSet.has(k)) next[k] = v;
        else changed = true;
      }
      return changed ? next : prev;
    });
    if (ids.length === 0) return;

    let cancelled = false;
    const poll = async () => {
      if (cancelled || inFlightRef.current || document.visibilityState === "hidden") return;
      const ask = ids.filter((id) => !unsupportedRef.current.has(id)).slice(0, MAX_LIVENESS_IDS);
      if (ask.length === 0) return;
      inFlightRef.current = true;
      try {
        const res = await api.get<LivenessReport>("/runs/liveness?ids=" + ask.map(encodeURIComponent).join(","));
        if (cancelled || !res?.runs) return;
        if (typeof res.silent_after_sec === "number" && res.silent_after_sec > 0) {
          setSilentAfterSec(res.silent_after_sec);
        }
        for (const [id, v] of Object.entries(res.runs)) {
          if (v.state === "unsupported") unsupportedRef.current.add(id);
        }
        setMap((prev) => ({ ...prev, ...res.runs }));
      } catch {
        // Liveness is best-effort; never turn the page into an error state.
      } finally {
        inFlightRef.current = false;
      }
    };

    void poll();
    const timer = setInterval(() => void poll(), LIVENESS_POLL_MS);
    const onVisibility = () => {
      if (document.visibilityState === "visible") void poll();
    };
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      cancelled = true;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [api, key]);

  return { runs: map, silentAfterSec };
}
