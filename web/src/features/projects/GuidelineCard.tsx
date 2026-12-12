import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { Disclosure, LongText } from "../../app/ui";
import { useSession } from "../../app/session";
import { useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { MaterialDetail } from "../materials/MaterialsPage";
import { strings } from "./strings";
import type { Project } from "./ProjectsPage";

// 项目页顶部的规范卡片（设计 §12.5，界面设计 §9.5）：规范就是项目描述，agent 在项目里干活都会读到。
// 形状对应 GET /materials?project、GET /materials/{id}、GET /materials/{id}/revisions、GET /agents-md?repo、POST /materials。
// 生效须本人确认、基线冲突、渲染与三态判定都在服务端；本卡只读并如实展示，编辑与确认复用材料页的详情。
interface Mat { id: string; project: string; kind: string; title: string; location?: string; current_rev?: string }
interface Check { state: "current" | "stale" | "drift"; host: string; checked_at: string; open_item?: string }
type RepoState = { remote: string; check: Check | null };

export function GuidelineCard({ p }: { p: Project }) {
  const t = useT(strings);
  const { api } = useSession();
  const [g, setG] = useState<Mat | null | undefined>(undefined);
  const [text, setText] = useState("");
  const [pending, setPending] = useState(0);
  const [repos, setRepos] = useState<RepoState[]>([]);
  const [error, setError] = useState<unknown>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const r = await api.get<{ materials: Mat[] }>(`/materials?project=${encodeURIComponent(p.id)}`);
      const m = r.materials.find((x) => x.kind === "guideline" && x.project === p.id && !x.location) ?? null;
      setG(m);
      if (!m) return;
      const d = await api.get<{ revision: { content: string } | null }>(`/materials/${encodeURIComponent(m.id)}`);
      setText(d.revision?.content ?? "");
      api.get<{ revisions: { state: string }[] }>(`/materials/${encodeURIComponent(m.id)}/revisions`).then(
        (h) => setPending(h.revisions.filter((x) => x.state === "proposed").length),
        () => setPending(0),
      );
    } catch (e) {
      setError(e);
    }
  }, [api, p.id]);
  useEffect(() => void load(), [load]);
  // 每个仓库的最近一次检查；从未渲染或读不到时按"从未检查"。
  useEffect(() => {
    Promise.all(
      (p.repos ?? []).map((r) =>
        api.get<{ last_check: Check | null }>(`/agents-md?repo=${encodeURIComponent(r.remote)}`).then(
          (v) => ({ remote: r.remote, check: v.last_check }),
          () => ({ remote: r.remote, check: null }),
        ),
      ),
    ).then(setRepos);
  }, [api, p.repos]);

  const create = async () => {
    try {
      const heads = t.guidelineHeads.map((h) => `## ${h}\n\n`).join("\n");
      await api.post("/materials", { kind: "guideline", project: p.id, title: t.guidelineTitle(p.name), content: heads, reason: t.guidelineCreated, based_on: "" });
      setError(null);
      setNotice(t.guidelineProposed);
      await load();
    } catch (e) {
      setError(e);
    }
  };

  if (g === undefined && error == null) return null;
  return (
    <section aria-label={t.guideline} className="panel guideline-card">
      <h2>{t.guideline}</h2>
      <p className="sub">{t.guidelineWhy}</p>
      {error != null && <ErrorNote error={error} />}
      {notice && <div role="status">{notice}</div>}
      {g === null && (
        <>
          <p>{t.noGuideline}</p>
          {!!p.repos?.length && <p className="sub">{t.importHint}</p>}
          <button type="button" onClick={() => void create()}>{t.newGuideline}</button>
        </>
      )}
      {g && (
        <>
          {text ? <LongText source={text} from={3} lines={12} /> : <p className="sub">{t.noActiveGuideline}</p>}
          {repos.length > 0 && (
            <ul className="plain guideline-repos" aria-label={t.guidelineRepos}>
              {repos.map((r) => <RepoLine key={r.remote} r={r} />)}
            </ul>
          )}
          {pending > 0 && <p><span className="badge warn">{t.pendingN(pending)}</span></p>}
          <Disclosure summary={<span>{t.manageGuideline}</span>} defaultOpen={pending > 0} key={g.id + pending}>
            <MaterialDetail id={g.id} onNotice={(s) => (setError(null), setNotice(s))} onError={(e) => (setNotice(null), setError(e))} onChanged={() => void load()} />
          </Disclosure>
        </>
      )}
    </section>
  );
}

function RepoLine({ r }: { r: RepoState }) {
  const t = useT(strings);
  const c = r.check;
  return (
    <li>
      <code>{r.remote}</code>{" "}
      {!c && <span className="badge">{t.neverChecked}</span>}
      {c?.state === "current" && <span className="badge ok">{t.checkState.current}</span>}
      {c?.state === "stale" && <><span className="badge warn">{t.checkState.stale}</span> <span className="sub">{t.staleHint}</span></>}
      {c?.state === "drift" && c.open_item && <><span className="badge bad">{t.checkState.drift}</span> <Link to="/decisions">{t.driftLink}</Link></>}
      {c?.state === "drift" && !c.open_item && <><span className="badge warn">{t.checkState.drift}</span> <span className="sub">{t.driftDecided}</span></>}
      {c && <span className="sub"> · {c.host}</span>}
    </li>
  );
}
