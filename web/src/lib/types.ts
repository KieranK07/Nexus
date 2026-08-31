// Shapes mirrored from the Go backend (internal/integrations/card.go and
// internal/server/dashboard.go). Keep in sync when those change.

export interface Metric {
  label: string;
  value: string;
  delta?: string;
  positive?: boolean;
}

export interface Card {
  title: string;
  label: string;
  status?: string;
  positive?: boolean;
  metrics?: Metric[];
  lines?: string[];
  note?: string;
}

export interface ModuleEntry {
  name: string;
  // Each module returns its own card shape. The generic ModuleCard renders a
  // `Card`; specialized modules (gmail, calendar) return their own payloads,
  // narrowed by the renderer keyed on `name`.
  card: unknown;
}

export interface Dashboard {
  greeting: { line: string; sub: string };
  modules: ModuleEntry[];
}

export interface Me {
  authenticated: boolean;
  enrolled: boolean;
  csrf?: string;
}

// --- Claude / assistant (Phase 4) ---

// The morning briefing (the only API-credit feature; the console chat runs on
// the Claude subscription).
export interface MorningResponse {
  available: boolean;
  message: string;
  model?: string;
  degraded?: boolean;
}

// --- Net Worth (Phase 5) ---

// Compact card shown on the main grid (mirrors networth cardData).
export interface NetWorthCardData {
  label: string;
  title: string;
  total: string;
  totalCents: number;
  deltaText: string;
  deltaPositive: boolean;
  hasDelta: boolean;
  spark: number[];
  stale: boolean;
  staleDays: number;
  equityLive: boolean;
}

export interface HoldingValue {
  id: number;
  ticker: string;
  qty: string;
  type: "equity" | "crypto";
  label: string;
  priceCents: number;
  price: string;
  valueCents: number;
  value: string;
  priced: boolean;
  dayChangeCents: number;
  dayChange: string;
  dayChangePct: string;
  dayChangePos: boolean;
  hasDayChange: boolean;
}

export interface ChartPoint {
  t: number;     // unix seconds
  price: number; // cents
}

export interface ChartData {
  points: ChartPoint[];
  stale: boolean;
  noData: boolean;
}

export interface Balance {
  id: number;
  label: string;
  amountCents: number;
  amount: string;
  kind: "cash" | "liability";
  updatedAt: string;
}

// One security position inside a brokerage account (mirrors PlaidHolding).
export interface PlaidHolding {
  ticker: string;
  name: string;
  qty: string;
  price: string;
  value: string;
  valueCents: number;
  change: string;
  changePct: string;
  changePos: boolean;
  hasChange: boolean;
}

// One Plaid-linked account (mirrors PlaidAccount). kind is "cash" or
// "liability"; the server folds these into the headline totals. Brokerage
// accounts (e.g. Robinhood) also carry per-stock holdings.
export interface PlaidAccount {
  id: string;
  institution: string;
  name: string;
  mask: string;
  kind: "cash" | "liability";
  currency: string;
  balanceCents: number;
  balance: string;
  syncedAt: string;
  holdings?: PlaidHolding[];
}

// One linked institution. id is what plaidRemove() needs to unlink it.
export interface PlaidItem {
  id: string;
  institution: string;
  lastError: string;
}

export interface PlaidStatus {
  enabled: boolean; // credentials configured → Link can be offered
  environment: string; // sandbox | production
  connected: boolean; // at least one linked bank
  lastSyncAt: string;
  lastError: string;
  items: PlaidItem[];
  accounts: PlaidAccount[];
}

// Full payload for the dedicated NET WORTH tab (mirrors summaryResponse).
export interface NetWorthSummary {
  total: string;
  totalCents: number;
  liquid: string;
  liquidCents: number;
  invested: string;
  investedCents: number;
  liabilities: string;
  liabilitiesCents: number;
  delta30d: string;
  delta30dCents: number;
  deltaPositive: boolean;
  hasDelta: boolean;
  spark: number[];
  stale: boolean;
  staleDays: number;
  lastUpdated: string;
  equityLive: boolean;
  holdings: HoldingValue[];
  balances: Balance[];
  plaid: PlaidStatus;
}
