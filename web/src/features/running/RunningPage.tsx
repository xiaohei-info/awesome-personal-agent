import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { Disclosure, EmptyState, LongText, MarkdownInline, Skeleton } from "../../app/ui";
import { PageHead } from "../../app/page";
import { useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { useRunning, since, type Active, type SteerRecord } from "../../app/running";
import { ExecutorLink, ModelLine, SteerRun, StopRun } from "../executors/RunBits";
import { near } from "../trace/Trace";
import { useOriginText } from "../runs/RunsPage";
import { strings } from "./strings";

export interface RunLiveness {
  state: "fresh" | "stale" | "pending" | "unsupported" | "unreachable";
  last_activity_at?: string;
  last_action?: string;
  probed_at?: string;
  silent?: boolean;
}

interface LivenessReport {
  silent_after_sec: number;
  runs: Record<string, RunLiveness>;
}

const LIVENESS_POLL_MS = 60_000;
const MAX_LIVENESS_IDS = 50;

// Polls GET /v1/runs/liveness for running APA runs every 60s while visible, guarded against overlap.
// Ids returning unsupported are remembered and not queried again; request failures degrade silently.
function useRunLiveness(active: Active[] | null): Record<string, RunLiveness> {
  const { api } = useSession();
  const [map, setMap] = useState<Record<string, RunLiveness>>({});
  const unsupportedRef = useRef<Set<string>>(new Set());
  const inFlightRef = useRef(false);

  const runningIds = (active ?? [])
    .filter((a) => a.state === "running" && a.run?.id)
    .map((a) => a.run!.id);
  const key = runningIds.join(",");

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
        for (const [id, v] of Object.entries(res.runs)) {
          if (v.state === "unsupported") unsupportedRef.current.add(id);
        }
        setMap((prev) => ({ ...prev, ...res.runs }));
      } catch {
        // Liveness is best-effort; never turn Running into an error page.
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

  return map;
}

// 正在跑（界面设计 §9.15）：GET /v1/runs/active 的现状，外壳随事件重取（app/running.tsx）。每行：哪个执行者、在做哪件事（点进讨论）、
// 谁发起、跑了多久、在哪台机器、这次的模型与思考档；有活性声明的执行者另按需取最近活动与动作摘要，静默超阈值时以朱砂色提醒；
// 点「看这次运行」进运行轨迹；APA 拉起的可以停止（行内确认，权限由服务端判），声明有递话命令的可以追加要求；递过的话折在行下，只露条数与最新一条的首行。
export function RunningPage() {
  const t = useT(strings);
  const { active } = useRunning();
  const liveness = useRunLiveness(active);
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const i = setInterval(() => setNow(Date.now()), 30000); // 只刷新"已跑多久"这几个字，不重取数据
    return () => clearInterval(i);
  }, []);
  return (
    <main>
      <PageHead lede={t.lede}>{t.title}</PageHead>
      {active === null ? (
        <Skeleton label={t.loading} />
      ) : active.length === 0 ? (
        <EmptyState title={t.empty} note={t.emptyNote} />
      ) : (
        <ul aria-label={t.list} className="rows running">
          {active.map((a) => <Row key={a.run?.id ?? a.dispatch} a={a} now={now} live={a.run?.id ? liveness[a.run.id] : undefined} />)}
        </ul>
      )}
    </main>
  );
}

// 一条运行一张紧凑卡（docs/web-ui.md §6.6）：第一行执行者 · 事项，第二行元信息一行放齐（截断不换行），
// 递话只显示条数与最新一条的首行，展开才列全部，每条正文仍按长内容收起。
function Row({ a, now, live }: { a: Active; now: number; live?: RunLiveness }) {
  const t = useT(strings);
  const origin = useOriginText();
  const r = a.run;
  const activityParts: string[] = [];
  if (live?.state === "unreachable") {
    activityParts.push(t.livenessUnavailable);
  } else if (live && (live.state === "fresh" || live.state === "stale")) {
    if (live.last_activity_at) activityParts.push(t.lastActivity(since(live.last_activity_at, now)));
    if (live.last_action) activityParts.push(live.last_action);
    if (live.state === "stale") activityParts.push(t.livenessUnavailable);
  }
  const activityText = activityParts.join(" · ");
  const silent = Boolean(live?.silent);

  return (
    <li className="act-row running-row" data-state={a.state} data-silent={silent ? "true" : undefined}>
      <div>
        {silent && (
          <span className="line-1 run-silent" role="status">
            {t.silentBanner(since(live?.last_activity_at, now))}
          </span>
        )}
        <span className="line-1">
          <b><ExecutorLink id={a.executor} name={a.label || r?.agent_name} /></b>
          {" · "}
          {a.item ? <Link to={"/items/" + encodeURIComponent(a.item.id) + "#discussion"}>{a.item.title || a.item.id}</Link> : t.noItem}
        </span>
        <span className="sub line-1 run-meta">
          {[a.state === "queued" ? t.queued : `${t.ran} ${since(a.since, now)}`, `${t.by} ${origin(a.origin)}`, `${t.host} ${a.host || t.thisHost}`].join(" · ")}
          {" · "}
          {r ? <ModelLine run={r} /> : <span className="sub">{t.outside}</span>}
        </span>
        {activityText && (
          <span className="sub line-1 run-activity" title={activityText}>{activityText}</span>
        )}
        {a.steers?.length ? <Steers list={a.steers} /> : null}
      </div>
      <span className="actions">
        {r && <Link className="btn" to={"/runs/" + encodeURIComponent(r.id)}>{t.trail}</Link>}
        {r?.steerable && <SteerRun run={r.id} />}
        {r && <StopRun run={r.id} />}
      </span>
    </li>
  );
}

function Steers({ list }: { list: SteerRecord[] }) {
  const t = useT(strings);
  const last = list[list.length - 1];
  const state = (s: SteerRecord) => t.steerState[s.state] ?? s.state;
  return (
    <Disclosure className="steers-disc" summary={
      <span className="line-1 sub">
        {t.steerCount(list.length)} · {near(last.at)} {state(last)}{last.text ? <>：<MarkdownInline source={last.text} links={false} /></> : null}
      </span>
    }>
      <ul className="steers" aria-label={t.steers}>
        {list.map((s) => (
          <li key={s.comment} data-state={s.state}>
            <span className="sub">{near(s.at)} · {state(s)}</span>
            {s.text ? <LongText source={s.text} lines={3} /> : null}
          </li>
        ))}
      </ul>
    </Disclosure>
  );
}
