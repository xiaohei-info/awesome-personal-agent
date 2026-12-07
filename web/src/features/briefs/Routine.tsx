import { useEffect, useState, type FormEvent } from "react";
import { useSession } from "../../app/session";
import { useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { EntityPick } from "../../app/names";
import { PERM } from "../../app/ids";
import { Pick, useLabel } from "../../app/values";
import { Go } from "../../app/page";
import { DAYS, browserZone, parseCron, toCron, type Days } from "./schedule";
import { ExecutorPick, executorName, type ExecutorView } from "../executors/ExecutorPick";
import { strings } from "./strings";

// 例行任务实例（routine 包，§13.5）：POST /v1/instances {pack:"routine", project?, params}；修改走 PATCH /v1/instances/{id} {project, params}
// （instance.update：params 整体替换，project 给了就改，空串表示不归项目；只有定时变了才重排）。
// params 的形状以 packs/routine/pack.yaml 的 instance_params 为准（schedule、mode 必填；title、instruction、access、output 可选），
// 服务端按它校验；任务说明在「到点运行」时由本页要求填写。
export const MODES = ["run", "create_item"] as const;
export const OUTPUTS = ["item", "item_and_material"] as const;
type Mode = (typeof MODES)[number];
type Output = (typeof OUTPUTS)[number];

export interface Instance { id: string; pack: string; agent_ready?: boolean; agent_reason?: string; project?: string; params: { executor?: string; schedule?: string; projects?: string[]; mode?: string; title?: string; instruction?: string; access?: string; output?: string }; enabled: boolean }

const ROUTINE_RULE = "routine/clock_rules/scheduled-routine";

/** 到点会用哪个执行者（与拉起同一口径的预览），以及它所属 Agent 权限卡上的工具档（GET /agents/{agent}/limits）。id 是所属 Agent；remote 表示它不在 APA 主机上。 */
interface HostCap { host: string; id: string; cap: string; remote: boolean }
function useHostCap(executor: string): HostCap | null {
  const { api } = useSession();
  const [v, setV] = useState<HostCap | null>(null);
  useEffect(() => {
    let active = true;
    setV(null);
    const q = new URLSearchParams({ runner: "task", rule: ROUTINE_RULE, schedule: executor, cross_host: "true" });
    api.get<ExecutorView>("/executors?" + q).then(async (view) => {
      const e = view.executors.find((x) => x.id === view.selected?.executor);
      const id = e?.harness ?? "";
      const cap = id ? await api.get<{ card: { tool: string } }>("/agents/" + encodeURIComponent(id) + "/limits").then((l) => l.card.tool, () => "read") : "read";
      if (active) setV({ host: e ? executorName(e) : view.selected?.executor ?? "", id, cap, remote: !!e?.remote });
    }, () => {});
    return () => { active = false; };
  }, [api, executor]);
  return v;
}

/** 新建（无 edit）或修改一个实例；修改时按实例预填，调用方用 key 换实例。 */
export function RoutineForm({ edit, onDone, onCancel }: { edit?: Instance; onDone: (i: Instance) => void; onCancel?: () => void }) {
  const t = useT(strings);
  const label = useLabel();
  const { api } = useSession();
  const [agent, setAgent] = useState(edit?.params.executor ?? "");
  const host = useHostCap(agent);
  const p = edit?.params ?? {};
  const cron = p.schedule ? parseCron(p.schedule) : null;
  const [mode, setMode] = useState<Mode>((p.mode as Mode) ?? "create_item");
  const [title, setTitle] = useState(p.title ?? "");
  const [instruction, setInstruction] = useState(p.instruction ?? "");
  const [days, setDays] = useState<Days>(cron?.days ?? "1");
  const [time, setTime] = useState(cron?.time ?? "09:00");
  // 修改时定时没动过就原样带回，原来的时区不丢。
  // shortcut: 本页读不回的定时（CLI 写的复杂 cron）预填成默认的「每周一 09:00」，不动就不改；需要时加「直接写定时」。
  const [timed, setTimed] = useState(false);
  const [project, setProject] = useState(edit?.project ?? "");
  const [access, setAccess] = useState(p.access ?? "read");
  const [output, setOutput] = useState<Output>((p.output as Output) ?? "item");
  const [error, setError] = useState<unknown>(null);
  const run = mode === "run";
  const over = run && host && PERM.indexOf(access as (typeof PERM)[number]) > PERM.indexOf(host.cap as (typeof PERM)[number]);
  // An executor not on the APA host cannot hand a material back: "also save as notes" would be refused when due (§13.6),
  // so the form stops here instead of saving a schedule that cannot run.
  const remoteMaterial = run && output === "item_and_material" && !!host?.remote;

  async function create(e: FormEvent) {
    e.preventDefault();
    if (run && !instruction.trim()) return setError(new Error(t.needInstruction));
    if (remoteMaterial) return;
    try {
      const params = {
        schedule: edit?.params.schedule && !timed ? edit.params.schedule : toCron(days, time, cron?.zone ?? browserZone()),
        mode,
        ...(title.trim() ? { title: title.trim() } : {}),
        ...(run && agent ? { executor: agent } : {}),
        ...(run ? { instruction: instruction.trim(), access, output } : {}),
      };
      if (edit) return onDone(await api.patch<Instance>(`/instances/${encodeURIComponent(edit.id)}`, { project, params }));
      onDone(await api.post<Instance>("/instances", { pack: "routine", ...(project ? { project } : {}), params }));
      setTitle("");
      setInstruction("");
      setError(null);
    } catch (err) {
      setError(err);
    }
  }

  return (
    <form className="panel" aria-label={edit ? t.routineEdit : t.routineNew} onSubmit={(e) => void create(e)}>
      <fieldset className="seg-radio" role="radiogroup" aria-label={t.routineMode}>
        <legend>{t.routineMode}</legend>
        {MODES.map((m) => (
          <label key={m}>
            <input type="radio" name="routine-mode" value={m} checked={mode === m} onChange={() => setMode(m)} />
            {t.modes[m]}
          </label>
        ))}
      </fieldset>
      <label>{t.routineTitle}<input value={title} onChange={(e) => setTitle(e.target.value)} placeholder={t.titlePlaceholder} /></label>
      {run && <label>{t.instruction}<textarea value={instruction} onChange={(e) => setInstruction(e.target.value)} /></label>}
      <fieldset>
        <legend>{t.schedule}</legend>
        <select aria-label={t.routineDays} value={days} onChange={(e) => (setDays(e.target.value as Days), setTimed(true))}>
          {DAYS.map((d) => <option key={d} value={d}>{t.days[d]}</option>)}
        </select>
        <input type="time" aria-label={t.routineTime} value={time} onChange={(e) => (setTime(e.target.value), setTimed(true))} />
      </fieldset>
      <label>{t.routineProject}<EntityPick kind="project" value={project} onChange={setProject} empty={t.noProject} /></label>
      {run && (
        <>
          <ExecutorPick runner="task" value={agent} onChange={setAgent} rule={ROUTINE_RULE} crossHost />
          <label>{t.access}<Pick k="perm" value={access} onChange={setAccess} ids={[...PERM]} /></label>
          {/* 权限上限只在执行者所属 Agent 的权限卡里改（界面设计 §4）；这里只读，超出时说清楚并给去改的落点。 */}
          {host?.host && <p className="sub">{t.capOf(host.host, label("perm", host.cap))}</p>}
          {host && !host.host && <p className="sub">{t.noHost} <Go to="/executors#roles">{t.setHost}</Go></p>}
          {over && host && <p className="sub">{t.overCapOf(host.host, label("perm", host.cap))} <Go to={"/settings/agents/" + encodeURIComponent(host.id)}>{t.raiseCap}</Go></p>}
          <label>{t.output}
            <select value={output} onChange={(e) => setOutput(e.target.value as Output)}>
              {OUTPUTS.map((o) => <option key={o} value={o}>{t.outputs[o]}</option>)}
            </select>
          </label>
          {remoteMaterial && host && <p className="sub">{t.remoteNoMaterial(host.host)}</p>}
        </>
      )}
      <button type="submit" disabled={remoteMaterial}>{edit ? t.save : t.routineCreate}</button>{onCancel && <> <button type="button" onClick={onCancel}>{t.cancel}</button></>}
      {error != null && <ErrorNote error={error} />}
    </form>
  );
}
