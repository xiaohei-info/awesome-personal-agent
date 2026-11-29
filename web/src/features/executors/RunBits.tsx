import { useState } from "react";
import { Link } from "react-router-dom";
import { useT } from "../../app/i18n";
import { useNames } from "../../app/names";
import { useSession } from "../../app/session";
import { ErrorNote } from "../../app/errors";
import { refreshCounts } from "../../app/attention";
import { useRunning } from "../../app/running";
import { runBits as strings } from "./strings";

// 执行者与单次运行的共用件（界面设计 §3.2）：执行者名在任何地方都点进同一个执行者详情；一次运行写明实际生效的模型与思考档；
// 在途的运行给一个行内确认的停止。判定（能不能停、谁能停）都在服务端。

/** 执行者名：链到 /executors/<id>。name 缺省时按名录取显示名；没有 id 时只显示名字。 */
export function ExecutorLink({ id, name }: { id?: string; name?: string }) {
  const executor = useNames("executor");
  const shown = name || (id ? executor(id) : "");
  if (!id) return <>{shown}</>;
  return <Link className="executor-link" to={"/executors/" + encodeURIComponent(id)}>{shown}</Link>;
}

/** 运行快照里与模型有关的字段（GET /runs 与经过里的 run 共用两种写法）。 */
export interface ModelFields {
  model?: string; model_from?: string; thinking?: string; thinking_from?: string;
  configured_model?: string; configured_thinking?: string;
}

/** 这次运行生效的模型与思考档，各带出处；快照里没记下出处（旧运行）且没有值时写「未记下」，不猜。 */
export function useModelLine() {
  const t = useT(strings);
  return (r: ModelFields): string => {
    const one = (label: string, v?: string, from?: string) => {
      if (v) return `${label} ${v}${from && t.from[from] ? `（${t.from[from]}）` : ""}`;
      return from === "own" ? `${label}${t.colon}${t.own}` : `${label}${t.colon}${t.unknown}`;
    };
    return [one(t.model, r.model ?? r.configured_model, r.model_from), one(t.thinking, r.thinking ?? r.configured_thinking, r.thinking_from)].join(" · ");
  };
}

export function ModelLine({ run }: { run: ModelFields }) {
  return <span className="sub model-line">{useModelLine()(run)}</span>;
}

/** 停止一次在途的运行：先问一句，确认后 POST /runs/{id}/stop；成功后重取正在跑与注意力汇总。 */
export function StopRun({ run, onStopped }: { run: string; onStopped?: () => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const { reload } = useRunning();
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const stop = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.post("/runs/" + encodeURIComponent(run) + "/stop", {});
      setAsking(false);
      reload();
      refreshCounts();
      onStopped?.();
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <span className="actions stop-run">
      {!asking ? (
        <button type="button" onClick={() => setAsking(true)}>{t.stop}</button>
      ) : (
        <>
          <span className="sub">{t.stopAsk}</span>
          <button type="button" className="danger" disabled={busy} onClick={() => void stop()}>{t.stopConfirm}</button>
          <button type="button" onClick={() => setAsking(false)}>{t.cancel}</button>
        </>
      )}
      {error != null && <ErrorNote error={error} />}
    </span>
  );
}
