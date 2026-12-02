import { useCallback, useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useNavigate } from "react-router-dom";
import type { ApiClient } from "../../app/api";
import { ErrorNote } from "../../app/errors";
import { useT } from "../../app/i18n";
import { ConfirmDialog, Icon, Menu, toast, toastError } from "../../app/ui";
import { ago, type Source } from "../sources/shared";
import { addDays, monday } from "./layout";
import { strings } from "./strings";

// 订阅的日历（主文档 §9.3"只上日历"、附录 D 的 ics-source，界面设计 §9.12）。订阅就是一个来源：随包拉取程序 ics-source、
// 语义类型 calendar、处理方式"只上日历"；它的事件不建事项、不提醒，只在日历上只读显示。颜色与显示开关只记在这台浏览器，
// 和视图选择同一类本地记忆；颜色只取主题里现有的几种（界面设计 §6.5 不另加颜色）。

/** 订阅日历可选的颜色：都来自主题令牌。朱砂留给"需要本人"，不在其中。 */
export type Tone = "green" | "amber" | "grey" | "ink";
export const TONES: Tone[] = ["green", "amber", "grey", "ink"];

const PREF_KEY = "apa.calendar.subs";
export type Prefs = Record<string, { tone?: Tone; hidden?: boolean }>;

function readPrefs(): Prefs {
  try {
    const v = JSON.parse(localStorage.getItem(PREF_KEY) ?? "{}");
    return v && typeof v === "object" ? (v as Prefs) : {};
  } catch {
    return {};
  }
}

export function usePrefs(): [Prefs, (id: string, patch: { tone?: Tone; hidden?: boolean }) => void] {
  const [prefs, setPrefs] = useState<Prefs>(readPrefs);
  const set = useCallback((id: string, patch: { tone?: Tone; hidden?: boolean }) => {
    setPrefs((p) => {
      const next = { ...p, [id]: { ...p[id], ...patch } };
      localStorage.setItem(PREF_KEY, JSON.stringify(next));
      return next;
    });
  }, []);
  return [prefs, set];
}

/** 没选过颜色的订阅按登记顺序轮流取色。 */
export const toneOf = (prefs: Prefs, subs: Source[], id: string): Tone => prefs[id]?.tone ?? TONES[Math.max(0, subs.findIndex((s) => s.id === id)) % TONES.length];

/** 处理方式为"只上日历"的来源就是订阅的日历。 */
export function useSubscriptions(api: ApiClient): { subs: Source[]; reload: () => void } {
  const [subs, setSubs] = useState<Source[]>([]);
  const reload = useCallback(() => {
    api.get<{ sources?: Source[] }>("/sources").then(
      (r) => setSubs((r.sources ?? []).filter((s) => s.handling_mode === "calendar_only")),
      () => setSubs([]), // 读不到订阅不挡日历本身
    );
  }, [api]);
  useEffect(reload, [reload]);
  return { subs, reload };
}

type T = (typeof strings)["zh"];

function status(t: T, s: Source): { text: string; bad: boolean } {
  if (!s.enabled) return { text: t.subOff, bad: false };
  if ((s.stats?.consecutive_failures ?? 0) > 0) return { text: t.subFailing, bad: true };
  const at = ago(s.stats?.last_success_at);
  return { text: at ? t.subSynced(at) : t.subNever, bad: false };
}

/** 侧栏：迷你月历、日历列表（事项与各个订阅）、订阅新日历。 */
export function Sidebar({ api, date, days, today, subs, prefs, setPref, reload, onPick }: {
  api: ApiClient;
  date: string;
  days: string[];
  today: string;
  subs: Source[];
  prefs: Prefs;
  setPref: (id: string, patch: { tone?: Tone; hidden?: boolean }) => void;
  reload: () => void;
  onPick: (date: string) => void;
}) {
  const t = useT(strings);
  const nav = useNavigate();
  const [adding, setAdding] = useState(false);
  const refresh = async (s: Source) => {
    try {
      await api.post(`/sources/${encodeURIComponent(s.id)}/pull`);
      toast(t.refreshing(s.name));
      setTimeout(reload, 3000); // 拉取在后台跑；过一会儿重读一次，之后页面回到前台时照常重读
    } catch (e) {
      toastError(e);
    }
  };
  return (
    <aside className="cal-side" aria-label={t.sideLabel}>
      <MiniMonth date={date} days={days} today={today} onPick={onPick} />
      <section className="cal-cals" aria-labelledby="cal-cals-h">
        <h2 id="cal-cals-h">{t.calendars}</h2>
        <ul>
          <li className="cal-cal tone-items">
            <span className="cal-cal-name"><span className="cal-swatch" aria-hidden="true" /><span className="line-1">{t.itemsCal}</span></span>
          </li>
          {subs.map((s) => {
            const tone = toneOf(prefs, subs, s.id);
            const st = status(t, s);
            return (
              <li key={s.id} className={"cal-cal tone-" + tone}>
                <label className="cal-cal-name">
                  <input type="checkbox" checked={!prefs[s.id]?.hidden} onChange={(e) => setPref(s.id, { hidden: !e.target.checked })} />
                  <span className="cal-swatch" aria-hidden="true" />
                  <span className="line-1">{s.name}</span>
                </label>
                <span data-row-actions className="cal-cal-acts">
                <button type="button" aria-label={t.refreshOne(s.name)} title={t.refresh} disabled={!s.enabled} onClick={() => void refresh(s)}>↻</button>
                <Menu trigger={<><Icon.More /><span className="sr-only">{t.subMenu(s.name)}</span></>} label={t.subMenu(s.name)} items={[
                  ...TONES.map((x) => ({ label: (x === tone ? "✓ " : "   ") + t.tones[x], onSelect: () => setPref(s.id, { tone: x }) })),
                  { label: t.manage, onSelect: () => nav("/sources") },
                ]} />
                </span>
                <span className={"cal-cal-meta line-1" + (st.bad ? " is-bad" : "")} title={st.bad ? s.stats?.last_error : undefined}>{st.text}</span>
              </li>
            );
          })}
        </ul>
        <button type="button" className="quiet cal-add-sub" onClick={() => setAdding(true)}>+ {t.subscribe}</button>
        {subs.length === 0 && <p className="cal-side-note">{t.subscribeHint}</p>}
      </section>
      {adding && <AddCalendar api={api} onCancel={() => setAdding(false)} onDone={(name) => { setAdding(false); toast(t.subscribed(name)); reload(); setTimeout(reload, 3000); }} />}
    </aside>
  );
}

/** 迷你月历：自己翻月，点一天跳到那天；当前范围内的日子加底色，今天描圈。 */
function MiniMonth({ date, days, today, onPick }: { date: string; days: string[]; today: string; onPick: (d: string) => void }) {
  const t = useT(strings);
  const [month, setMonth] = useState(date.slice(0, 7));
  useEffect(() => setMonth(date.slice(0, 7)), [date]);
  const step = (dir: 1 | -1) => {
    const [y, m] = month.split("-").map(Number);
    const d = new Date(Date.UTC(y, m - 1 + dir, 1));
    setMonth(d.toISOString().slice(0, 7));
  };
  const first = monday(month + "-01");
  const cells = Array.from({ length: 42 }, (_, i) => addDays(first, i));
  const [y, m] = month.split("-").map(Number);
  return (
    <section className="cal-mini" aria-label={t.miniLabel}>
      <div className="cal-mini-head">
        <strong>{t.monthTitle(y, m)}</strong>
        <span>
          <button type="button" className="quiet" aria-label={t.prevMonth} onClick={() => step(-1)}>‹</button>
          <button type="button" className="quiet" aria-label={t.nextMonth} onClick={() => step(1)}>›</button>
        </span>
      </div>
      <div className="cal-mini-grid">
        {t.weekdays.map((w) => <span key={w} className="cal-mini-wd" aria-hidden="true">{w.slice(0, 1)}</span>)}
        {cells.map((d) => (
          <button key={d} type="button" className={["bare", d.slice(0, 7) !== month && "is-other", d === today && "is-today", days.includes(d) && "is-sel"].filter(Boolean).join(" ")}
            aria-label={d} aria-current={d === today ? "date" : undefined} onClick={() => onPick(d)}>
            {Number(d.slice(8))}
          </button>
        ))}
      </div>
    </section>
  );
}

const URL_RE = /^(https?|webcals?):\/\/[^\s/]+/i;
const EVERY: [string, string][] = [["15m", "15m"], ["1h", "1h"], ["6h", "6h"], ["24h", "24h"]];

/**
 * 订阅一个日历：登记成停用的 ics-source 来源，设为"只上日历"后再启用并立即拉一次——先停用再启用，免得改处理方式之前
 * 定时拉取就把事件送进常规处理。登记属于"接入来源"，Web 上要求近期输过口令，请求时会自动弹出口令框。
 */
function AddCalendar({ api, onCancel, onDone }: { api: ApiClient; onCancel: () => void; onDone: (name: string) => void }) {
  const t = useT(strings);
  const [url, setUrl] = useState("");
  const [name, setName] = useState("");
  const [every, setEvery] = useState("1h");
  const [error, setError] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const submit = async () => {
    const u = url.trim();
    if (!URL_RE.test(u)) {
      setError(new Error(t.badUrl));
      return;
    }
    const label = name.trim() || (() => {
      try {
        return new URL(u.replace(/^webcals?:/i, "https:")).hostname;
      } catch {
        return t.defaultName;
      }
    })();
    setBusy(true);
    setError(null);
    const rnd = Array.from(crypto.getRandomValues(new Uint8Array(5)), (b) => b.toString(16).padStart(2, "0")).join("");
    const id = "src_cal_" + rnd;
    const path = `/sources/${encodeURIComponent(id)}`;
    try {
      await api.post("/sources", { id, name: label.slice(0, 40), type: "pull", command: "ics-source", source_type: "calendar", schedule: every, timeout: 60,
        enabled: false, config: { url: u } });
      await api.patch(path, { handling_mode: "calendar_only" });
      await api.patch(path, { enabled: true });
      await api.post(path + "/pull").catch(() => undefined); // 立即拉一次；失败了定时拉取照样会来
      onDone(label);
    } catch (e) {
      setError(e);
      setBusy(false);
    }
  };
  return (
    // 挂到页面的 main 上：侧栏是吸顶的，会自成一层，对话框留在里面会被日历格盖住；仍在 main 里，按钮照常是全站的样式。
    createPortal(<ConfirmDialog role="dialog" title={t.addTitle} action={busy ? t.adding : t.subscribe} onCancel={onCancel} onConfirm={() => !busy && void submit()}>
      <form className="cal-add-form" onSubmit={(e) => { e.preventDefault(); if (!busy) void submit(); }}>
        <p className="sub">{t.addWhy}</p>
        <label>
          {t.addUrl}
          <input type="url" inputMode="url" autoComplete="off" spellCheck={false} placeholder="webcal://…" value={url} onChange={(e) => setUrl(e.target.value)} />
        </label>
        <label>
          {t.addName}
          <input value={name} maxLength={40} placeholder={t.addNameHint} onChange={(e) => setName(e.target.value)} />
        </label>
        <label>
          {t.addEvery}
          <select value={every} onChange={(e) => setEvery(e.target.value)}>
            {EVERY.map(([v]) => <option key={v} value={v}>{t.every[v]}</option>)}
          </select>
        </label>
        <p className="sub">{t.addPrivacy}</p>
        {error != null && <ErrorNote error={error} />}
      </form>
    </ConfirmDialog>, document.querySelector("main.cal") ?? document.body)
  );
}
