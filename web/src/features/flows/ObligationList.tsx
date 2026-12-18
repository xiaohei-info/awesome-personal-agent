import { useEffect, useState } from "react";
import { ErrorNote } from "../../app/errors";
import { useT } from "../../app/i18n";
import { useSession } from "../../app/session";
import { Skeleton } from "../../app/ui";
import { strings } from "./strings";
import type { ObligationAnswer, TurnObligationsView } from "./types";

const STATUS_TONE: Record<string, string> = {
  pass: "ok",
  fail: "bad",
  na: "plain",
  missing: "warn",
};

/** Read-only obligations section for a turn (GET /v1/turns/{id}/obligations). */
export function ObligationList({ turnId, hideWhenEmpty }: { turnId: string; hideWhenEmpty?: boolean }) {
  const t = useT(strings).obligations;
  const { api } = useSession();
  const [data, setData] = useState<TurnObligationsView | null>(null);
  const [err, setErr] = useState<unknown>(null);

  useEffect(() => {
    let live = true;
    setData(null);
    setErr(null);
    api.get<TurnObligationsView>("/turns/" + encodeURIComponent(turnId) + "/obligations").then(
      (res) => { if (live) setData(res); },
      (e) => { if (live) setErr(e); },
    );
    return () => { live = false; };
  }, [api, turnId]);

  if (err != null) return <ErrorNote error={err} />;
  if (!data) return <Skeleton label={t.loading} />;

  const ref = data.ref;
  const verdict = data.verdict;
  const items = data.obligations ?? [];
  const answers = data.answers ?? [];
  const hasWarnings = Boolean(
    (ref?.truncated ?? 0) > 0 || (ref?.unresolved?.length ?? 0) > 0 || (ref?.invalid?.length ?? 0) > 0,
  );

  if (items.length === 0 && answers.length === 0 && !verdict && !hasWarnings) {
    return hideWhenEmpty ? null : <p className="sub">{t.empty}</p>;
  }

  const byId = new Map<string, ObligationAnswer>();
  for (const a of answers) byId.set(a.id, a);
  const knownIds = new Set(items.map((o) => o.id));
  const extraAnswers = answers.filter((a) => !knownIds.has(a.id));

  return (
    <div className="flow-obl" aria-label={t.title}>
      {verdict && (
        <div className="flow-obl-verdict">
          <span className={"badge " + (verdict.met ? "ok" : "bad")}>
            {verdict.met ? t.met : t.unmet}
          </span>
          {!verdict.met && (
            <span className="sub">
              {t.verdictCounts(verdict.missing, verdict.failed, verdict.invalid)}
            </span>
          )}
        </div>
      )}

      {(ref?.truncated ?? 0) > 0 && (
        <p className="flow-obl-warn" role="status">
          {t.truncated(ref!.truncated!)}
        </p>
      )}
      {(ref?.unresolved?.length ?? 0) > 0 && (
        <div className="flow-obl-warn" role="status">
          <strong>{t.unresolved}</strong>
          <ul className="sub-list">
            {ref!.unresolved!.map((u, i) => <li key={i}><code>{u}</code></li>)}
          </ul>
        </div>
      )}
      {(ref?.invalid?.length ?? 0) > 0 && (
        <div className="flow-obl-warn" role="status">
          <strong>{t.invalidDerived}</strong>
          <ul className="sub-list">
            {ref!.invalid!.map((inv, i) => <li key={i}><code>{inv}</code></li>)}
          </ul>
        </div>
      )}
      {(verdict?.examples?.length ?? 0) > 0 && (
        <div className="flow-obl-examples">
          <span className="sub">{t.examples}</span>
          <ul className="sub-list">
            {verdict!.examples!.map((ex, i) => <li key={i}><code>{ex}</code></li>)}
          </ul>
        </div>
      )}

      {(items.length > 0 || extraAnswers.length > 0) && (
        <ul className="flow-obl-list">
          {items.map((o) => {
            const ans = byId.get(o.id);
            const st = ans?.status ?? "missing";
            return (
              <li key={o.id} className="flow-obl-row">
                <div className="flow-obl-head">
                  <code>{o.id}</code>
                  <span className="badge plain">{o.category}</span>
                  <span className={"badge " + (STATUS_TONE[st] ?? "plain")}>{t.status[st] ?? st}</span>
                </div>
                {o.text && <div className="sub">{o.text}</div>}
                {ans?.locator && (
                  <div className="flow-obl-meta">
                    <span className="sub">{t.locator}: </span>
                    <code>{ans.locator}</code>
                  </div>
                )}
                {ans?.note && (
                  <div className="flow-obl-meta">
                    <span className="sub">{t.note}: </span>
                    <span>{ans.note}</span>
                  </div>
                )}
              </li>
            );
          })}
          {extraAnswers.map((ans) => (
            <li key={"extra-" + ans.id} className="flow-obl-row">
              <div className="flow-obl-head">
                <code>{ans.id}</code>
                <span className={"badge " + (STATUS_TONE[ans.status] ?? "plain")}>{t.status[ans.status] ?? ans.status}</span>
              </div>
              {ans.locator && (
                <div className="flow-obl-meta">
                  <span className="sub">{t.locator}: </span>
                  <code>{ans.locator}</code>
                </div>
              )}
              {ans.note && (
                <div className="flow-obl-meta">
                  <span className="sub">{t.note}: </span>
                  <span>{ans.note}</span>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
