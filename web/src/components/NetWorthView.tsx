import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import type { Balance, ChartData, ChartPoint, HoldingValue, NetWorthSummary, PlaidStatus } from "../lib/types";
import {
  createPlaidLinkToken,
  deleteBalance,
  deleteHolding,
  getChart,
  getHistory,
  getNetWorth,
  plaidExchange,
  plaidRemove,
  plaidSync,
  upsertBalance,
  upsertHolding,
  type NWRange,
} from "../lib/api";
import { SectionHeader } from "./SectionHeader";
import { Select } from "./Select";

const RANGES: { k: NWRange; label: string; days: number }[] = [
  { k: "1d", label: "1D", days: 1 },
  { k: "1w", label: "1W", days: 7 },
  { k: "1m", label: "1M", days: 31 },
  { k: "3m", label: "3M", days: 92 },
  { k: "1y", label: "1Y", days: 365 },
  { k: "5y", label: "5Y", days: 1825 },
];

// Dedicated NET WORTH tab: a hero (total + 30-day delta + sparkline + an
// assets/liabilities allocation bar) over a unified grid of cards — stock cards
// with lazy per-ticker trend lines and account cards for balances. All money
// figures are pre-formatted server-side (integer cents); the UI never does
// money math (allocation-bar widths are layout %, not currency).
export function NetWorthView({ csrf }: { csrf?: string }) {
  const [nw, setNw] = useState<NetWorthSummary | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [syncing, setSyncing] = useState(false);
  const [range, setRange] = useState<NWRange>("1m");

  const reload = useCallback(() => {
    getNetWorth()
      .then(setNw)
      .catch((e) => setErr(String(e.message)));
  }, []);

  useEffect(() => {
    reload();
  }, [reload]);

  async function syncNow() {
    if (!csrf) return;
    setSyncing(true);
    try {
      await plaidSync(csrf);
      reload();
    } finally {
      setSyncing(false);
    }
  }

  if (err) return <div className="view-single fatal">net worth error: {err}</div>;
  if (!nw) return <div className="view-single loading">loading...</div>;

  const cash = nw.balances.filter((b) => b.kind === "cash");
  const liabilities = nw.balances.filter((b) => b.kind === "liability");
  const connected = nw.plaid.connected;
  // Flatten every brokerage position across linked accounts into stock cards.
  const plaidStocks = connected
    ? nw.plaid.accounts.flatMap((a) => (a.holdings ?? []).map((h) => ({ h, account: a })))
    : [];

  return (
    <div className="nw-view">
      <section className="card nw-hero">
        <div className="card-top">
          <SectionHeader label="NET WORTH" />
          {connected && (
            <button
              className="nw-sync"
              type="button"
              disabled={!csrf || syncing}
              onClick={syncNow}
              title="Refresh balances from your banks"
            >
              {syncing ? "Syncing…" : "Sync"}
            </button>
          )}
        </div>

        <div className="nw-total nw-total-lg">
          <Scramble text={nw.total} />
        </div>
        {nw.hasDelta && (
          <div className={"nw-delta " + (nw.deltaPositive ? "pos" : "neg")}>
            {nw.delta30d}
            <span className="nw-delta-period"> · 30 days</span>
          </div>
        )}

        <HistoryChart range={range} onRange={setRange} />

        <AllocationBar nw={nw} />

        {nw.stale && (
          <div className="nw-nudge">
            Update balances — last updated {nw.staleDays} day{nw.staleDays === 1 ? "" : "s"} ago
          </div>
        )}
        {nw.lastUpdated && (
          <div className="card-note">Last snapshot {nw.lastUpdated.slice(0, 10)}</div>
        )}
      </section>

      {connected ? (
        <>
          {plaidStocks.length > 0 && (
            <CardSection label="INVESTMENTS" count={plaidStocks.length} carousel>
              {plaidStocks.map(({ h, account }, i) => (
                <StockCard
                  key={h.ticker + i}
                  ticker={h.ticker}
                  name={h.name}
                  price={h.price}
                  value={h.value}
                  subLeft={account.name}
                  chartType="equity"
                  range={range}
                  hasChange={h.hasChange}
                  changePct={h.changePct}
                  changePos={h.changePos}
                />
              ))}
            </CardSection>
          )}
          <CardSection label="ACCOUNTS" count={nw.plaid.accounts.length}>
            {nw.plaid.accounts.map((a) => (
              <AccountCard
                key={a.id}
                institution={a.institution}
                name={a.name}
                mask={a.mask}
                balance={a.balance}
                kind={a.kind}
                invested={!!a.holdings && a.holdings.length > 0}
              />
            ))}
          </CardSection>
        </>
      ) : (
        <>
          <HoldingsSection holdings={nw.holdings} equityLive={nw.equityLive} range={range} csrf={csrf} reload={reload} />
          <BalancesSection title="CASH" kind="cash" balances={cash} csrf={csrf} reload={reload} />
          <BalancesSection title="LIABILITIES" kind="liability" balances={liabilities} csrf={csrf} reload={reload} />
        </>
      )}

      <PlaidPanel p={nw.plaid} csrf={csrf} reload={reload} />
    </div>
  );
}

// AllocationBar shows how the total splits across assets (Invested + Liquid),
// with liabilities called out separately. Widths are % of total assets — pure
// layout, computed from the *Cents fields the server already sends.
function AllocationBar({ nw }: { nw: NetWorthSummary }) {
  const assets = nw.investedCents + nw.liquidCents;
  const invPct = assets > 0 ? (nw.investedCents / assets) * 100 : 0;
  const liqPct = assets > 0 ? (nw.liquidCents / assets) * 100 : 0;
  return (
    <div className="nw-alloc">
      <div className="alloc-bar" aria-hidden="true">
        <span className="alloc-seg inv" style={{ width: invPct + "%" }} />
        <span className="alloc-seg liq" style={{ width: liqPct + "%" }} />
      </div>
      <div className="alloc-legend">
        <span className="alloc-item">
          <span className="alloc-dot inv" /> Invested <b>{nw.invested}</b>
        </span>
        <span className="alloc-item">
          <span className="alloc-dot liq" /> Liquid <b>{nw.liquid}</b>
        </span>
        <span className="alloc-item">
          <span className="alloc-dot liab" /> Liabilities <b className="neg">{nw.liabilities}</b>
        </span>
      </div>
    </div>
  );
}

// buildPath turns a price series into an SVG line + filled-area path over a
// WxH viewBox (rendered with preserveAspectRatio="none").
function buildPath(prices: number[], W: number, H: number): { line: string; area: string; up: boolean } {
  const min = Math.min(...prices);
  const max = Math.max(...prices);
  const span = max - min || 1;
  const xs = prices.map((_, i) => (i / (prices.length - 1)) * W);
  const ys = prices.map((p) => H - ((p - min) / span) * H);
  const line = xs.map((x, i) => (i ? "L" : "M") + x.toFixed(2) + " " + ys[i].toFixed(2)).join(" ");
  return { line, area: line + ` L ${W} ${H} L 0 ${H} Z`, up: prices[prices.length - 1] >= prices[0] };
}

function fmtMoney(cents: number): string {
  return "$" + (cents / 100).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 });
}
function fmtWhen(t: number, intraday: boolean): string {
  const d = new Date(t * 1000);
  return intraday
    ? d.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" })
    : d.toLocaleDateString(undefined, { month: "short", day: "numeric", year: "numeric" });
}

// CrosshairChart draws an area line and, on hover, a vertical cursor + dot +
// tooltip showing the exact time and value at the pointer. Shared by the hero
// graph and the card trend lines. Values are cents; formatted client-side.
function CrosshairChart({ points, intraday }: { points: ChartPoint[]; intraday: boolean }) {
  const [hi, setHi] = useState<number | null>(null);
  const ref = useRef<HTMLDivElement>(null);

  const prices = points.map((p) => p.price);
  const min = Math.min(...prices);
  const max = Math.max(...prices);
  const span = max - min || 1;
  const { line, area, up } = buildPath(prices, 100, 100);
  const cls = up ? "up" : "down";

  const onMove = (e: React.MouseEvent) => {
    const el = ref.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    const f = (e.clientX - rect.left) / rect.width;
    setHi(Math.max(0, Math.min(points.length - 1, Math.round(f * (points.length - 1)))));
  };

  const f = hi != null ? hi / (points.length - 1) : 0;
  const yf = hi != null ? 1 - (points[hi].price - min) / span : 0;
  const tipLeft = Math.min(92, Math.max(8, f * 100));

  return (
    <div className="chart-wrap" ref={ref} onMouseMove={onMove} onMouseLeave={() => setHi(null)}>
      <svg className="chart-svg" viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
        <path className={"sc-trend-area " + cls} d={area} />
        <path className={"sc-trend-line " + cls} d={line} pathLength={1} />
      </svg>
      {hi != null && (
        <>
          <div className="chart-cursor" style={{ left: f * 100 + "%" }} />
          <div className={"chart-dot " + cls} style={{ left: f * 100 + "%", top: yf * 100 + "%" }} />
          <div className="chart-tip" style={{ left: tipLeft + "%" }}>
            <span className="chart-tip-val">{fmtMoney(points[hi].price)}</span>
            <span className="chart-tip-when">{fmtWhen(points[hi].t, intraday)}</span>
          </div>
        </>
      )}
    </div>
  );
}

// HistoryChart is the hero net-worth graph with a D/W/M/3M/Y/5Y range selector.
// Each range refetches the server-reconstructed series (real historical prices,
// holdings zeroed before their buy date).
function HistoryChart({ range, onRange }: { range: NWRange; onRange: (r: NWRange) => void }) {
  const [pts, setPts] = useState<ChartPoint[] | null>(null);
  // Days of history actually available (from the server's earliest account date).
  // Ranges reaching further back than this are redundant and get hidden.
  const [availDays, setAvailDays] = useState<number | null>(null);

  useEffect(() => {
    let cancelled = false;
    setPts(null);
    getHistory(range)
      .then(({ points, earliest }) => {
        if (cancelled) return;
        setPts(points);
        if (earliest) {
          const days = (Date.now() - new Date(earliest + "T00:00:00Z").getTime()) / 86400000;
          setAvailDays(days);
        }
      })
      .catch(() => !cancelled && setPts([]));
    return () => {
      cancelled = true;
    };
  }, [range]);

  // Show a range if it's the first, or the previous (smaller) range doesn't
  // already cover all available history — hiding the redundant longer buttons.
  const ranges = RANGES.filter(
    (_, i) => availDays === null || i === 0 || RANGES[i - 1].days < availDays,
  );

  const hasLine = (pts?.length ?? 0) >= 2;

  return (
    <div className="nw-hist">
      <div className="nw-hist-chart">
        {hasLine ? (
          <CrosshairChart points={pts!} intraday={range === "1d"} />
        ) : (
          <div className="nw-hist-empty">{pts === null ? "Loading…" : "No history for this range"}</div>
        )}
      </div>
      <div className="nw-range" role="tablist" aria-label="History range">
        {ranges.map((r) => (
          <button
            key={r.k}
            type="button"
            role="tab"
            aria-selected={range === r.k}
            className={"nw-range-btn" + (range === r.k ? " active" : "")}
            onClick={() => onRange(r.k)}
          >
            {r.label}
          </button>
        ))}
      </div>
    </div>
  );
}

// CardSection is a labelled band with a responsive card grid — or, with
// `carousel`, a single horizontal-scroll row (used for the stock cards). `lead`
// is full-width content shown above the cards (add-form, empty/notice rows) so it
// doesn't get swept into the carousel.
function CardSection({
  label,
  count,
  children,
  action,
  carousel,
  lead,
}: {
  label: string;
  count?: number;
  children: ReactNode;
  action?: ReactNode;
  carousel?: boolean;
  lead?: ReactNode;
}) {
  return (
    <section className="nw-section">
      <div className="nw-section-head">
        <SectionHeader label={label} />
        {count !== undefined && <span className="pill">{count}</span>}
        <span className="nw-section-spacer" />
        {action}
      </div>
      {lead}
      <div className={"nw-cards" + (carousel ? " nw-carousel" : "")}>{children}</div>
    </section>
  );
}

// Scramble renders server-formatted text with a brief digit-decrypt animation:
// digits spin as random numerals and lock in left-to-right. Display-only — the
// final frame is exactly the server string, so no client money math.
function Scramble({ text }: { text: string }) {
  const [out, setOut] = useState(text);
  useEffect(() => {
    if (matchMedia("(prefers-reduced-motion: reduce)").matches) {
      setOut(text);
      return;
    }
    let frame = 0;
    const frames = 16;
    const id = setInterval(() => {
      frame++;
      const lock = Math.ceil((frame / frames) * text.length);
      setOut(
        text
          .split("")
          .map((c, i) => (i < lock || !/\d/.test(c) ? c : String(Math.floor(Math.random() * 10))))
          .join(""),
      );
      if (lock >= text.length) clearInterval(id);
    }, 45);
    return () => clearInterval(id);
  }, [text]);
  return <>{out}</>;
}

// --- Cards ---------------------------------------------------------------

// StockCard: a position with ticker, price, day change, a lazily-loaded intraday
// trend line, and its quantity + value. Colored by day direction.
function StockCard({
  ticker,
  name,
  price,
  value,
  subLeft,
  chartType,
  range,
  hasChange,
  changePct,
  changePos,
  muted,
  editable,
  onEdit,
  onDelete,
}: {
  ticker: string;
  name?: string;
  price: string;
  value: string;
  subLeft?: string;
  chartType: "equity" | "crypto";
  range: NWRange;
  hasChange?: boolean;
  changePct?: string;
  changePos?: boolean;
  muted?: boolean;
  editable?: boolean;
  onEdit?: () => void;
  onDelete?: () => void;
}) {
  const dir = hasChange ? (changePos ? "up" : "down") : "flat";
  return (
    <div className={"nw-card stock-card " + dir}>
      <div className="sc-top">
        <span className="sc-ticker">{ticker.toUpperCase()}</span>
        {hasChange && (
          <span className={"sc-chg " + dir}>
            {changePos ? "▲" : "▼"} {changePct}
          </span>
        )}
      </div>
      {name && <span className="sc-name">{name}</span>}
      <span className={"sc-price" + (muted ? " muted" : "")}>{price}</span>
      <TrendChart ticker={ticker} type={chartType} range={range} />
      <div className="sc-foot">
        <span className="sc-sub">{subLeft}</span>
        <span className={"sc-val" + (muted ? " muted" : "")}>{value}</span>
      </div>
      {editable && (
        <span className="nw-card-actions">
          <button className="icon-btn" type="button" title="Edit" onClick={onEdit}>
            &#x270E;
          </button>
          <button className="icon-btn neg" type="button" title="Delete" onClick={onDelete}>
            &#x2715;
          </button>
        </span>
      )}
    </div>
  );
}

// AccountCard: a balance card (checking, savings, credit) — institution, name,
// mask, and balance. Liabilities read red. No trend (no per-account history).
function AccountCard({
  institution,
  name,
  mask,
  balance,
  kind,
  invested,
  editable,
  onEdit,
  onDelete,
}: {
  institution?: string;
  name: string;
  mask?: string;
  balance: string;
  kind: "cash" | "liability";
  invested?: boolean;
  editable?: boolean;
  onEdit?: () => void;
  onDelete?: () => void;
}) {
  const badge = kind === "liability" ? "CREDIT" : invested ? "BROKERAGE" : "CASH";
  return (
    <div className={"nw-card acct-card " + kind}>
      <div className="ac-top">
        <span className="ac-inst">{institution || " "}</span>
        <span className={"ac-badge " + kind}>{badge}</span>
      </div>
      <span className="ac-name">{name}</span>
      {mask && <span className="ac-mask">••{mask}</span>}
      <span className={"ac-bal" + (kind === "liability" ? " neg" : "")}>{balance}</span>
      {editable && (
        <span className="nw-card-actions">
          <button className="icon-btn" type="button" title="Edit" onClick={onEdit}>
            &#x270E;
          </button>
          <button className="icon-btn neg" type="button" title="Delete" onClick={onDelete}>
            &#x2715;
          </button>
        </span>
      )}
    </div>
  );
}

// TrendChart draws a card's price line over the selected range. It fetches only
// once the card scrolls into view (IntersectionObserver, so a big grid isn't N
// requests at once) and refetches when the range changes. Equity uses daily
// historical closes (Stooq) for ranges > 1d, so a line shows even off-hours.
function TrendChart({ ticker, type, range }: { ticker: string; type: "equity" | "crypto"; range: NWRange }) {
  const ref = useRef<HTMLDivElement>(null);
  const [visible, setVisible] = useState(false);
  const [data, setData] = useState<ChartData | null>(null);
  const [state, setState] = useState<"idle" | "loading" | "done">("idle");

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          setVisible(true);
          io.disconnect();
        }
      },
      { rootMargin: "150px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, []);

  useEffect(() => {
    if (!visible) return;
    let cancelled = false;
    setState("loading");
    setData(null);
    getChart(ticker, type, range)
      .then((d) => !cancelled && setData(d))
      .catch(() => !cancelled && setData({ points: [], stale: true, noData: true }))
      .finally(() => !cancelled && setState("done"));
    return () => {
      cancelled = true;
    };
  }, [visible, ticker, type, range]);

  const pts = data?.points ?? [];

  return (
    <div className="sc-trend" ref={ref}>
      {pts.length >= 2 ? (
        <CrosshairChart points={pts} intraday={range === "1d"} />
      ) : (
        <div className={"sc-trend-empty" + (state === "loading" ? " loading" : "")} />
      )}
    </div>
  );
}

// --- Plaid linked accounts panel (link / status / config) ----------------

interface PlaidLinkHandler {
  open: () => void;
  exit: () => void;
}
interface PlaidGlobal {
  create: (opts: {
    token: string;
    onSuccess: (publicToken: string, metadata: { institution?: { name?: string } }) => void;
    onExit?: () => void;
  }) => PlaidLinkHandler;
}
declare global {
  interface Window {
    Plaid?: PlaidGlobal;
  }
}

const PLAID_LINK_SRC = "https://cdn.plaid.com/link/v2/stable/link-initialize.js";

// loadPlaidLink injects the Link script once and resolves with the global.
function loadPlaidLink(): Promise<PlaidGlobal> {
  return new Promise((resolve, reject) => {
    if (window.Plaid) return resolve(window.Plaid);
    const existing = document.querySelector<HTMLScriptElement>(`script[src="${PLAID_LINK_SRC}"]`);
    const onload = () =>
      window.Plaid ? resolve(window.Plaid) : reject(new Error("Plaid Link failed to load"));
    if (existing) {
      existing.addEventListener("load", onload);
      existing.addEventListener("error", () => reject(new Error("Plaid Link failed to load")));
      return;
    }
    const s = document.createElement("script");
    s.src = PLAID_LINK_SRC;
    s.async = true;
    s.onload = onload;
    s.onerror = () => reject(new Error("Plaid Link failed to load"));
    document.head.appendChild(s);
  });
}

// Plaid is the free bank-aggregation path. This panel now only holds the link
// button, sync status, and config help — the accounts themselves render as
// cards above.
function PlaidPanel({ p, csrf, reload }: { p: PlaidStatus; csrf?: string; reload: () => void }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  async function run(fn: () => Promise<void>) {
    if (!csrf) return;
    setBusy(true);
    setErr(null);
    try {
      await fn();
      reload();
    } catch (e) {
      setErr(String((e as Error).message));
    } finally {
      setBusy(false);
    }
  }

  async function link() {
    if (!csrf) return;
    setErr(null);
    setBusy(true);
    try {
      const [Plaid, linkToken] = await Promise.all([loadPlaidLink(), createPlaidLinkToken(csrf)]);
      const handler = Plaid.create({
        token: linkToken,
        onSuccess: (publicToken, metadata) => {
          void run(() =>
            plaidExchange(csrf!, { publicToken, institution: metadata.institution?.name ?? "" }),
          );
        },
      });
      handler.open();
    } catch (e) {
      setErr(String((e as Error).message));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="card nw-panel nw-linked">
      <div className="card-top">
        <SectionHeader label="LINKED BANKS" />
        {p.connected ? (
          <span className="pill pos">SYNCED</span>
        ) : (
          <span className="pill">{p.enabled ? "NOT LINKED" : "NOT CONFIGURED"}</span>
        )}
      </div>

      {!p.enabled ? (
        <div className="card-line">
          Free automatic balance sync via{" "}
          <a href="https://plaid.com" target="_blank" rel="noreferrer">
            <code>Plaid</code>
          </a>{" "}
          (free Trial plan — up to 10 banks). Sign up at{" "}
          <a href="https://dashboard.plaid.com/signup" target="_blank" rel="noreferrer">
            dashboard.plaid.com
          </a>
          , then set <code>PLAID_CLIENT_ID</code>, <code>PLAID_SECRET</code> and{" "}
          <code>PLAID_ENV</code> in <code>.env</code> to enable linking here.
        </div>
      ) : (
        <>
          {!p.connected && (
            <div className="card-line">
              Link a bank to sync balances automatically ({p.environment} mode).
            </div>
          )}
          {p.lastError && <div className="nw-nudge">Last sync error: {p.lastError}</div>}
          {p.items.map((it) => (
            <div className="nw-item-row" key={it.id}>
              <span className="nw-item-name">{it.institution || "Linked bank"}</span>
              {it.lastError && <span className="nw-item-err">{it.lastError}</span>}
              <button
                className="btn ghost danger"
                type="button"
                disabled={busy || !csrf}
                onClick={() => {
                  // Unlinking drops the item and its accounts/holdings (FK
                  // cascade) but deliberately keeps nw_snapshots: those are
                  // unattributed historical totals, and the step-down in net
                  // worth after removing a bank is the truth, not a gap.
                  if (!confirm(`Unlink ${it.institution || "this bank"}? Balances stop syncing and its accounts are removed. History is kept.`)) return;
                  void run(() => plaidRemove(csrf!, it.id));
                }}
              >
                UNLINK
              </button>
            </div>
          ))}
          <div className="card-actions">
            <button className="btn" type="button" disabled={busy || !csrf} onClick={link}>
              {busy ? "Working..." : p.connected ? "Link another bank" : "Link a bank"}
            </button>
          </div>
          {p.lastSyncAt && (
            <div className="card-note">Last sync {p.lastSyncAt.slice(0, 16).replace("T", " ")}</div>
          )}
          {err && <div className="form-err">{err}</div>}
        </>
      )}
    </section>
  );
}

// --- Holdings (manual mode): editable stock cards ------------------------

type HoldingForm = { id?: number; ticker: string; qty: string; type: "equity" | "crypto"; label: string };
const blankHolding: HoldingForm = { ticker: "", qty: "", type: "equity", label: "" };

function HoldingsSection({
  holdings,
  equityLive,
  range,
  csrf,
  reload,
}: {
  holdings: HoldingValue[];
  equityLive: boolean;
  range: NWRange;
  csrf?: string;
  reload: () => void;
}) {
  const [form, setForm] = useState<HoldingForm>(blankHolding);
  const [open, setOpen] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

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

  const addBtn = (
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
  );

  const lead = (
    <>
      {open && (
        <div className="form nw-card-form">
          <div className="form-row">
            <input
              className="input"
              placeholder={form.type === "crypto" ? "Symbol (e.g. BTC)" : "Ticker (e.g. AAPL)"}
              value={form.ticker}
              onChange={(e) => setForm({ ...form, ticker: e.target.value })}
            />
            <input
              className="input"
              placeholder="Quantity"
              value={form.qty}
              onChange={(e) => setForm({ ...form, qty: e.target.value })}
            />
          </div>
          <div className="form-row">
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
          </div>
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
      {holdings.length === 0 && !open && <div className="nw-empty">No holdings yet.</div>}
      {!equityLive && <div className="nw-empty">No equity price key — equities show "—".</div>}
    </>
  );

  return (
    <CardSection label="INVESTMENTS" count={holdings.length} action={addBtn} carousel={holdings.length > 0} lead={lead}>
      {holdings.map((h) => (
        <StockCard
          key={h.id}
          ticker={h.ticker}
          price={h.priced ? h.price : "—"}
          value={h.value}
          muted={!h.priced}
          subLeft={`${h.qty} ${h.type === "crypto" ? "units" : "sh"}`}
          chartType={h.type}
          range={range}
          hasChange={h.hasDayChange}
          changePct={h.dayChangePct}
          changePos={h.dayChangePos}
          editable
          onEdit={() => edit(h)}
          onDelete={() => remove(h.id)}
        />
      ))}
    </CardSection>
  );
}

// --- Balances (manual mode): editable account cards ----------------------

type BalanceForm = { id?: number; label: string; amount: string };
const blankBalance: BalanceForm = { label: "", amount: "" };

function BalancesSection({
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

  const addBtn = (
    <button
      className={"btn" + (open ? " ghost" : "")}
      type="button"
      onClick={() => {
        setOpen((v) => !v);
        setForm(blankBalance);
        setErr(null);
      }}
    >
      {open ? "Cancel" : kind === "cash" ? "Add cash" : "Add liability"}
    </button>
  );

  return (
    <CardSection label={title} count={balances.length} action={addBtn}>
      {open && (
        <div className="form nw-card-form">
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
      {balances.length === 0 && !open ? (
        <div className="nw-empty">Nothing here yet.</div>
      ) : (
        balances.map((b) => (
          <AccountCard
            key={b.id}
            name={b.label}
            balance={b.amount}
            kind={kind}
            editable
            onEdit={() => edit(b)}
            onDelete={() => remove(b.id)}
          />
        ))
      )}
    </CardSection>
  );
}
