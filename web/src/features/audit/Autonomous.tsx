import { useCallback, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { EmptyState, Skeleton } from "../../app/ui";
import { useSession } from "../../app/session";
import { locale, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useNames } from "../../app/names";
import { Val } from "../../app/values";
import { near } from "../trace/Trace";
import { strings } from "./strings";

// 诊断 › 操作记录 › 替你定的（界面设计 §9.10，主文档 §7.2）：GET /v1/decisions/autonomous 的摘要，最新的在前，按服务端给的游标翻页。
// 撤回走原有的 item.revert（POST /items/{id}/revert {event}）：能不能撤由服务端判定（之后又有改动时 409），本页只显示原因。
// Permits the policy granted (kind permit) are revoked with permit.revoke (POST /permits/{id}/revoke); a used one has happened.
interface Entry {
  seq: number;
  at: string;
  kind: string;
  item: string;
  title: string;
  project?: string;
  class: string;
  choice: string;
  label?: string;
  permit?: string;
  subject?: string;
  basis?: { preset: string; layer: string; card_closed?: boolean; policy_version: number };
  state: string;
}
interface Page { entries: Entry[]; next_cursor?: string }

/** A decision is keyed by its event, a permit by its id (permits have no event seq of their own here). */
const rowKey = (e: Entry) => (e.kind === "permit" ? e.permit ?? "" : String(e.seq));

function Row({ e, onChanged }: { e: Entry; onChanged: () => void }) {
  const t = useT(strings);
  const project = useNames("project");
  const { api } = useSession();
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const a = t.autonomy;
  const undo = async () => {
    setBusy(true);
    setError(null);
    try {
      if (e.kind === "permit" && e.permit) await api.post("/permits/" + encodeURIComponent(e.permit) + "/revoke", {});
      else await api.post("/items/" + encodeURIComponent(e.item) + "/revert", { event: e.seq });
      setAsking(false);
      onChanged();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  };
  return (
    <li className="activity-row" data-testid={"autonomous-" + rowKey(e)}>
      <div className="trace-line">
        <span className="what">
          <Val k="askClass" id={e.class} />
          {" · "}
          {e.kind === "permit" ? a.permitted(e.subject ?? "") : a.chose(e.label || e.choice)}
          {" · "}
          <Link to={"/items/" + encodeURIComponent(e.item)}>{e.title || e.item}</Link>
          {e.project && <> · {project(e.project)}</>}
        </span>
        <time className="when" dateTime={e.at} title={new Date(e.at).toLocaleString(locale())}>{near(e.at)}</time>
      </div>
      <p className="sub">
        {e.basis && <>{a.layer[e.basis.layer] ?? e.basis.layer} · {a.version(e.basis.policy_version)} · </>}
        {a.state[e.state] ?? e.state}
      </p>
      {e.state === "active" && !asking && <button type="button" onClick={() => setAsking(true)}>{a.revert}</button>}
      {e.state === "active" && asking && (
        <div className="actions">
          <p className="sub">{e.kind === "permit" ? a.revokeWhat : a.revertWhat}</p>
          <button type="button" className="primary" disabled={busy} onClick={() => void undo()}>{t.confirm}</button>
          <button type="button" onClick={() => setAsking(false)}>{t.cancel}</button>
        </div>
      )}
      {error != null && <ErrorNote error={error} />}
    </li>
  );
}

export function AutonomousList() {
  const t = useT(strings);
  const { api } = useSession();
  const [rows, setRows] = useState<Entry[] | null>(null);
  const [next, setNext] = useState("");
  const [error, setError] = useState<unknown>(null);
  const seq = useRef(0);
  const load = useCallback(async (cursor: string) => {
    const me = ++seq.current;
    try {
      const r = await api.get<Page>("/decisions/autonomous" + (cursor ? "?cursor=" + encodeURIComponent(cursor) : ""));
      if (me !== seq.current) return;
      setError(null);
      setNext(r.next_cursor ?? "");
      setRows((prev) => (cursor ? [...(prev ?? []), ...r.entries] : r.entries));
    } catch (e) {
      if (me !== seq.current) return;
      setRows(null);
      setError(e);
    }
  }, [api]);
  useEffect(() => { void load(""); }, [load]);
  return (
    <>
      {error != null && <ErrorNote error={error} />}
      {!rows && error == null && <Skeleton label={t.loading} />}
      {rows && !rows.length && <EmptyState title={t.autonomy.empty} />}
      {rows && rows.length > 0 && (
        <ul aria-label={t.views.autonomy} className="rows trace activity">
          {rows.map((e) => <Row key={rowKey(e)} e={e} onChanged={() => void load("")} />)}
        </ul>
      )}
      {rows && next && <button type="button" onClick={() => void load(next)}>{t.more}</button>}
    </>
  );
}
