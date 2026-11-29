import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { Val } from "../../app/values";
import { inFlight, since, took, useRunning, type RunSnapshot } from "../../app/running";
import { ExecutorLink, ModelLine, SteerRun, StopRun } from "../executors/RunBits";
import type { Item } from "./ItemsPage";
import { strings } from "./strings";

// 事项详情右栏的「执行者」（界面设计 §9.4，参考 Multica 的任务右栏）：负责的执行者（点进执行者详情）、当前或最近一次运行的状态、
// 用时、实际生效的模型与思考档，点进运行轨迹；在途的可以停止，声明有递话命令的可以追加要求。运行取 GET /v1/runs?target=，正在跑有变化（随事件）时重取。
export function RunSide({ item }: { item: Item }) {
  const t = useT(strings);
  const { api } = useSession();
  const { active } = useRunning();
  const [last, setLast] = useState<RunSnapshot | null>(null);
  const busy = (active ?? []).some((a) => a.run?.target === item.id);
  useEffect(() => {
    let live = true;
    api.get<{ runs: RunSnapshot[] }>("/runs?category=task,background&limit=1&target=" + encodeURIComponent(item.id)).then(
      (r) => live && setLast(r.runs[r.runs.length - 1] ?? null),
      () => live && setLast(null),
    );
    return () => { live = false; };
  }, [api, item.id, item.version, busy, active]);
  const executor = last?.executor || item.assignee || item.preferred_executor;
  return (
    <section aria-label={t.sideRun} className="side-run" id="agent">
      <h3>{t.sideRun}</h3>
      {executor ? <p><ExecutorLink id={executor} name={last && last.executor === executor ? last.agent_name : undefined} /></p> : <p className="sub">{t.sideNone}</p>}
      {last && (
        <>
          <p className="sub">
            {inFlight(last.state) ? t.sideNow : t.sideLast}{" · "}
            <Val k="runState" id={last.state} />
            {inFlight(last.state) ? (last.started_at ? ` · ${t.sideFor(since(last.started_at, Date.now()))}` : "") : last.finished_at ? ` · ${t.sideTook(took(last.started_at, last.finished_at))}` : ""}
          </p>
          <p><ModelLine run={last} /></p>
          <p><Link to={"/runs/" + encodeURIComponent(last.id)}>{t.seeRun}</Link></p>
          {last.steerable && <SteerRun run={last.id} />}
          {inFlight(last.state) && <StopRun run={last.id} />}
        </>
      )}
    </section>
  );
}
