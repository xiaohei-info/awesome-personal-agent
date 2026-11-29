import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { EmptyState, Skeleton } from "../../app/ui";
import { PageHead } from "../../app/page";
import { useT } from "../../app/i18n";
import { useRunning, since, type Active } from "../../app/running";
import { ExecutorLink, ModelLine, SteerRun, StopRun } from "../executors/RunBits";
import { near } from "../trace/Trace";
import { useOriginText } from "../runs/RunsPage";
import { strings } from "./strings";

// 正在跑（界面设计 §9.11）：GET /v1/runs/active 的现状，外壳随事件重取（app/running.tsx）。每行：哪个执行者、在做哪件事（点进讨论）、
// 谁发起、跑了多久、在哪台机器、这次的模型与思考档；点「看这次运行」进运行轨迹；APA 拉起的可以停止（行内确认，权限由服务端判），
// 声明有递话命令的可以追加要求，递过的话与送没送达列在行下。
export function RunningPage() {
  const t = useT(strings);
  const { active } = useRunning();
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
          {active.map((a) => <Row key={a.run?.id ?? a.dispatch} a={a} now={now} />)}
        </ul>
      )}
    </main>
  );
}

function Row({ a, now }: { a: Active; now: number }) {
  const t = useT(strings);
  const origin = useOriginText();
  const r = a.run;
  return (
    <li className="act-row running-row" data-state={a.state}>
      <div>
        <span>
          <b><ExecutorLink id={a.executor} name={a.label || r?.agent_name} /></b>
          {" · "}
          {a.item ? <Link to={"/items/" + encodeURIComponent(a.item.id) + "#discussion"}>{a.item.title || a.item.id}</Link> : t.noItem}
        </span>
        <span className="sub">
          {[a.state === "queued" ? t.queued : `${t.ran} ${since(a.since, now)}`, `${t.by} ${origin(a.origin)}`, `${t.host} ${a.host || t.thisHost}`].join(" · ")}
        </span>
        {r ? <ModelLine run={r} /> : <span className="sub">{t.outside}</span>}
        {a.steers?.length ? (
          <ul className="steers" aria-label={t.steers}>
            {a.steers.map((s) => (
              <li key={s.comment} data-state={s.state}>
                <span className="sub">{near(s.at)} · {t.steerState[s.state] ?? s.state}</span>{s.text ? <> 「{s.text}」</> : null}
              </li>
            ))}
          </ul>
        ) : null}
      </div>
      <span className="actions">
        {r && <Link className="btn" to={"/runs/" + encodeURIComponent(r.id)}>{t.trail}</Link>}
        {r?.steerable && <SteerRun run={r.id} />}
        {r && <StopRun run={r.id} />}
      </span>
    </li>
  );
}
