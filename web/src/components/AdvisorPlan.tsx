import { useCallback, useEffect, useState, type ReactNode } from "react";
import { deletePlanRow, getPlan, savePlanRow, type Plan, type PlanAccount } from "../lib/api";

// AdvisorPlan edits the inputs the advisor's snapshot is built from that Nexus
// can't learn on its own: what each account is for (and whether it's off
// limits), income, goals, and target allocations.

const TYPES = ["cash", "brokerage", "retirement", "crypto", "credit", "loan"];
const TAX = ["taxable", "roth", "tax_deferred", "hsa", "529"];
const FREQ = ["weekly", "biweekly", "semimonthly", "monthly", "yearly", "once"];

const dollars = (cents: number) => (cents / 100).toFixed(2);
const money = (cents: number) =>
  "$" + (cents / 100).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 });

type Kind = "income" | "goals" | "targets";

export function AdvisorPlan({ csrf }: { csrf?: string }) {
  const [plan, setPlan] = useState<Plan | null>(null);
  const [err, setErr] = useState<string | null>(null);

  const load = useCallback(() => {
    getPlan()
      .then((p) => {
        setPlan(p);
        setErr(null);
      })
      .catch((e) => setErr(String(e.message)));
  }, []);
  useEffect(load, [load]);

  const save = async (kind: Kind | "accounts", row: object) => {
    if (!csrf) return false;
    try {
      await savePlanRow(csrf, kind, row);
      load();
      return true;
    } catch (e) {
      setErr(String((e as Error).message));
      return false;
    }
  };
  const del = async (kind: Kind, id: number) => {
    if (!csrf || !confirm("Delete this row?")) return;
    await deletePlanRow(csrf, kind, id).catch((e) => setErr(String(e.message)));
    load();
  };

  if (!plan) return <div className="adv-panel">{err ? <div className="adv-err">{err}</div> : <p className="adv-dim">Loading…</p>}</div>;
  const acctName = (ref: string) => plan.accounts.find((a) => a.ref === ref)?.name ?? (ref ? "(gone)" : "Portfolio");

  return (
    <div className="adv-panel">
      {err && <div className="adv-err">{err}</div>}

      <section className="adv-group">
        <h4 className="adv-h">ACCOUNTS</h4>
        <p className="adv-dim">
          Earmarked accounts are short-term money the advisor will never tell you to invest. Type and tax are detected
          from Plaid; override them here if they're wrong.
        </p>
        <div className="adv-table adv-accts">
          <div className="adv-tr adv-th">
            <span>ACCOUNT</span>
            <span>BALANCE</span>
            <span>TYPE</span>
            <span>TAX</span>
            <span>PURPOSE</span>
            <span>EARMARKED</span>
          </div>
          {plan.accounts.map((a) => (
            <AccountRow key={a.ref} a={a} onSave={(l) => save("accounts", l)} />
          ))}
        </div>
      </section>

      <Section
        title="INCOME"
        note={`${plan.incomeSummary.monthlyTotal}/mo · ${plan.incomeSummary.annualTotal}/yr`}
        rows={plan.income.map((i) => ({
          id: i.id,
          main: `${i.source} · ${money(i.amountCents)} ${i.frequency}`,
          sub: [i.startDate && `from ${i.startDate}`, i.endDate && `until ${i.endDate}`, i.notes].filter(Boolean).join(" · "),
        }))}
        onDelete={(id) => del("income", id)}
        form={(id, done) => {
          const i = plan.income.find((x) => x.id === id);
          return (
            <RowForm
              fields={{
                source: i?.source ?? "",
                amount: i ? dollars(i.amountCents) : "",
                frequency: i?.frequency ?? "biweekly",
                startDate: i?.startDate ?? "",
                endDate: i?.endDate ?? "",
                notes: i?.notes ?? "",
              }}
              render={(f, set) => (
                <>
                  <input className="input" placeholder="Source (e.g. TA job)" value={f.source} onChange={(e) => set("source", e.target.value)} />
                  <input className="input adv-w-num" placeholder="Amount" inputMode="decimal" value={f.amount} onChange={(e) => set("amount", e.target.value)} />
                  <select className="input adv-w-sel" value={f.frequency} onChange={(e) => set("frequency", e.target.value)}>
                    {FREQ.map((x) => (
                      <option key={x}>{x}</option>
                    ))}
                  </select>
                  <input className="input adv-w-date" type="date" title="Start" value={f.startDate} onChange={(e) => set("startDate", e.target.value)} />
                  <input className="input adv-w-date" type="date" title="End" value={f.endDate} onChange={(e) => set("endDate", e.target.value)} />
                  <input className="input" placeholder="Notes" value={f.notes} onChange={(e) => set("notes", e.target.value)} />
                </>
              )}
              onSave={async (f) => (await save("income", { id, ...f })) && done()}
              onCancel={done}
            />
          );
        }}
      />

      <Section
        title="GOALS"
        rows={plan.goals.map((g) => {
          const st = plan.goalStatus.find((s) => s.id === g.id);
          return {
            id: g.id,
            main: `P${g.priority} · ${g.name} · ${st?.current ?? "—"} of ${money(g.targetCents)}${g.targetDate ? ` by ${g.targetDate}` : ""}`,
            sub: [
              st && `${st.progressPct}% funded`,
              st?.neededPerMonth && `${st.neededPerMonth}/mo needed`,
              g.accountRef && `linked: ${acctName(g.accountRef)}`,
              g.notes,
            ]
              .filter(Boolean)
              .join(" · "),
            flag: st && !st.onTrack ? "OFF TRACK" : undefined,
          };
        })}
        onDelete={(id) => del("goals", id)}
        form={(id, done) => {
          const g = plan.goals.find((x) => x.id === id);
          return (
            <RowForm
              fields={{
                name: g?.name ?? "",
                target: g ? dollars(g.targetCents) : "",
                targetDate: g?.targetDate ?? "",
                accountRef: g?.accountRef ?? "",
                priority: String(g?.priority ?? 2),
                current: g?.currentCents != null ? dollars(g.currentCents) : "",
                notes: g?.notes ?? "",
              }}
              render={(f, set) => (
                <>
                  <input className="input" placeholder="Goal (e.g. Austria trip)" value={f.name} onChange={(e) => set("name", e.target.value)} />
                  <input className="input adv-w-num" placeholder="Target $" inputMode="decimal" value={f.target} onChange={(e) => set("target", e.target.value)} />
                  <input className="input adv-w-date" type="date" value={f.targetDate} onChange={(e) => set("targetDate", e.target.value)} />
                  <select className="input adv-w-sel" value={f.accountRef} onChange={(e) => set("accountRef", e.target.value)}>
                    <option value="">no linked account</option>
                    {plan.accounts.map((a) => (
                      <option key={a.ref} value={a.ref}>
                        {a.name}
                      </option>
                    ))}
                  </select>
                  <select className="input adv-w-pri" value={f.priority} onChange={(e) => set("priority", e.target.value)}>
                    <option value="1">P1</option>
                    <option value="2">P2</option>
                    <option value="3">P3</option>
                  </select>
                  <input
                    className="input adv-w-num"
                    placeholder="Saved so far"
                    title="Override the linked balance, e.g. Roth contributions this year"
                    inputMode="decimal"
                    value={f.current}
                    onChange={(e) => set("current", e.target.value)}
                  />
                  <input className="input" placeholder="Notes" value={f.notes} onChange={(e) => set("notes", e.target.value)} />
                </>
              )}
              onSave={async (f) => (await save("goals", { id, ...f, priority: Number(f.priority) })) && done()}
              onCancel={done}
            />
          );
        }}
      />

      <Section
        title="TARGET ALLOCATIONS"
        note="a ticker (VXUS) or an asset class, as % of one account or the whole portfolio"
        rows={plan.targets.map((t) => {
          const d = plan.drift.find((x) => x.key === t.key && x.accountRef === t.accountRef);
          return {
            id: t.id,
            main: `${acctName(t.accountRef)} · ${t.key} → ${t.targetBp / 100}%`,
            sub: d ? `now ${d.currentPct}% (${d.driftPts > 0 ? "+" : ""}${d.driftPts} pts) · to target: ${d.dollarsToTarget}` : "",
            flag: d && Math.abs(d.driftPts) >= 5 ? "DRIFT" : undefined,
          };
        })}
        onDelete={(id) => del("targets", id)}
        form={(id, done) => {
          const t = plan.targets.find((x) => x.id === id);
          return (
            <RowForm
              fields={{ accountRef: t?.accountRef ?? "", key: t?.key ?? "", targetPct: t ? String(t.targetBp / 100) : "" }}
              render={(f, set) => (
                <>
                  <select className="input adv-w-sel" value={f.accountRef} onChange={(e) => set("accountRef", e.target.value)}>
                    <option value="">Whole portfolio</option>
                    {plan.accounts
                      .filter((a) => ["brokerage", "retirement", "crypto"].includes(a.type))
                      .map((a) => (
                        <option key={a.ref} value={a.ref}>
                          {a.name}
                        </option>
                      ))}
                  </select>
                  <input className="input" list="adv-classes" placeholder="Ticker or asset class" value={f.key} onChange={(e) => set("key", e.target.value)} />
                  <datalist id="adv-classes">
                    {plan.assetClasses.map((c) => (
                      <option key={c} value={c} />
                    ))}
                  </datalist>
                  <input className="input adv-w-num" placeholder="Target %" inputMode="decimal" value={f.targetPct} onChange={(e) => set("targetPct", e.target.value)} />
                </>
              )}
              onSave={async (f) => (await save("targets", { id, ...f })) && done()}
              onCancel={done}
            />
          );
        }}
      />
    </div>
  );
}

function AccountRow({ a, onSave }: { a: PlanAccount; onSave: (label: PlanAccount["label"]) => void }) {
  const [purpose, setPurpose] = useState(a.label.purpose);
  useEffect(() => setPurpose(a.label.purpose), [a.label.purpose]);
  const set = (patch: Partial<PlanAccount["label"]>) => onSave({ ...a.label, ref: a.ref, purpose, ...patch });
  return (
    <div className="adv-tr">
      <span>
        {a.name}
        {a.institution && <span className="adv-dim"> · {a.institution}</span>}
      </span>
      <span className="adv-num">{a.balance}</span>
      <select className="input" value={a.label.accountType} onChange={(e) => set({ accountType: e.target.value })}>
        <option value="">{a.label.accountType ? "auto" : `auto (${a.type})`}</option>
        {TYPES.map((t) => (
          <option key={t}>{t}</option>
        ))}
      </select>
      <select
        className="input"
        value={a.label.taxTreatment}
        onChange={(e) => set({ taxTreatment: e.target.value })}
        disabled={a.type === "credit" || a.type === "loan"}
      >
        <option value="">{a.label.taxTreatment || !a.taxTreatment ? "auto" : `auto (${a.taxTreatment})`}</option>
        {TAX.map((t) => (
          <option key={t}>{t}</option>
        ))}
      </select>
      <input
        className="input"
        placeholder="What it's for"
        value={purpose}
        onChange={(e) => setPurpose(e.target.value)}
        onBlur={() => purpose !== a.label.purpose && set({ purpose })}
      />
      <input type="checkbox" checked={a.label.earmarked} onChange={(e) => set({ earmarked: e.target.checked })} aria-label="Earmarked" />
    </div>
  );
}

type Row = { id: number; main: string; sub?: string; flag?: string };

// Section is a list of rows plus one add/edit form (editing loads a row into it).
function Section({
  title,
  note,
  rows,
  onDelete,
  form,
}: {
  title: string;
  note?: string;
  rows: Row[];
  onDelete: (id: number) => void;
  form: (id: number, done: () => void) => ReactNode;
}) {
  const [editing, setEditing] = useState<number | null>(null); // 0 = new row
  const done = () => setEditing(null);
  return (
    <section className="adv-group">
      <div className="adv-group-head">
        <h4 className="adv-h">{title}</h4>
        {note && <span className="adv-dim">{note}</span>}
        <button type="button" className="btn ghost sm" onClick={() => setEditing(0)}>
          + ADD
        </button>
      </div>
      {editing === 0 && form(0, done)}
      {rows.length === 0 && editing !== 0 && <p className="adv-dim">None yet.</p>}
      {rows.map((r) =>
        editing === r.id ? (
          <div key={r.id}>{form(r.id, done)}</div>
        ) : (
          <div key={r.id} className="adv-fact">
            <div className="adv-fact-body">
              <div>
                {r.main} {r.flag && <span className="adv-pill warn">{r.flag}</span>}
              </div>
              {r.sub && <div className="adv-dim">{r.sub}</div>}
            </div>
            <div className="adv-row-actions">
              <button type="button" className="btn ghost sm" onClick={() => setEditing(r.id)}>
                EDIT
              </button>
              <button type="button" className="btn ghost sm danger" onClick={() => onDelete(r.id)}>
                DELETE
              </button>
            </div>
          </div>
        ),
      )}
    </section>
  );
}

function RowForm<F extends Record<string, string>>({
  fields,
  render,
  onSave,
  onCancel,
}: {
  fields: F;
  render: (f: F, set: (k: keyof F, v: string) => void) => ReactNode;
  onSave: (f: F) => void;
  onCancel: () => void;
}) {
  const [f, setF] = useState(fields);
  const set = (k: keyof F, v: string) => setF((p) => ({ ...p, [k]: v }));
  return (
    <div className="adv-form-row wrap">
      {render(f, set)}
      <button type="button" className="btn sm" onClick={() => onSave(f)}>
        SAVE
      </button>
      <button type="button" className="btn ghost sm" onClick={onCancel}>
        CANCEL
      </button>
    </div>
  );
}
