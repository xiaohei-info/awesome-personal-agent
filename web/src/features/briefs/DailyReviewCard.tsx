import { Fragment, useCallback, useEffect, useState, type FormEvent } from "react";
import { Link } from "react-router-dom";
import { useSession } from "../../app/session";
import { locale, useLang, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { ExecutorPick } from "../executors/ExecutorPick";
import { strings } from "./strings";

// 内置每日对话回看卡片（§9.3，定时安排页 /briefs/schedule）：与每日简报、周复盘并列展示与配置。
// 读写 GET/PUT /v1/settings/daily-review（执行者、每天开始时刻、启停、自定义提示词，无每批条数限制）；
// 运行现状与已接会话的 Agent 取自 GET /v1/daily-review；内置提示词取自 GET /v1/packs/inbound-triage/prompts/daily-review；
// 立即跑一次走 POST /v1/daily-review/run。
export const DEFAULT_DAILY_AT = "05:00";
export const MAX_DAILY_PROMPT = 12000;
const DAILY_PACK = "/packs/inbound-triage/prompts/daily-review";

export interface DailyReview {
  executor?: string;
  at?: string;
  paused?: boolean;
  prompt?: string;
}

interface Label {
  zh: string;
  en: string;
}

export interface DailyExporter {
  harness: string;
  agent: Label;
  name?: Label;
  source_id: string;
  source?: string;
  enabled: boolean;
}

export interface DailyStatus {
  queued: number;
  running: boolean;
  last_run_at?: string;
  exporters?: DailyExporter[];
}

export function DailyReviewCard({ open }: { open?: boolean }) {
  const { api } = useSession();
  const [dr, setDr] = useState<DailyReview | null>(null);
  const [status, setStatus] = useState<DailyStatus | null>(null);
  const [builtin, setBuiltin] = useState<string>("");
  const [loadError, setLoadError] = useState<unknown>(null);

  const load = useCallback(async () => {
    try {
      const [cfg, st, pr] = await Promise.all([
        api.get<{ version: number; daily_review?: DailyReview }>("/settings/daily-review"),
        api.get<DailyStatus>("/daily-review").catch(() => null),
        api.get<{ body?: string }>(DAILY_PACK).catch(() => ({ body: "" })),
      ]);
      setDr(cfg.daily_review ?? {});
      setStatus(st);
      setBuiltin((pr.body ?? "").trim());
      setLoadError(null);
    } catch (e) {
      setLoadError(e);
    }
  }, [api]);

  useEffect(() => {
    void load();
  }, [load]);

  if (!dr) {
    if (loadError && (loadError as { status?: number })?.status === 404) return null;
    return loadError ? <ErrorNote error={loadError} /> : null;
  }
  return <DailyReviewForm dr={dr} status={status} builtin={builtin} open={open} onSaved={setDr} onRefresh={() => void load()} />;
}

function DailyReviewForm({
  dr,
  status,
  builtin,
  open,
  onSaved,
  onRefresh,
}: {
  dr: DailyReview;
  status: DailyStatus | null;
  builtin: string;
  open?: boolean;
  onSaved: (next: DailyReview) => void;
  onRefresh: () => void;
}) {
  const { api } = useSession();
  const t = useT(strings);
  const lang = useLang();
  const savedAt = dr.at || DEFAULT_DAILY_AT;
  const savedExecutor = dr.executor ?? "";
  const savedPrompt = (dr.prompt ?? "").trim();

  const [executor, setExecutor] = useState(savedExecutor);
  const [at, setAt] = useState(savedAt);
  const [text, setText] = useState(savedPrompt || builtin);
  const [note, setNote] = useState("");
  const [error, setError] = useState<unknown>(null);

  // Saved values updated from server: resync form fields.
  useEffect(() => {
    setExecutor(savedExecutor);
    setAt(savedAt);
    setText(savedPrompt || builtin);
  }, [savedExecutor, savedAt, savedPrompt, builtin]);

  const trimmed = text.trim();
  const custom = trimmed !== "" && trimmed !== builtin.trim();
  const dirty = executor !== savedExecutor || at !== savedAt || (custom ? trimmed : "") !== savedPrompt;

  async function put(next: DailyReview) {
    const r = await api.put<{ version: number; daily_review?: DailyReview }>("/settings/daily-review", { daily_review: next });
    onSaved(r.daily_review ?? next);
  }

  async function save(e: FormEvent) {
    e.preventDefault();
    if (!/^([01]\d|2[0-3]):[0-5]\d$/.test(at)) {
      setError(new Error(t.dailyAtBad));
      return;
    }
    try {
      await put({
        ...dr,
        executor,
        at,
        prompt: custom ? trimmed : "",
      });
      setNote(t.saved);
      setError(null);
    } catch (err) {
      setError(err);
    }
  }

  async function toggle() {
    try {
      await put({ ...dr, paused: !dr.paused });
      setError(null);
    } catch (err) {
      setError(err);
    }
  }

  async function runNow() {
    try {
      await api.post("/daily-review/run", {});
      setNote(t.started);
      setError(null);
      onRefresh();
    } catch (err) {
      setError(err);
    }
  }

  return (
    <details className="panel" aria-label={t.dailyReviewTitle} open={open || undefined}>
      <summary>
        <strong>{t.dailyReviewTitle}</strong> {t.days["*"]} {savedAt} · {!dr.paused ? t.on : t.off}
        {status?.running && <> · <span className="badge">{t.dailyRunning}</span></>}
        {!status?.running && (status?.queued ?? 0) > 0 && <> · <span className="sub">{t.dailyQueued(status!.queued)}</span></>}
      </summary>
      {error != null && <ErrorNote error={error} />}
      {status?.exporters && (
        <p className="sub">
          {status.exporters.length === 0 ? (
            t.dailyNoExporters
          ) : (
            <>
              {t.dailyExporters}{" "}
              {status.exporters.map((x, idx) => {
                const label = (x.name ?? x.agent)[lang];
                return (
                  <Fragment key={x.harness}>
                    {idx > 0 && " · "}
                    {x.source ? <Link to={`/sources?open=${encodeURIComponent(x.source)}`}>{label}</Link> : label}{" "}
                    <span className={x.enabled ? "badge ok" : "badge"}>{x.enabled ? t.on : t.off}</span>
                  </Fragment>
                );
              })}
            </>
          )}
        </p>
      )}
      <form aria-label={t.scheduleOf(t.dailyReviewTitle)} onSubmit={(e) => void save(e)}>
        <ExecutorPick runner="daily_review" value={executor} onChange={setExecutor} />
        <fieldset>
          <legend>{t.schedule}</legend>
          <span>{t.days["*"]}</span>{" "}
          <input type="time" aria-label={t.atTime} value={at} onChange={(e) => setAt(e.target.value)} />
        </fieldset>
        <label>
          {t.dailyPrompt} <span className="sub">{custom ? t.customTag : t.defaultTag}</span>
          <textarea rows={12} maxLength={MAX_DAILY_PROMPT} value={text} onChange={(e) => setText(e.target.value)} />
        </label>
        {custom && (
          <button type="button" onClick={() => setText(builtin)}>
            {t.restore}
          </button>
        )}
        <div className="actions">
          <button type="submit">{t.save}</button>
          <button type="button" aria-pressed={!dr.paused} onClick={() => void toggle()}>
            {!dr.paused ? t.pause : t.resume}
          </button>
          <button type="button" disabled={dirty || !!status?.running || (status?.queued ?? 0) === 0} onClick={() => void runNow()}>
            {t.runNow}
          </button>
          {dirty ? <span className="sub">{t.saveFirst}</span> : note && <span role="status" className="sub">{note}</span>}
        </div>
      </form>
      {status?.last_run_at && <p className="sub">{t.last(new Date(status.last_run_at).toLocaleString(locale()))}</p>}
    </details>
  );
}
