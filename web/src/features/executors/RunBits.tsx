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

/** 运行快照里与模型有关的字段（GET /runs 与经过里的 run 共用两种写法）；reported_* 是拉起后执行者回报的实际值。 */
export interface ModelFields {
  model?: string; model_from?: string; thinking?: string; thinking_from?: string;
  configured_model?: string; configured_thinking?: string;
  reported_model?: string; reported_thinking?: string;
}

/** 模型 id 写成产品名：取最后一段，按 - 分词首字母大写，相邻的数字段连成版本号（claude-opus-5-5 → Claude Opus 5.5）。 */
export function modelName(id: string): string {
  const out: string[] = [];
  for (const w of (id.split("/").pop() ?? id).split(/[-_]/).filter(Boolean)) {
    const prev = out[out.length - 1];
    if (/^\d+$/.test(w) && prev && /\d$/.test(prev)) out[out.length - 1] = prev + "." + w;
    else out.push(/^gpt$/i.test(w) ? "GPT" : w[0].toUpperCase() + w.slice(1));
  }
  return out.join(" ") || id;
}

/** 这次运行实际的模型与思考档，产品语言（「Claude Opus 5.5 · 思考 高（执行者回报）」）；执行者回报的实际值优先，其次是拉起时的生效值；
 * 都没有时写「执行者自带」，快照里没记下出处（旧运行）时写「未记下」，不猜。 */
export function useModelLine() {
  const t = useT(strings);
  return (r: ModelFields): string => {
    const pick = (v?: string, from?: string, reported?: string, configured?: string): [string | undefined, string | undefined] =>
      v !== undefined ? [v, from] : reported ? [reported, "reported"] : [configured, from];
    const [m, mf] = pick(r.model, r.model_from, r.reported_model, r.configured_model);
    const [th, tf] = pick(r.thinking, r.thinking_from, r.reported_thinking, r.configured_thinking);
    const note = (from?: string) => (from && t.from[from] ? `（${t.from[from]}）` : "");
    const none = (label: string, from?: string) => `${label}${t.colon}${from === "own" ? t.own : t.unknown}`;
    const model = m ? modelName(m) : none(t.model, mf);
    const thinking = th ? `${t.thinking} ${t.level[th] ?? th}` : none(t.thinking, tf);
    if (m && th && mf === tf) return `${model} · ${thinking}${note(mf)}`;
    return `${model}${m ? note(mf) : ""} · ${thinking}${th ? note(tf) : ""}`;
  };
}

export function ModelLine({ run }: { run: ModelFields }) {
  const raw = [run.model ?? run.reported_model ?? run.configured_model, run.thinking ?? run.reported_thinking ?? run.configured_thinking].filter(Boolean).join(" · ");
  return <span className="sub model-line" title={raw || undefined}>{useModelLine()(run)}</span>;
}

/** 停止一次在途的运行：先问一句，确认后 POST /runs/{id}/stop；成功后重取正在跑与注意力汇总。 */
export function StopRun({ run, ask, onStopped }: { run: string; ask?: string; onStopped?: () => void }) {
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
          <span className="sub">{ask ?? t.stopAsk}</span>
          <button type="button" className="danger" disabled={busy} onClick={() => void stop()}>{t.stopConfirm}</button>
          <button type="button" onClick={() => setAsking(false)}>{t.cancel}</button>
        </>
      )}
      {error != null && <ErrorNote error={error} />}
    </span>
  );
}

/** 递话的结果（POST /runs/{id}/steer）：delivered 为真是送达，queued 是还在排队、开始后递；都不是即没送达（fault 是类别码）。 */
export interface SteerOutcome { delivered: boolean; queued?: boolean; fault?: string; comment?: string }

/** 结果只说一次：送达、排队中存下，或没送达（运行照常）。 */
export function SteerNote({ out }: { out: SteerOutcome }) {
  const t = useT(strings);
  const text = out.delivered ? t.steerSent : out.queued ? t.steerQueued : t.steerFailed;
  return <span className={"sub steer-note" + (out.delivered || out.queued ? "" : " bad")} role="status">{text}</span>;
}

/** 给在途的运行追加要求：展开一个输入框，POST /runs/{id}/steer；话会记在讨论里。只有 steerable 的运行才给这个入口，能不能递由服务端判。 */
export function SteerRun({ run, onSent }: { run: string; onSent?: () => void }) {
  const t = useT(strings);
  const { api } = useSession();
  const { reload } = useRunning();
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [out, setOut] = useState<SteerOutcome | null>(null);
  const send = async () => {
    if (!text.trim()) return;
    setBusy(true);
    setError(null);
    try {
      setOut(await api.post<SteerOutcome>("/runs/" + encodeURIComponent(run) + "/steer", { text: text.trim() }));
      setText("");
      setOpen(false);
      reload();
      onSent?.();
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  };
  return (
    <span className="actions steer-run">
      {!open ? (
        <button type="button" onClick={() => { setOpen(true); setOut(null); }}>{t.steer}</button>
      ) : (
        <form className="steer-form" onSubmit={(e) => { e.preventDefault(); void send(); }}>
          <textarea rows={2} aria-label={t.steerLabel} value={text} autoFocus onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => { if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) { e.preventDefault(); void send(); } if (e.key === "Escape") setOpen(false); }} />
          <span className="sub">{t.steerHint}</span>
          <button type="submit" className="primary" disabled={busy || !text.trim()}>{t.steerSend}</button>
          <button type="button" onClick={() => setOpen(false)}>{t.cancel}</button>
        </form>
      )}
      {out && <SteerNote out={out} />}
      {error != null && <ErrorNote error={error} />}
    </span>
  );
}
