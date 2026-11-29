import { useLang, useT } from "./i18n";
import { declStrings } from "./strings";

// 声明待确认时让本人看清的几件事（主文档 §14.12）：声明名与版本、要运行的命令、谁提交的、与生效中的版本相比改了什么、
// 命令指向临时目录、测试替身或本机没有的程序时的警示。数据都来自 GET /settings/declarations，判定在服务端。

type Label = { zh: string; en: string };
export interface DeclaredBy { type: string; principal: string; harness?: string; run?: string }
export interface DeclRec {
  harness: string;
  rev: number;
  declaration: { name?: Label; headless?: { command?: string[] } };
  declared_by?: DeclaredBy;
  warnings?: string[];
}

/** 与上一版相比改了的字段：按叶子路径比较，数组整体比较，值按 JSON 原样显示。 */
export function declChanges(from: unknown, to: unknown): { path: string; from?: string; to?: string }[] {
  const leaves = (v: unknown, p: string, out: Map<string, string>) => {
    if (v && typeof v === "object" && !Array.isArray(v)) for (const [k, x] of Object.entries(v)) leaves(x, p ? p + "." + k : k, out);
    else if (v !== undefined && v !== null) out.set(p, JSON.stringify(v));
    return out;
  };
  const a = leaves(from, "", new Map()), b = leaves(to, "", new Map());
  return [...new Set([...a.keys(), ...b.keys()])].sort().filter((k) => a.get(k) !== b.get(k)).map((k) => ({ path: k, from: a.get(k), to: b.get(k) }));
}

export function useDeclText() {
  const t = useT(declStrings);
  const lang = useLang();
  return {
    t,
    title: (r: DeclRec) => t.declTitle(r.harness, r.rev, r.declaration.name?.[lang]),
    command: (r: DeclRec) => (r.declaration.headless?.command ?? []).join(" "),
    by: (b?: DeclaredBy) => (!b ? t.declByUnknown : b.type === "human" ? t.declByOwner : b.run ? t.declByRun(b.run, b.harness) : t.declByKey(b.harness || b.principal)),
    warn: (code: string) => t.declWarn[code] ?? t.declWarnOther(code),
  };
}

/** 命令的警示：有就醒目地列出，没有不显示。 */
export function DeclWarnings({ codes }: { codes?: string[] }) {
  const d = useDeclText();
  if (!codes?.length) return null;
  return (
    <div role="alert" className="note" data-testid="decl-warnings">
      <strong>{d.t.declWarnTitle}</strong>
      <ul>{codes.map((c) => <li key={c}>{d.warn(c)}</li>)}</ul>
    </div>
  );
}

/** 待确认声明的完整说明：名称与版本、命令、提交者、与生效版本的差异、警示。 */
export function DeclReview({ rec, live }: { rec: DeclRec; live?: DeclRec }) {
  const d = useDeclText();
  const changes = live ? declChanges(live.declaration, rec.declaration) : [];
  return (
    <div className="stack" data-testid={"decl-review-" + rec.harness}>
      <p><strong>{d.title(rec)}</strong> <span className="sub">{d.by(rec.declared_by)}</span></p>
      <DeclWarnings codes={rec.warnings} />
      <p>{d.t.declCommand}<code>{d.command(rec)}</code></p>
      {!live ? <p className="sub">{d.t.declFirst}</p> : !changes.length ? <p className="sub">{d.t.declSame}</p> : (
        <div>
          <p className="sub">{d.t.declChanged}</p>
          <ul>{changes.map((c) => <li key={c.path}><code>{c.path}</code>: <del>{c.from ?? d.t.declUnset}</del> → <ins>{c.to ?? d.t.declUnset}</ins></li>)}</ul>
        </div>
      )}
    </div>
  );
}

/** 「等你决定 › 待确认」一行下的摘要：真实的声明名与版本、命令、提交者、警示；详细的差异在 Agent 页。 */
export function LaunchFacts({ d: rec }: { d: DeclRec }) {
  const d = useDeclText();
  return (
    <>
      <span className="sub">{d.title(rec)} · {d.by(rec.declared_by)}</span>
      <span className="sub">{d.t.declCommand}<code>{d.command(rec)}</code></span>
      <DeclWarnings codes={rec.warnings} />
    </>
  );
}
