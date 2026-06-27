import { useCallback, useEffect, useRef, useState } from "react";
import type { Balance, ChartData, HoldingValue, NetWorthSummary } from "../lib/types";
import {
  deleteBalance,
  deleteHolding,
  getChart,
  getNetWorth,
  takeSnapshot,
  upsertBalance,
  upsertHolding,
} from "../lib/api";
import { SectionHeader } from "./SectionHeader";
import { Sparkline } from "./Sparkline";
import { Select } from "./Select";

// Dedicated NET WORTH tab: a hero total with the 30-day delta and sparkline, a
// staleness banner, and three editable panels (Invested holdings, Liquid cash,
// Liabilities). All money figures come pre-formatted from the server (integer
// cents); the UI never does money math itself.
export function NetWorthView({ csrf }: { csrf?: string }) {
  const [nw, setNw] = useState<NetWorthSummary | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [snapping, setSnapping] = useState(false);

  const reload = useCallback(() => {
    getNetWorth()
      .then(setNw)
      .catch((e) => setErr(String(e.message)));
  }, []);

  useEffect(() => {
    reload();
  }, [reload]);

  async function snapshot() {
    if (!csrf) return;
    setSnapping(true);
    try {
      await takeSnapshot(csrf);
      reload();
    } finally {
      setSnapping(false);
    }
  }

  if (err) return <div className="view-single fatal">net worth error: {err}</div>;
  if (!nw) return <div className="view-single loading">loading...</div>;

  const cash = nw.balances.filter((b) => b.kind === "cash");
  const liabilities = nw.balances.filter((b) => b.kind === "liability");

  return (
    <div className="nw-view">
      <section className="card nw-hero">
        <div className="card-top">
          <SectionHeader index={5} label="NET WORTH" />
          <button className="btn" type="button" disabled={!csrf || snapping} onClick={snapshot}>
            {snapping ? "Saving..." : "Take snapshot"}
          </button>
        </div>

        <div className="nw-total nw-total-lg">{nw.total}</div>
        <div className={"nw-delta " + (nw.deltaPositive ? "pos" : "neg")}>
          {nw.delta30d}
          <span className="nw-delta-period"> · 30 days</span>
        </div>

        <Sparkline data={nw.spark} />

        {nw.stale && (
          <div className="nw-nudge">
            Update balances — last updated {nw.staleDays} day{nw.staleDays === 1 ? "" : "s"} ago
          </div>
        )}

        <div className="nw-breakdown">
          <Figure label="Invested" value={nw.invested} />
          <Figure label="Liquid" value={nw.liquid} />
          <Figure label="Liabilities" value={nw.liabilities} />
        </div>
        {nw.lastUpdated && (
          <div className="card-note">Last snapshot {nw.lastUpdated.slice(0, 10)}</div>
        )}
      </section>

      <div className="nw-panels">
        <HoldingsPanel holdings={nw.holdings} equityLive={nw.equityLive} csrf={csrf} reload={reload} />
        <BalancesPanel title="Liquid" kind="cash" balances={cash} csrf={csrf} reload={reload} />
        <BalancesPanel title="Liabilities" kind="liability" balances={liabilities} csrf={csrf} reload={reload} />
      </div>
    </div>
  );
}

function Figure({ label, value }: { label: string; value: string }) {
  return (
    <div className="nw-figure">
      <div className="metric-label">{label}</div>
      <div className="nw-figure-val">{value}</div>
    </div>
  );
}

// --- Holdings panel ---

type HoldingForm = { id?: number; ticker: string; qty: string; type: "equity" | "crypto"; label: string };
const blankHolding: HoldingForm = { ticker: "", qty: "", type: "equity", label: "" };

function HoldingsPanel({
  holdings,
  equityLive,
  csrf,
  reload,
}: {
  holdings: HoldingValue[];
  equityLive: boolean;
  csrf?: string;
  reload: () => void;
}) {
  const [form, setForm] = useState<HoldingForm>(blankHolding);
  const [open, setOpen] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [expanded, setExpanded] = useState<number | null>(null);

  function edit(h: HoldingValue) {
    setForm({ id: h.id, ticker: h.ticker, qty: h.qty, type: h.type, label: h.label });
    setOpen(true);
    setErr(null);
  }

  async function save() {
    if (!csrf || !form.ticker.trim() || !form.qty.trim()) return;
    setBusy(true);
    setErr(null);
    try {
      await upsertHolding(csrf, form);
      setForm(blankHolding);
      setOpen(false);
      reload();
    } catch (e) {
      setErr(String((e as Error).message));
    } finally {
      setBusy(false);
    }
  }

  async function remove(id: number) {
    if (!csrf) return;
    await deleteHolding(csrf, id);
    reload();
  }

  return (
    <section className="card nw-panel">
      <div className="card-top">
        <SectionHeader index={1} label="INVESTED" />
        <span className="pill">{holdings.length}</span>
      </div>

      {holdings.length === 0 ? (
        <div className="card-line">No holdings yet.</div>
      ) : (
        <div className="nw-rows">
          {holdings.map((h) => (
            <div className="nw-holding" key={h.id}>
              <div className="nw-row" onClick={() => setExpanded(expanded === h.id ? null : h.id)}>
                <span className="nw-row-main">
                  <span className="nw-ticker">{h.ticker.toUpperCase()}</span>
                  <span className="nw-row-sub">
                    {h.qty} {h.type === "crypto" ? "units" : "sh"} &middot; {h.priced ? h.price : "—"}
                    {h.hasDayChange && (
                      <span className={"nw-day-change " + (h.dayChangePos ? "pos" : "neg")}>
                        {" "}{h.dayChange} ({h.dayChangePct})
                      </span>
                    )}
                  </span>
                </span>
                <span className={"nw-row-val" + (h.priced ? "" : " muted")}>{h.value}</span>
                <span className="nw-row-actions">
                  <button
                    className="icon-btn"
                    type="button"
                    title="Edit"
                    onClick={(e) => { e.stopPropagation(); edit(h); }}
                  >
                    &#x270E;
                  </button>
                  <button
                    className="icon-btn neg"
                    type="button"
                    title="Delete"
                    onClick={(e) => { e.stopPropagation(); remove(h.id); }}
                  >
                    &#x2715;
                  </button>
                </span>
              </div>
              {expanded === h.id && <IntraChart ticker={h.ticker} type={h.type} />}
            </div>
          ))}
        </div>
      )}

      {!equityLive && <div className="card-note">No equity price key — equities show "—".</div>}

      <div className="card-actions">
        <button
          className={"btn" + (open ? " ghost" : "")}
          type="button"
          onClick={() => {
            setOpen((v) => !v);
            setForm(blankHolding);
            setErr(null);
          }}
        >
          {open ? "Cancel" : "Add holding"}
        </button>
      </div>

      {open && (
        <div className="form">
          <input
            className="input"
            placeholder={form.type === "crypto" ? "Symbol (e.g. BTC) or CoinGecko id" : "Ticker (e.g. AAPL)"}
            value={form.ticker}
            onChange={(e) => setForm({ ...form, ticker: e.target.value })}
          />
          <input
            className="input"
            placeholder="Quantity (e.g. 10 or 0.5)"
            value={form.qty}
            onChange={(e) => setForm({ ...form, qty: e.target.value })}
          />
          <Select
            ariaLabel="Holding type"
            value={form.type}
            onChange={(v) => setForm({ ...form, type: v as "equity" | "crypto" })}
            options={[
              { value: "equity", label: "Equity" },
              { value: "crypto", label: "Crypto" },
            ]}
          />
          <input
            className="input"
            placeholder="Label (optional)"
            value={form.label}
            onChange={(e) => setForm({ ...form, label: e.target.value })}
          />
          {err && <div className="form-err">{err}</div>}
          <button
            className="btn"
            type="button"
            disabled={busy || !form.ticker.trim() || !form.qty.trim()}
            onClick={save}
          >
            {busy ? "Saving..." : form.id ? "Update holding" : "Save holding"}
          </button>
        </div>
      )}
    </section>
  );
}

// IntraChart fetches and renders a 1-day intraday SVG polyline for a single holding.
function IntraChart({ ticker, type }: { ticker: string; type: "equity" | "crypto" }) {
  const [data, setData] = useState<ChartData | null>(null);
  const [loading, setLoading] = useState(true);
  const fetchedRef = useRef(false);

  useEffect(() => {
    if (fetchedRef.current) return;
    fetchedRef.current = true;
    getChart(ticker, type)
      .then(setData)
      .catch(() => setData({ points: [], stale: true, noData: true }))
      .finally(() => setLoading(false));
  }, [ticker, type]);

  if (loading) return <div className="nw-intra intra-loading">loading chart...</div>;
  if (!data || data.noData || data.points.length < 2)
    return <div className="nw-intra intra-empty">Market closed / no data</div>;

  const pts = data.points;
  const prices = pts.map((p) => p.price);
  const minP = Math.min(...prices);
  const maxP = Math.max(...prices);
  const range = maxP - minP || 1;
  const W = 400;
  const H = 80;
  const xs = pts.map((_, i) => (i / (pts.length - 1)) * W);
  const ys = pts.map((p) => H - ((p.price - minP) / range) * H);
  const polyPoints = xs.map((x, i) => x.toFixed(1) + "," + ys[i].toFixed(1)).join(" ");
  const up = pts[pts.length - 1].price >= pts[0].price;
  const minFmt = "$" + (minP / 100).toFixed(2);
  const maxFmt = "$" + (maxP / 100).toFixed(2);

  return (
    <div className="nw-intra">
      {data.stale && <span className="intra-stale">stale</span>}
      <svg
        className="intra-svg"
        viewBox={"0 0 " + W + " " + H}
        preserveAspectRatio="none"
        aria-hidden="true"
      >
        <polyline
          className={"intra-line " + (up ? "up" : "down")}
          points={polyPoints}
        />
      </svg>
      <div className="intra-range">
        <span>{minFmt}</span>
        <span>{maxFmt}</span>
      </div>
    </div>
  );
}

// --- Balances panel (cash or liability) ---

type BalanceForm = { id?: number; label: string; amount: string };
const blankBalance: BalanceForm = { label: "", amount: "" };

function BalancesPanel({
  title,
  kind,
  balances,
  csrf,
  reload,
}: {
  title: string;
  kind: "cash" | "liability";
  balances: Balance[];
  csrf?: string;
  reload: () => void;
}) {
  const [form, setForm] = useState<BalanceForm>(blankBalance);
  const [open, setOpen] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  function edit(b: Balance) {
    setForm({ id: b.id, label: b.label, amount: b.amount });
    setOpen(true);
    setErr(null);
  }

  async function save() {
    if (!csrf || !form.label.trim() || !form.amount.trim()) return;
    setBusy(true);
    setErr(null);
    try {
      await upsertBalance(csrf, { ...form, kind });
      setForm(blankBalance);
      setOpen(false);
      reload();
    } catch (e) {
      setErr(String((e as Error).message));
    } finally {
      setBusy(false);
    }
  }

  async function remove(id: number) {
    if (!csrf) return;
    await deleteBalance(csrf, id);
    reload();
  }

  return (
    <section className="card nw-panel">
      <div className="card-top">
        <SectionHeader index={kind === "cash" ? 2 : 3} label={title.toUpperCase()} />
        <span className="pill">{balances.length}</span>
      </div>

      {balances.length === 0 ? (
        <div className="card-line">Nothing here yet.</div>
      ) : (
        <div className="nw-rows">
          {balances.map((b) => (
            <div className="nw-row" key={b.id}>
              <span className="nw-row-main">
                <span className="nw-ticker">{b.label}</span>
              </span>
              <span className={"nw-row-val" + (kind === "liability" ? " neg" : "")}>{b.amount}</span>
              <span className="nw-row-actions">
                <button className="icon-btn" type="button" title="Edit" onClick={() => edit(b)}>
                  &#x270E;
                </button>
                <button className="icon-btn neg" type="button" title="Delete" onClick={() => remove(b.id)}>
                  &#x2715;
                </button>
              </span>
            </div>
          ))}
        </div>
      )}

      <div className="card-actions">
        <button
          className={"btn" + (open ? " ghost" : "")}
          type="button"
          onClick={() => {
            setOpen((v) => !v);
            setForm(blankBalance);
            setErr(null);
          }}
        >
          {open ? "Cancel" : (kind === "cash" ? "Add cash" : "Add liability")}
        </button>
      </div>

      {open && (
        <div className="form">
          <input
            className="input"
            placeholder={kind === "cash" ? "Label (e.g. Checking)" : "Label (e.g. Credit card)"}
            value={form.label}
            onChange={(e) => setForm({ ...form, label: e.target.value })}
          />
          <input
            className="input"
            placeholder="Amount (e.g. 1000.00)"
            value={form.amount}
            onChange={(e) => setForm({ ...form, amount: e.target.value })}
          />
          {err && <div className="form-err">{err}</div>}
          <button
            className="btn"
            type="button"
            disabled={busy || !form.label.trim() || !form.amount.trim()}
            onClick={save}
          >
            {busy ? "Saving..." : form.id ? "Update" : "Save"}
          </button>
        </div>
      )}
    </section>
  );
}
