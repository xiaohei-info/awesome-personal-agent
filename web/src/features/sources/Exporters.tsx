import { useState } from "react";
import { toast } from "../../app/ui";
import { useSession } from "../../app/session";
import { useLang, useT } from "../../app/i18n";
import { ErrorNote } from "../../app/errors";
import { useRaw } from "../../app/raw";
import { strings } from "./strings";
import { period, type Exporter } from "./shared";

// 一键开启对话回看（§9.3）：已确认的 Agent 声明了对话导出器、还没开启的，在来源列表上面各给一行。
// 开不开由本人点；登记什么命令、多久读一次由服务端按声明定，这里只把它们摆出来。开启后它就是来源列表里的普通一行。
export function Exporters({ exporters, onDone }: { exporters: Exporter[]; onDone: () => void }) {
  const t = useT(strings);
  const pending = exporters.filter((x) => !x.source);
  if (pending.length === 0) return null;
  return (
    <section role="region" aria-label={t.exportersTitle} className="panel">
      <h3>{t.exportersTitle}</h3>
      <p className="sub">{t.exportersLede}</p>
      <ul className="rows">
        {pending.map((x) => <Row key={x.harness} x={x} onDone={onDone} />)}
      </ul>
    </section>
  );
}

function Row({ x, onDone }: { x: Exporter; onDone: () => void }) {
  const t = useT(strings);
  const lang = useLang();
  const raw = useRaw();
  const { api } = useSession();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const name = (x.name ?? x.agent)[lang]; // 与服务端登记的来源名同一兜底：没写导出器名就用声明的名字
  const p = period(x.schedule);
  const enable = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.post("/sources/conversation-export", { harness: x.harness });
    } catch (e) {
      setError(e);
      return;
    } finally {
      setBusy(false);
    }
    toast(t.exportEnabled(name));
    onDone();
  };
  return (
    <li aria-label={name}>
      <strong>{name}</strong>
      {raw && <code className="raw-id">{x.source_id}</code>}{" "}
      <span className="sub">{p ? t.every(p.n, t.units[p.unit]) : x.schedule}</span>{" "}
      <code>{x.command}</code>
      {x.description && <p className="sub">{x.description[lang]}</p>}
      <div className="ops" role="group">
        <button className="primary" disabled={busy} onClick={() => void enable()}>{t.exportEnable}</button>
      </div>
      {error !== null && <ErrorNote error={error} />}
    </li>
  );
}
