import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from "react";
import type { ApiClient } from "./api";

// 正在跑（界面设计 §9.11）：外壳取一次 GET /v1/runs/active，侧栏「正在跑」的数字、正在跑页与事项右栏读同一份。
// 随事件刷新：长轮询 GET /v1/events?cursor=&wait=（附录 B.4），有与运行有关的新事件才重取一次；不按固定间隔轮询。

/** 一次运行：为哪件事跑、哪个执行者、这次生效的模型与思考档及其出处（运行快照，附录 B.2）。 */
export interface RunSnapshot {
  id: string;
  category: string;
  state: string;
  target: string;
  runner?: string;
  launch?: string;
  agent_id?: string;
  agent_name?: string;
  executor?: string;
  permission_cap?: string;
  configured_model?: string;
  configured_thinking?: string;
  model_from?: string;
  thinking_from?: string;
  /** 还没结束、且声明有递话命令：可以追加要求（§13.6）。 */
  steerable?: boolean;
  started_at?: string;
  finished_at?: string;
  exit_code?: number;
  timeout?: number;
  chain_depth?: number;
  fault?: { code: string; params?: Record<string, string> };
}
export interface ItemRef { id: string; title?: string; gone?: boolean }
/** 谁发起的：owner 本人、session 某个 Agent 的会话、mention 讨论里 @、run 另一次运行、schedule 定时安排、rule 规则、source 来源处理、resume 续接。 */
export interface Origin { kind: string; ref?: string; agent?: string }
export interface Active {
  run?: RunSnapshot;
  dispatch?: string;
  item?: ItemRef;
  executor?: string;
  label?: string;
  host?: string;
  origin?: Origin;
  state: string;
  since?: string;
  /** 递给这次运行的话，按先后；state 为 queued、sending、delivered、failed。 */
  steers?: SteerRecord[];
}

export interface SteerRecord { at: string; who: { kind: string; name?: string }; text?: string; item: string; comment: string; state: string; fault?: string }

interface Live { active: Active[] | null; reload: () => void }
const Ctx = createContext<Live>({ active: null, reload: () => undefined });

const WAIT = 25; // 秒：长轮询挂起的上限（服务端最多 60）

/** Fired on window with the types of each page of new ledger events (detail: string[]); the attention summary
 *  listens to refresh only when something it shows may have changed. */
export const LEDGER_EVENT = "apa:ledger";

// Only these events can change what is running: source polling and dispositions (most events) do not.
const RUN_EVENTS = ["run.", "background.", "resume.", "delegation.", "agent.", "wake."];
export const runRelated = (types: string[]) => types.some((t) => RUN_EVENTS.some((p) => t.startsWith(p)));
const RETRY = 5000; // 出错后再试的间隔

export function RunningProvider({ api, children }: { api: ApiClient; children: ReactNode }) {
  const [active, setActive] = useState<Active[] | null>(null);
  const reload = useCallback(() => {
    api.get<{ runs: Active[] }>("/runs/active").then((r) => setActive(r.runs ?? []), () => setActive((a) => a ?? []));
  }, [api]);
  useEffect(() => {
    let live = true;
    reload();
    const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
    (async () => {
      // 从账本此刻的末尾开始等：只关心之后的变化。
      let cursor = 0;
      try {
        // 最新一条操作记录的序号作起点（不含运行起止，最多早几条：多重取一次无妨）。
        const head = await api.get<{ entries: { seq: number }[] }>("/audit/activity?limit=1");
        cursor = head.entries[0]?.seq ?? 0;
      } catch {
        return; // 读不到事件（权限或旧服务端）：只显示进页时的一份
      }
      while (live) {
        const started = Date.now();
        try {
          const page = await api.get<{ events: { type?: string }[]; next: number }>(`/events?cursor=${cursor}&wait=${WAIT}`);
          if (!live) return;
          if (page.events?.length) {
            const types = page.events.map((e) => e.type ?? "");
            if (runRelated(types)) reload();
            window.dispatchEvent(new CustomEvent(LEDGER_EVENT, { detail: types }));
          }
          cursor = page.next ?? cursor;
          if (Date.now() - started < 1000) await sleep(1000); // 服务端立即返回时不空转
        } catch {
          await sleep(RETRY);
        }
      }
    })();
    return () => {
      live = false;
    };
  }, [api, reload]);
  return <Ctx.Provider value={{ active, reload }}>{children}</Ctx.Provider>;
}

/** 此刻正在跑的（还没取到时为 null）与手动重取（停止之后）。 */
export const useRunning = () => useContext(Ctx);

/** 运行还没结束（排队或在跑）。 */
export const inFlight = (state?: string) => state === "queued" || state === "running";

/** 已经跑了多久：「3m」「1h 5m」；没有开始时间为空。 */
export function since(at: string | undefined, now: number): string {
  if (!at) return "";
  const m = Math.max(0, Math.floor((now - Date.parse(at)) / 60000));
  const h = Math.floor(m / 60);
  return h ? `${h}h ${m % 60}m` : `${m}m`;
}

/** 两个时刻之间多久（秒级）。 */
export function took(a?: string, b?: string): string {
  if (!a || !b) return "";
  const s = Math.max(0, Math.round((Date.parse(b) - Date.parse(a)) / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  return m < 60 ? `${m}m${s % 60 ? ` ${s % 60}s` : ""}` : `${Math.floor(m / 60)}h ${m % 60}m`;
}
