import { useEffect, useState } from "react";
import { Clamp, MarkdownInline, Skeleton } from "../../app/ui";
import { Link } from "react-router-dom";
import { useSession } from "../../app/session";
import { useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { strings } from "./strings";
import { Val } from "../../app/values";

// 形状对应 GET /v1/items/{id}/messages（附录 B.2）。Web 登录拿到全部挂靠消息；
// 白名单判定在服务端（forward_allowed），本组件只显示，不判定、不修改白名单。
export interface AttachedMessage {
  id: string;
  source: string;
  sender?: string;
  sender_verified?: boolean;
  subject?: string;
  summary?: string;
  link?: string;
  occurred_at: string;
  attach_state: string;
  forward_allowed: boolean;
}



// link 来自外部来源，内核不校验协议；只放行 http(s)，防止 javascript: 等在已登录的 Web 源内执行。
function safeHref(link?: string): string | null {
  if (!link) return null;
  try {
    const u = new URL(link);
    return u.protocol === "http:" || u.protocol === "https:" ? u.href : null;
  } catch {
    return null;
  }
}

// list and error: given when the page read the messages itself (the item detail reads them together with the
// item); left out, the section reads them.
export function AttachedMessages({ itemId, list: given, error: givenErr }: { itemId: string; list?: AttachedMessage[] | null; error?: unknown }) {
  const { api } = useSession();
  const t = useT(strings);
  const [own, setList] = useState<AttachedMessage[] | null>(null);
  const [ownErr, setError] = useState<unknown>(null);
  const shared = given !== undefined;
  const list = shared ? given : own;
  const error = shared ? givenErr ?? null : ownErr;

  useEffect(() => {
    if (shared) return;
    setList(null);
    setError(null);
    api.get<{ messages: AttachedMessage[] }>("/items/" + encodeURIComponent(itemId) + "/messages").then(
      (r) => setList(r.messages),
      (e) => setError(e),
    );
  }, [api, itemId, shared]);

  return (
    <section aria-label={t.title}>
      <h2>{t.title}</h2>
      {error != null && <ErrorNote error={error} />}
      {!list && error == null && <Skeleton label={t.loading} />}
      {list && !list.length && <p className="sub">{t.none}</p>}
      {list?.some((m) => m.attach_state === "pending") && <p className="sub">{t.openHint}</p>}
      {list && list.length > 0 && (
        <ul aria-label={t.list} className="rows">
          {list.map((m) => (
            <li key={m.id} data-forward-allowed={m.forward_allowed}>
              <strong className="line-1">{m.subject || (m.summary ? <MarkdownInline source={m.summary} links={false} /> : m.id)}</strong>
              {m.subject && m.summary ? <Clamp lines={2}><MarkdownInline source={m.summary} /></Clamp> : null}
              <span className="sub">
                <span aria-label={t.sender}>{m.sender || t.unknownSender}</span>
                {" · "}
                <span aria-label={t.verifiedLabel}>{m.sender_verified ? t.verified : t.unverified}</span>
                {" · "}
                <span aria-label={t.allowLabel}>{m.forward_allowed ? t.allowed : t.notAllowed}</span>
                {" · "}
                <span aria-label={t.stateLabel}><Val k="attachState" id={m.attach_state} /></span>
                {!m.forward_allowed && m.sender_verified && m.sender && (
                  // 只对已核实的发件人：未核实的加进名单也不会生效（§14.6）
                  <>
                    {" · "}
                    <Link to={`/sources?open=${encodeURIComponent(m.source)}&add=${encodeURIComponent(m.sender)}#trusted-senders`}>{t.addToList}</Link>
                  </>
                )}
                {" · "}
                <Link to={"/sources/events/" + encodeURIComponent(m.id)}>{t.trace}</Link>
                {safeHref(m.link) ? <> · <a href={safeHref(m.link)!} rel="noopener noreferrer">{t.source}</a></> : null}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
