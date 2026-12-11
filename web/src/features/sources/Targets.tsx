import { useEffect, useState } from "react";
import { useSession } from "../../app/session";
import { useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { ConfirmInline, toast } from "../../app/ui";
import { strings } from "./strings";
import { when } from "./shared";

// 来源 › 子目标（W29，主文档 §9.2，界面设计 §9.7）：来源程序报告的群、页面或订阅及其状态。连续读不到或已解散的被隔离，
// 每天试探一次；本人可以取消隔离，或永久排除（写进该来源自己的排除配置）。判定与写入都在服务端，这里只展示与调用。
export interface Target {
  source: string;
  target: string;
  state: "ok" | "failing" | "quarantined";
  status?: string;
  code?: string;
  fails?: number;
  since?: string;
  probe_after?: string;
}

export function Targets({ source }: { source: string }) {
  const t = useT(strings);
  const { api } = useSession();
  const [rows, setRows] = useState<Target[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [excluding, setExcluding] = useState<string | null>(null);
  const [tick, setTick] = useState(0);
  const base = `/sources/${encodeURIComponent(source)}/targets`;

  // Another source: nothing of the previous one stays on screen (its rows, an open exclude confirmation, its error).
  useEffect(() => {
    setRows(null);
    setExcluding(null);
    setError(null);
  }, [base]);
  useEffect(() => {
    let live = true; // a late answer for the previous source or read is dropped
    api.get<{ targets: Target[] }>(base).then((r) => live && setRows(r.targets ?? []), (e) => live && setError(e));
    return () => {
      live = false;
    };
  }, [api, base, tick]);
  const load = () => setTick((n) => n + 1);

  const act = async (target: string, op: "restore" | "exclude") => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await api.post(`${base}/${encodeURIComponent(target)}/${op}`);
      toast(op === "restore" ? t.targetRestored : t.targetExcluded);
      load();
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  };

  if (!rows?.length) return error !== null ? <ErrorNote error={error} /> : null;
  return (
    <section id="targets" aria-label={t.targets} className="stack">
      <h4>{t.targets}</h4>
      <ul className="rows">
        {rows.map((r) => (
          <li key={r.target} className="act-row">
            <div>
              <span><code>{r.target}</code> · {r.state === "quarantined" ? t.targetQuarantined(when(r.since)) : r.state === "failing" ? t.targetFailing(r.fails ?? 0) : t.targetOk}</span>
              {r.state === "quarantined" && <span className="sub">{t.targetProbe(when(r.probe_after))}{r.code ? ` · ${r.code}` : ""}</span>}
            </div>
            {r.state === "quarantined" && (
              <>
                <button type="button" disabled={busy} onClick={() => void act(r.target, "restore")}>{t.targetRestore}</button>
                {excluding === r.target ? (
                  <ConfirmInline consequence={t.targetExcludeConfirm} action={t.targetExclude} danger onCancel={() => setExcluding(null)}
                    onConfirm={() => { setExcluding(null); void act(r.target, "exclude"); }} />
                ) : (
                  <button type="button" className="quiet" disabled={busy} onClick={() => setExcluding(r.target)}>{t.targetExclude}</button>
                )}
              </>
            )}
          </li>
        ))}
      </ul>
      {error !== null && <ErrorNote error={error} />}
    </section>
  );
}
