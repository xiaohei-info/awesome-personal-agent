import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useT } from "../../app/i18n";
import { useFaultSay, type Fault } from "../../app/notice";
import { useSession } from "../../app/session";
import { strings } from "./strings";

// 这件事最近一次 Agent 运行没跑起来时的一句话（运行故障是事件，不是问题，§6.4）：出了什么事、结果没落账、下一步。
// 判定（是否故障、什么类别）都在服务端的 Run.fault；成功、在途或没有类别码的不显示。
// last: the item's last Agent run when the page already read it (the item detail shares one read); left out, the
// note reads it itself.
export function LastRunNote({ item, last }: { item: string; last?: { id: string; fault?: Fault } | null }) {
  const t = useT(strings);
  const { api } = useSession();
  const say = useFaultSay();
  const [own, setOwn] = useState<{ fault: Fault | null; run: string }>({ fault: null, run: "" });
  const shared = last !== undefined;
  const fault = shared ? last?.fault ?? null : own.fault;
  const run = shared ? last?.id ?? "" : own.run;
  useEffect(() => {
    if (shared) return;
    let live = true;
    api.get<{ runs: { id: string; state: string; fault?: Fault }[] }>("/runs?category=task,background&limit=1&target=" + encodeURIComponent(item)).then(
      (r) => { if (live) setOwn({ fault: r.runs[0]?.fault ?? null, run: r.runs[0]?.id ?? "" }); },
      () => live && setOwn({ fault: null, run: "" }),
    );
    return () => { live = false; };
  }, [api, item, shared]);
  const f = say(fault);
  if (!f) return null;
  if (fault?.code === "timeout") {
    return (
      <p role="note" className="panel">
        <strong>{t.runTimeout(f.say)}</strong> {t.timeoutKept} {f.next} <Link to={"/runs/" + encodeURIComponent(run)}>{t.seeRun}</Link>
      </p>
    );
  }
  return (
    <p role="note" className="panel">
      <strong>{t.runFault(f.say)}</strong> {t.notRecorded} {f.next} <Link to={"/runs/" + encodeURIComponent(run)}>{t.seeRun}</Link>
    </p>
  );
}
