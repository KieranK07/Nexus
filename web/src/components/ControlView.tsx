import { useCallback, useEffect, useState } from "react";
import {
  addTarget,
  deleteTarget,
  listTargets,
  runAction,
  type ControlTarget,
} from "../lib/api";

// ControlView is the process/service control panel: every target is a shell
// command set Nexus polls (exit 0 = up) plus optional start/stop. The owner adds
// a command, Nexus monitors it, and the status dot says up or down at a glance.
export function ControlView({ csrf }: { csrf?: string }) {
  const [targets, setTargets] = useState<ControlTarget[]>([]);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState<number | null>(null);
  const [out, setOut] = useState<Record<number, string>>({});
  const [adding, setAdding] = useState(false);

  const reload = useCallback(() => {
    listTargets()
      .then((r) => {
        setTargets(r.targets || []);
        setErr(null);
      })
      .catch((e) => setErr(String(e.message)));
  }, []);

  // Poll so the status dots stay live without a manual refresh.
  useEffect(() => {
    reload();
    const id = setInterval(reload, 15000);
    return () => clearInterval(id);
  }, [reload]);

  const act = async (id: number, action: "check" | "start" | "stop") => {
    if (!csrf) return;
    setBusy(id);
    try {
      const r = await runAction(csrf, id, action);
      setOut((p) => ({ ...p, [id]: r.output || (r.ok ? "(ok)" : `exit ${r.exitCode}`) }));
      reload();
    } catch (e) {
      setOut((p) => ({ ...p, [id]: String((e as Error).message) }));
    } finally {
      setBusy(null);
    }
  };

  const remove = async (id: number, name: string) => {
    if (!csrf || !confirm(`Delete target “${name}”?`)) return;
    try {
      await deleteTarget(csrf, id);
      reload();
    } catch (e) {
      setErr(String((e as Error).message));
    }
  };

  return (
    <div className="view-wrap ctrl">
      <div className="ctrl-head">
        <h2 className="card-title">Processes &amp; services</h2>
        <button type="button" className="btn" onClick={() => setAdding((a) => !a)}>
          {adding ? "Close" : "+ Add target"}
        </button>
      </div>

      {adding && <AddForm csrf={csrf} onAdded={() => { setAdding(false); reload(); }} />}

      {err && <div className="ctrl-err">{err}</div>}

      <div className="ctrl-list">
        {targets.length === 0 && !err ? (
          <p className="card-line">No targets yet. Add a command above to monitor it.</p>
        ) : (
          targets.map((t) => (
            <section key={t.id} className="ctrl-row card">
              <div className="ctrl-row-top">
                <span className={`ctrl-dot ${!t.hasResult ? "unknown" : t.up ? "up" : "down"}`} />
                <span className="ctrl-name">{t.name}</span>
                <span className="ctrl-state">
                  {!t.hasResult ? "checking…" : t.up ? "UP" : "DOWN"}
                  {t.checkedAt && <span className="ctrl-when"> · {shortTime(t.checkedAt)}</span>}
                </span>
                <div className="ctrl-actions">
                  <button type="button" className="btn ghost sm" disabled={busy === t.id || !t.checkCmd} onClick={() => act(t.id, "check")}>
                    Check
                  </button>
                  <button type="button" className="btn ghost sm" disabled={busy === t.id || !t.startCmd} onClick={() => act(t.id, "start")}>
                    Start
                  </button>
                  <button type="button" className="btn ghost sm" disabled={busy === t.id || !t.stopCmd} onClick={() => act(t.id, "stop")}>
                    Stop
                  </button>
                  <button type="button" className="btn ghost sm danger" onClick={() => remove(t.id, t.name)}>
                    ✕
                  </button>
                </div>
              </div>
              {(out[t.id] ?? t.lastOutput) && (
                <pre className="ctrl-out">{out[t.id] ?? t.lastOutput}</pre>
              )}
            </section>
          ))
        )}
      </div>
    </div>
  );
}

function AddForm({ csrf, onAdded }: { csrf?: string; onAdded: () => void }) {
  const [f, setF] = useState({ name: "", checkCmd: "", startCmd: "", stopCmd: "" });
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<string | null>(null);
  const set = (k: keyof typeof f, v: string) => setF((p) => ({ ...p, [k]: v }));

  const submit = async () => {
    if (!csrf || !f.name.trim()) return;
    setBusy(true);
    setNote(null);
    try {
      await addTarget(csrf, f);
      onAdded();
    } catch (e) {
      setNote(String((e as Error).message));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="card ctrl-add">
      <input className="input" placeholder="Name (e.g. Plex container)" value={f.name} onChange={(e) => set("name", e.target.value)} />
      <input className="input mono" placeholder="Check command — exit 0 means up" value={f.checkCmd} onChange={(e) => set("checkCmd", e.target.value)} />
      <input className="input mono" placeholder="Start command (optional)" value={f.startCmd} onChange={(e) => set("startCmd", e.target.value)} />
      <input className="input mono" placeholder="Stop command (optional)" value={f.stopCmd} onChange={(e) => set("stopCmd", e.target.value)} />
      <div className="ctrl-add-actions">
        <button type="button" className="btn" disabled={busy || !f.name.trim()} onClick={submit}>
          Add
        </button>
        <span className="card-note">PowerShell. Use exit codes for the check; e.g. <code>docker info; exit $LASTEXITCODE</code></span>
        {note && <span className="ctrl-err">{note}</span>}
      </div>
    </section>
  );
}

function shortTime(raw: string): string {
  const d = new Date(raw);
  if (isNaN(d.getTime())) return "";
  return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}
