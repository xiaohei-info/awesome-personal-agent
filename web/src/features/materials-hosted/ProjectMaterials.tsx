import { useEffect, useState } from "react";
import { useSession } from "../../app/session";
import { HostedMaterial } from "./HostedMaterial";
import { useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { strings } from "./strings";
import { Val } from "../../app/values";
import { LinkWhere, isLink, type LinkInfo } from "./LinkOpen";

// 项目页的材料视图：只显示该项目的数据（服务端按 project 过滤），托管型与自有型并列并标明来源。
interface Mat extends LinkInfo {
  id: string;
  project: string;
  kind: string;
  title: string;
  location?: string;
  current_rev?: string;
}


export function ProjectMaterials({ project }: { project: string }) {
  const { api } = useSession();
  const t = useT(strings);
  const [mats, setMats] = useState<Mat[] | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [open, setOpen] = useState<Mat | null>(null);

  useEffect(() => {
    setMats(null);
    setOpen(null);
    api.get<{ materials: Mat[] }>(`/materials?project=${encodeURIComponent(project)}`).then((r) => setMats(r.materials), (e) => setError(e));
  }, [api, project]);

  // 规范在页顶的规范卡片（features/projects/GuidelineCard），这里只列其余材料。
  const rest = mats?.filter((m) => !(m.kind === "guideline" && !m.location)) ?? [];

  return (
    <section aria-label={t.materials}>
        <h2>{t.materials}</h2>
        {error != null && <ErrorNote error={error} />}
        {mats && !rest.length && !error && <p className="sub">{t.noMaterials}</p>}
        {!!rest.length && (
          <ul className="rows">
            {rest.map((m) => (
              <li key={m.id}>
                <button className="link" onClick={() => setOpen(m)}>{m.title}</button> <span className="sub"><Val k="materialKind" id={m.kind} /> · {isLink(m) ? t.linked : m.location ? t.hosted : t.owned}
                {m.location && <> · {m.location}</>}</span>
                {isLink(m) && <> <LinkWhere m={m} /></>}
              </li>
            ))}
          </ul>
        )}
        {open?.location && <HostedMaterial key={open.id} material={open} />}
    </section>
  );
}
