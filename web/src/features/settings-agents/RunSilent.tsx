import { useT } from "../../app/i18n";
import { Card, reject, useDraft, type Doc, type Save } from "../../app/policy-cards";
import { strings } from "./strings";

// Silence warning threshold shared by all background runs (§13.6): highlights runs on Running when no new
// activity is reported for longer than this duration. Stored in seconds (run_silent_after_sec), edited in minutes (5–240, default 15).
export const DEFAULT_SILENT_MINUTES = 15;
export const MIN_SILENT_MINUTES = 5;
export const MAX_SILENT_MINUTES = 240;

function formatMinutes(sec: number): string {
  return String(Math.round((sec / 60) * 100) / 100);
}

export function RunSilentCard({ doc, save }: { doc: Doc; save: Save }) {
  const t = useT(strings);
  const stored = typeof doc.run_silent_after_sec === "number" && doc.run_silent_after_sec > 0
    ? doc.run_silent_after_sec
    : DEFAULT_SILENT_MINUTES * 60;
  const [val, setVal, dirty] = useDraft(doc.run_silent_after_sec, () => formatMinutes(stored));
  const isDefault = Number(val) === DEFAULT_SILENT_MINUTES;

  const onSave = () => {
    const trimmed = val.trim();
    const minutes = Number(trimmed);
    if (!trimmed || !Number.isFinite(minutes) || minutes < MIN_SILENT_MINUTES || minutes > MAX_SILENT_MINUTES) {
      return reject(t.runSilentBad);
    }
    return save("policy", { run_silent_after_sec: Math.round(minutes * 60) });
  };

  return (
    <Card title={t.runSilent} hint={t.runSilentHint} dirty={dirty} onSave={onSave} id="run-silent-after">
      <div className="row">
        <label>
          {t.runSilent}
          <input
            type="number"
            min={MIN_SILENT_MINUTES}
            max={MAX_SILENT_MINUTES}
            step="any"
            value={val}
            onChange={(e) => setVal(e.target.value)}
          />
          <span>{t.runSilentUnit}</span>
        </label>
        {isDefault
          ? <span className="badge ok">{t.runTimeoutDefault}</span>
          : <button type="button" data-save onClick={() => setVal(String(DEFAULT_SILENT_MINUTES))}>{t.runTimeoutRestore}</button>}
      </div>
      <p className="sub">{t.runSilentNote}</p>
    </Card>
  );
}
