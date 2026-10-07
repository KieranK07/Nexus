import type {
  ChartData,
  ChartPoint,
  Dashboard,
  Me,
  MorningResponse,
  NetWorthSummary,
} from "./types";

export async function getMe(): Promise<Me> {
  const res = await fetch("/api/auth/me");
  if (!res.ok) return { authenticated: false, enrolled: false };
  return res.json();
}

export async function getDashboard(): Promise<Dashboard> {
  const res = await fetch("/api/dashboard");
  if (res.status === 401) throw new Error("unauthenticated");
  if (!res.ok) throw new Error(`dashboard failed: ${res.status}`);
  return res.json();
}

export async function recover(code: string): Promise<string> {
  const res = await fetch("/api/auth/recover", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ code }),
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || "Recovery failed");
  return body.message || "Recovered.";
}

export async function logout(csrf: string): Promise<void> {
  await fetch("/api/auth/logout", {
    method: "POST",
    headers: { "X-CSRF-Token": csrf },
  });
}

// --- Google (Gmail + Calendar) ---

// connectGoogle navigates the browser to the server's connect route, which
// redirects to Google's consent screen. A top-level navigation (not fetch)
// carries the session cookie and can follow the cross-origin redirect.
export function connectGoogle(): void {
  window.location.href = "/api/oauth/google/connect";
}

export async function disconnectGoogle(csrf: string): Promise<void> {
  const res = await fetch("/api/oauth/google/disconnect", {
    method: "POST",
    headers: { "X-CSRF-Token": csrf },
  });
  if (!res.ok) throw new Error("Disconnect failed");
}

export async function createDraft(
  csrf: string,
  draft: { to: string; subject: string; body: string },
): Promise<void> {
  const res = await fetch("/api/gmail/drafts", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
    body: JSON.stringify(draft),
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || "Could not create draft");
}

export async function createEvent(
  csrf: string,
  event: { summary: string; start: string; end: string; description: string; calendarId?: string },
): Promise<void> {
  const res = await fetch("/api/calendar/events", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
    body: JSON.stringify(event),
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || "Could not create event");
}

// --- Gmail mailbox browser ---

export type MailItem = {
  id: string;
  from: string;
  subject: string;
  date: string;
  snippet: string;
  unread: boolean;
};

export type MailMessage = {
  id: string;
  from?: string;
  to?: string;
  cc?: string;
  subject?: string;
  date?: string;
  body: string;
  html: string;
  snippet: string;
  unread: boolean;
};

export async function listMessages(
  q?: string,
  pageToken?: string,
): Promise<{ messages: MailItem[]; nextPageToken?: string }> {
  const p = new URLSearchParams();
  if (q) p.set("q", q);
  if (pageToken) p.set("pageToken", pageToken);
  return apiGet(`/api/gmail/messages?${p.toString()}`);
}

export function getMessage(id: string): Promise<MailMessage> {
  return apiGet<MailMessage>(`/api/gmail/messages/${encodeURIComponent(id)}`);
}

export async function sendEmail(
  csrf: string,
  msg: { to: string; subject: string; body: string },
): Promise<void> {
  const res = await fetch("/api/gmail/send", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
    body: JSON.stringify(msg),
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || "Could not send email");
}

// --- Calendar (full view) ---

export type CalListItem = {
  id: string;
  summary: string;
  backgroundColor: string;
  primary: boolean;
  selected: boolean;
};

export type CalEvent = {
  id: string;
  summary: string;
  start: string; // RFC3339, or YYYY-MM-DD for all-day
  end: string;
  allDay: boolean;
  calendarId: string;
};

export function listCalendars(): Promise<{ calendars: CalListItem[] }> {
  return apiGet("/api/calendar/calendars");
}

export function listEvents(
  calendarId: string,
  timeMin: string,
  timeMax: string,
): Promise<{ events: CalEvent[] }> {
  const p = new URLSearchParams({ calendarId, timeMin, timeMax });
  return apiGet(`/api/calendar/events?${p.toString()}`);
}

// --- Claude / assistant (Phase 4) ---

// getMorning fetches the generated briefing for the hero. It returns null on any
// failure so the caller falls back to the static greeting. This (the entrance
// line) is the only feature that uses Anthropic API credits — the console chat
// runs on the Claude subscription via the terminal /chat socket.
export async function getMorning(): Promise<MorningResponse | null> {
  try {
    const res = await fetch("/api/claude/morning");
    if (!res.ok) return null;
    return (await res.json()) as MorningResponse;
  } catch {
    return null;
  }
}

// --- Net Worth (Phase 5) ---

export async function getNetWorth(): Promise<NetWorthSummary> {
  const res = await fetch("/api/networth/summary");
  if (res.status === 401) throw new Error("unauthenticated");
  if (!res.ok) throw new Error(`net worth failed: ${res.status}`);
  return res.json();
}

async function nwWrite(
  csrf: string,
  path: string,
  method: "POST" | "DELETE",
  body?: unknown,
): Promise<void> {
  const res = await fetch(path, {
    method,
    headers: {
      "X-CSRF-Token": csrf,
      ...(body ? { "Content-Type": "application/json" } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || "Request failed");
}

export function upsertHolding(
  csrf: string,
  h: { id?: number; ticker: string; qty: string; type: string; label?: string },
): Promise<void> {
  return nwWrite(csrf, "/api/networth/holdings", "POST", h);
}

export function deleteHolding(csrf: string, id: number): Promise<void> {
  return nwWrite(csrf, `/api/networth/holdings/${id}`, "DELETE");
}

export function upsertBalance(
  csrf: string,
  b: { id?: number; label: string; amount: string; kind: string },
): Promise<void> {
  return nwWrite(csrf, "/api/networth/balances", "POST", b);
}

export function deleteBalance(csrf: string, id: number): Promise<void> {
  return nwWrite(csrf, `/api/networth/balances/${id}`, "DELETE");
}

export function takeSnapshot(csrf: string): Promise<void> {
  return nwWrite(csrf, "/api/networth/snapshot", "POST");
}

// --- Plaid bank sync ---

// createPlaidLinkToken mints a short-lived link_token to open Plaid Link.
export async function createPlaidLinkToken(csrf: string): Promise<string> {
  const res = await fetch("/api/networth/plaid/link-token", {
    method: "POST",
    headers: { "X-CSRF-Token": csrf },
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || "Could not start Plaid Link");
  return data.linkToken as string;
}

export function plaidExchange(
  csrf: string,
  e: { publicToken: string; institution: string },
): Promise<void> {
  return nwWrite(csrf, "/api/networth/plaid/exchange", "POST", e);
}

export function plaidSync(csrf: string): Promise<void> {
  return nwWrite(csrf, "/api/networth/plaid/sync", "POST");
}

export function plaidBackfill(csrf: string): Promise<void> {
  return nwWrite(csrf, "/api/networth/plaid/backfill", "POST");
}

export function plaidRemove(csrf: string, id: string): Promise<void> {
  return nwWrite(csrf, `/api/networth/plaid/items/${encodeURIComponent(id)}`, "DELETE");
}

// --- shared helpers (Phase 6) ---

async function apiGet<T>(path: string): Promise<T> {
  const res = await fetch(path);
  if (res.status === 401) throw new Error("unauthenticated");
  if (!res.ok) throw new Error(`request failed: ${res.status}`);
  return res.json() as Promise<T>;
}

// --- Net Worth charts (Phase 7A) ---

// Net-worth graph ranges. "1d" is intraday; the rest are daily historical.
export type NWRange = "1d" | "1w" | "1m" | "3m" | "1y" | "5y";

export function getChart(
  ticker: string,
  type: "equity" | "crypto",
  range?: NWRange,
): Promise<ChartData> {
  const q = range ? `&range=${range}` : "";
  return apiGet<ChartData>(`/api/networth/chart/${encodeURIComponent(ticker)}?type=${type}${q}`);
}

// getHistory returns the net-worth series over a range, reconstructed server-side
// from historical prices (points are unix-seconds + cents). `earliest` (when
// present) is the first date any account has data, so the UI can hide ranges that
// reach further back than that.
export async function getHistory(
  range: NWRange,
): Promise<{ points: ChartPoint[]; earliest?: string }> {
  const res = await apiGet<{
    range: string;
    points: ChartPoint[];
    meta?: { earliest?: string };
  }>(`/api/networth/history?range=${range}`);
  return { points: res.points, earliest: res.meta?.earliest };
}

// --- Claude Code terminal ---

// listDirs returns the immediate subdirectories of <base>/<path>, confined to
// the allowlisted base. Throws with the server's message (e.g. base dir unset).
export async function listDirs(path: string): Promise<{ path: string; dirs: string[] }> {
  const res = await fetch(`/api/terminal/dirs?path=${encodeURIComponent(path)}`);
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || `listing failed: ${res.status}`);
  return body;
}

// terminalWSURL builds the same-origin WebSocket URL for a session in dir (a
// path relative to the base). endpoint is "ws" (interactive PTY) or "chat"
// (structured stream-json agent). The session cookie rides along automatically.
export function terminalWSURL(
  dir: string,
  endpoint: "ws" | "chat" = "ws",
  shell = false,
  cont = false,
  session?: string,
  resume?: string,
): string {
  const proto = location.protocol === "https:" ? "wss" : "ws";
  let u = `${proto}://${location.host}/api/terminal/${endpoint}?dir=${encodeURIComponent(dir)}`;
  if (shell) u += "&shell=1";
  if (cont) u += "&continue=1";
  if (session) u += `&session=${encodeURIComponent(session)}`;
  if (resume) u += `&resume=${encodeURIComponent(resume)}`;
  return u;
}

// --- GUI Claude conversation history ---

export type ChatSession = { id: string; dir: string; title: string; time: string };

// listChats returns recent GUI Claude Code conversations (newest first) so the
// console can reopen an old one.
export function listChats(): Promise<ChatSession[]> {
  return apiGet<ChatSession[]>("/api/terminal/chats");
}

// getChatLog returns one conversation's raw transcript (newline-delimited JSON)
// for the browser to render before resuming it live.
export async function getChatLog(dir: string, id: string): Promise<string> {
  const res = await fetch(
    `/api/terminal/chat-log?dir=${encodeURIComponent(dir)}&id=${encodeURIComponent(id)}`,
  );
  if (!res.ok) throw new Error(`chat log failed: ${res.status}`);
  return res.text();
}

// endSession ends a persistent shell session server-side (explicit tab close).
// Fire-and-forget: a failure just means the session lingers until idle-reaped.
export function endSession(csrf: string, id: string): void {
  void fetch(`/api/terminal/session/${encodeURIComponent(id)}`, {
    method: "DELETE",
    headers: { "X-CSRF-Token": csrf },
  }).catch(() => {});
}

// --- Control (process/service monitor) ---

export interface ControlTarget {
  id: number;
  name: string;
  checkCmd: string;
  startCmd: string;
  stopCmd: string;
  up: boolean;
  hasResult: boolean;
  lastOutput: string;
  checkedAt: string;
}

export type ControlInput = { name: string; checkCmd: string; startCmd: string; stopCmd: string };
export type ControlActionResult = { ok: boolean; exitCode: number; output: string; up: boolean };

export function listTargets(): Promise<{ targets: ControlTarget[] }> {
  return apiGet<{ targets: ControlTarget[] }>("/api/control/targets");
}

export async function addTarget(csrf: string, t: ControlInput): Promise<void> {
  await ctrlWrite(csrf, "/api/control/targets", "POST", t);
}

export async function deleteTarget(csrf: string, id: number): Promise<void> {
  await ctrlWrite(csrf, `/api/control/targets/${id}`, "DELETE");
}

export function runAction(
  csrf: string,
  id: number,
  action: "check" | "start" | "stop",
): Promise<ControlActionResult> {
  return ctrlWrite(csrf, `/api/control/targets/${id}/action`, "POST", { action });
}

// --- Home (smart-home devices via SmartThings) ---

export interface HomeDevice {
  id: string;
  alias: string;
  model: string;
  kind: string; // "switch" | "plug" | "bulb"
  on: boolean;
  host: string;
}

// connectSmartThings navigates to the OAuth connect route (top-level nav carries
// the session cookie and can follow the cross-origin redirect to SmartThings).
export function connectSmartThings(): void {
  window.location.href = "/api/oauth/smartthings/connect";
}

// listDevices returns the SmartThings switch devices with live on/off state. It
// throws an Error whose message includes "not connected" when OAuth isn't linked.
export async function listDevices(): Promise<{ devices: HomeDevice[] }> {
  const res = await fetch("/api/smartthings/devices");
  if (res.status === 401) throw new Error("unauthenticated");
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(body.error || `request failed: ${res.status}`);
  return body;
}

export function toggleDevice(csrf: string, id: string, on: boolean): Promise<{ ok: boolean; on: boolean }> {
  return ctrlWrite(csrf, `/api/smartthings/devices/${encodeURIComponent(id)}/toggle`, "POST", { on });
}

// --- Memory graph (Obsidian-style view of the memory notes) ---

export interface MemNode {
  id: string;
  title: string;
  type: string; // "memory" | "tag"
  description: string; // clipped to ~280 chars server-side
  chars?: number; // full body length
  source?: string; // "mem" | "tag"
  created?: string;
  tags?: string[]; // every tag, including singletons that get no hub node
  degree: number;
  pinned?: boolean;
  superseded?: boolean;
  supersededBy?: string[];
}
export interface MemLink {
  source: string;
  target: string;
  kind: "tag" | "supersedes" | "ref";
}
export interface MemGraph {
  nodes: MemNode[];
  links: MemLink[];
}

export function getMemoryGraph(): Promise<MemGraph> {
  return apiGet<MemGraph>("/api/memgraph/graph");
}

async function ctrlWrite(csrf: string, path: string, method: string, body?: unknown): Promise<any> {
  const res = await fetch(path, {
    method,
    headers: { "X-CSRF-Token": csrf, ...(body ? { "Content-Type": "application/json" } : {}) },
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || "Request failed");
  return data;
}

// --- Advisor (Claude subscription via the CLI) ---

export type UsageWindow = { utilization: number; resetsAt: number };
export interface AdvisorUsage {
  status: string; // allowed | allowed_warning | rejected
  type: string;
  resetsAt: number;
  windows: Record<string, UsageWindow> | null;
  updatedAt: string;
}
export interface AdvisorSettings {
  sonnetFallback: boolean;
  webSearch: boolean;
}
export interface AdvisorStatus {
  available: boolean;
  detail: string;
  billing: { checked: boolean; ok: boolean; apiKeySource: string; version: string; detail: string; checkedAt: string };
  usage: AdvisorUsage | null;
  opusLimitedUntil: number;
  settings: AdvisorSettings;
  promptPath: string;
  model: string;
  fallbackModel: string;
}
export interface Fact {
  id: number;
  category: string;
  content: string;
  sourceConversationId: number | null;
  createdAt: string;
  updatedAt: string;
  supersededBy: number | null;
  forgottenAt: string | null;
  active: boolean;
}
// One persisted/streamed turn event: a tool call, a fact chip, the Opus limit
// notice, or the snapshot get_snapshot returned (for the context drawer).
export type AdvisorEvent =
  | { type: "tool"; name: string }
  | { type: "fact"; op: "remembered" | "updated" | "forgotten"; fact: Fact; previous?: Fact }
  | { type: "limit"; model: string; resetsAt: number; fallback: boolean }
  | { type: "snapshot"; data?: Record<string, unknown> };
export interface AdvisorMessage {
  id: number;
  role: "user" | "assistant";
  content: string;
  context?: string;
  events: AdvisorEvent[];
  model?: string;
  createdAt: string;
}
export interface Conversation {
  id: number;
  title: string;
  kind: "chat" | "checkin";
  createdAt: string;
  updatedAt: string;
}
// What /chat streams (SSE): the persisted events above plus stream control.
export type ChatStreamEvent =
  | AdvisorEvent
  | { type: "meta"; conversationId: number }
  | { type: "delta"; text: string }
  | { type: "usage"; usage: AdvisorUsage | null }
  | { type: "done"; messageId: number; model: string }
  | { type: "error"; error: string };

export const getAdvisorStatus = () => apiGet<AdvisorStatus>("/api/advisor/status");
export const runAdvisorSelfTest = (csrf: string) => ctrlWrite(csrf, "/api/advisor/selftest", "POST");
export const saveAdvisorSettings = (csrf: string, s: AdvisorSettings) =>
  ctrlWrite(csrf, "/api/advisor/settings", "POST", s);
export const listConversations = () =>
  apiGet<{ conversations: Conversation[] }>("/api/advisor/conversations");
export const getConversation = (id: number) =>
  apiGet<{ conversation: Conversation; messages: AdvisorMessage[] }>(`/api/advisor/conversations/${id}`);
export const deleteConversation = (csrf: string, id: number) =>
  ctrlWrite(csrf, `/api/advisor/conversations/${id}`, "DELETE");
export const listFacts = (all: boolean) =>
  apiGet<{ facts: Fact[]; categories: string[] }>(`/api/advisor/facts${all ? "?all=1" : ""}`);
export const addFact = (csrf: string, category: string, content: string) =>
  ctrlWrite(csrf, "/api/advisor/facts", "POST", { category, content });
export const editFact = (csrf: string, id: number, category: string, content: string) =>
  ctrlWrite(csrf, `/api/advisor/facts/${id}`, "POST", { category, content });
export const deleteFact = (csrf: string, id: number) => ctrlWrite(csrf, `/api/advisor/facts/${id}`, "DELETE");
export const undoFact = (csrf: string, id: number, op: string) =>
  ctrlWrite(csrf, `/api/advisor/facts/${id}/undo`, "POST", { op });

// advisorChat posts a message and feeds each SSE event to onEvent until the
// turn ends. EventSource can't POST, so this reads the fetch body stream.
export async function advisorChat(
  csrf: string,
  body: { conversationId?: number; text?: string; checkin?: boolean },
  onEvent: (e: ChatStreamEvent) => void,
): Promise<void> {
  const res = await fetch("/api/advisor/chat", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
    body: JSON.stringify(body),
  });
  if (!res.ok || !res.body) {
    const data = await res.json().catch(() => ({}));
    throw Object.assign(new Error(data.error || `chat failed: ${res.status}`), { status: res.status });
  }
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buf += value;
    let i: number;
    while ((i = buf.indexOf("\n\n")) >= 0) {
      const chunk = buf.slice(0, i);
      buf = buf.slice(i + 2);
      for (const line of chunk.split("\n")) {
        if (line.startsWith("data: ")) onEvent(JSON.parse(line.slice(6)));
      }
    }
  }
}

// --- Advisor planning inputs ---

export interface PlanAccount {
  ref: string;
  institution?: string;
  name: string;
  type: string;
  taxTreatment: string;
  balance: string;
  label: { ref: string; purpose: string; earmarked: boolean; accountType: string; taxTreatment: string };
}
export interface Income {
  id: number;
  source: string;
  amountCents: number;
  frequency: string;
  startDate: string;
  endDate: string;
  notes: string;
}
export interface Goal {
  id: number;
  name: string;
  targetCents: number;
  targetDate: string;
  accountRef: string;
  priority: number;
  currentCents: number | null;
  notes: string;
}
export interface GoalStatus {
  id: number;
  current: string;
  progressPct: number;
  neededPerMonth?: string;
  onTrack: boolean;
}
export interface Target {
  id: number;
  accountRef: string;
  key: string;
  targetBp: number;
}
export interface Drift {
  scope: string;
  accountRef: string;
  key: string;
  currentPct: number;
  targetPct: number;
  driftPts: number;
  dollarsToTarget: string;
}
export interface Plan {
  accounts: PlanAccount[];
  income: Income[];
  incomeSummary: { monthlyTotal: string; annualTotal: string };
  goals: Goal[];
  goalStatus: GoalStatus[];
  targets: Target[];
  drift: Drift[];
  assetClasses: string[];
}

export const getPlan = () => apiGet<Plan>("/api/advisor/plan");
export const savePlanRow = (csrf: string, kind: "accounts" | "income" | "goals" | "targets", row: object) =>
  ctrlWrite(csrf, `/api/advisor/plan/${kind}`, "POST", row);
export const deletePlanRow = (csrf: string, kind: "income" | "goals" | "targets", id: number) =>
  ctrlWrite(csrf, `/api/advisor/plan/${kind}/${id}`, "DELETE");
