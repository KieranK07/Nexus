import { useCallback, useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from "react";
import {
  advisorChat,
  deleteConversation,
  editFact,
  getAdvisorStatus,
  getConversation,
  listConversations,
  runAdvisorSelfTest,
  saveAdvisorSettings,
  undoFact,
  type AdvisorEvent,
  type AdvisorMessage,
  type AdvisorStatus,
  type AdvisorUsage,
  type Conversation,
} from "../lib/api";
import { Markdown } from "./Markdown";
import { AdvisorMemory } from "./AdvisorMemory";
import { AdvisorPlan } from "./AdvisorPlan";

// AdvisorView is the ADVISOR tab: a financial-advisor chat that runs on the
// Claude subscription through the CLI on the server. CHAT streams answers and
// shows what the model saw; MEMORY and PLAN edit what it knows.
const SUBS = ["CHAT", "MEMORY", "PLAN"] as const;
type Sub = (typeof SUBS)[number];

export function AdvisorView({ csrf }: { csrf?: string }) {
  const [sub, setSub] = useState<Sub>("CHAT");
  const [status, setStatus] = useState<AdvisorStatus | null>(null);
  const [statusErr, setStatusErr] = useState<string | null>(null);

  const refresh = useCallback(() => {
    getAdvisorStatus()
      .then((s) => {
        setStatus(s);
        setStatusErr(null);
      })
      .catch((e) => setStatusErr(String(e.message)));
  }, []);
  useEffect(() => {
    refresh();
    const id = setInterval(refresh, 60000);
    return () => clearInterval(id);
  }, [refresh]);
  // The billing self-test runs in the background at boot; poll until it lands.
  useEffect(() => {
    if (!status || status.billing.checked) return;
    const t = setTimeout(refresh, 4000);
    return () => clearTimeout(t);
  }, [status, refresh]);

  const setUsage = useCallback((u: AdvisorUsage | null) => setStatus((s) => (s && u ? { ...s, usage: u } : s)), []);

  const toggle = async (key: "sonnetFallback" | "webSearch") => {
    if (!csrf || !status) return;
    const next = { ...status.settings, [key]: !status.settings[key] };
    setStatus({ ...status, settings: next });
    await saveAdvisorSettings(csrf, next).catch(() => refresh());
  };

  return (
    <div className="adv">
      <div className="adv-head">
        <nav className="adv-tabs">
          {SUBS.map((s) => (
            <button key={s} type="button" className={s === sub ? "adv-tab active" : "adv-tab"} onClick={() => setSub(s)}>
              {s}
            </button>
          ))}
        </nav>
        {status && <UsageMeter usage={status.usage} limitedUntil={status.opusLimitedUntil} />}
        {status && (
          <div className="adv-settings">
            <label title={`Answer with ${status.fallbackModel} when Opus is rate-limited`}>
              <input type="checkbox" checked={status.settings.sonnetFallback} onChange={() => toggle("sonnetFallback")} />
              SONNET FALLBACK
            </label>
            <label title="Let the advisor use the CLI's WebSearch for current tax limits, rates and fund info">
              <input type="checkbox" checked={status.settings.webSearch} onChange={() => toggle("webSearch")} />
              WEB SEARCH
            </label>
          </div>
        )}
      </div>

      <Banner status={status} err={statusErr} csrf={csrf} onRetest={refresh} />

      <div hidden={sub !== "CHAT"}>
        <AdvisorChat csrf={csrf} status={status} onUsage={setUsage} onLimit={refresh} />
      </div>
      {sub === "MEMORY" && <AdvisorMemory csrf={csrf} />}
      {sub === "PLAN" && <AdvisorPlan csrf={csrf} />}
    </div>
  );
}

const WINDOW_LABEL: Record<string, string> = {
  five_hour: "5H",
  seven_day: "7D",
  seven_day_opus: "7D OPUS",
  seven_day_sonnet: "7D SONNET",
};

function clock(unix: number): string {
  const d = new Date(unix * 1000);
  const sameDay = d.toDateString() === new Date().toDateString();
  const t = d.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  return sameDay ? t : `${d.toLocaleDateString([], { weekday: "short" })} ${t}`;
}

// UsageMeter shows subscription usage windows (no dollar cost: it's a plan, not
// per-token billing). Each bar is 10 cells, terminal style.
function UsageMeter({ usage, limitedUntil }: { usage: AdvisorUsage | null; limitedUntil: number }) {
  const opusLimited = limitedUntil * 1000 > Date.now();
  const windows = Object.entries(usage?.windows ?? {});
  return (
    <div className="adv-usage" title={usage ? `updated ${new Date(usage.updatedAt).toLocaleTimeString()}` : ""}>
      {windows.length === 0 && <span className="adv-dim">USAGE —</span>}
      {windows.map(([k, w]) => {
        const pct = Math.round(w.utilization * 100);
        const cells = Math.min(10, Math.round(w.utilization * 10));
        return (
          <span key={k} className={`adv-win${pct >= 90 ? " hot" : pct >= 75 ? " warm" : ""}`} title={`resets ${clock(w.resetsAt)}`}>
            {WINDOW_LABEL[k] ?? k.toUpperCase()} <span className="adv-bar">{"█".repeat(cells)}{"░".repeat(10 - cells)}</span> {pct}%
          </span>
        );
      })}
      {opusLimited && <span className="adv-win hot">OPUS LIMITED · RESETS {clock(limitedUntil).toUpperCase()}</span>}
    </div>
  );
}

function Banner({
  status,
  err,
  csrf,
  onRetest,
}: {
  status: AdvisorStatus | null;
  err: string | null;
  csrf?: string;
  onRetest: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const retest = async () => {
    if (!csrf) return;
    setBusy(true);
    await runAdvisorSelfTest(csrf).catch(() => {});
    setBusy(false);
    onRetest();
  };
  if (err) return <div className="adv-banner neg">ADVISOR STATUS UNAVAILABLE: {err}</div>;
  if (!status) return null;
  if (!status.available) return <div className="adv-banner neg">ADVISOR UNAVAILABLE: {status.detail}</div>;
  if (!status.billing.checked) return <div className="adv-banner dim">Checking that the CLI bills your subscription…</div>;
  if (status.billing.ok) return null;
  return (
    <div className="adv-banner warn">
      <span>
        ⚠ BILLING CHECK FAILED: {status.billing.detail}. Advisor messages may bill API tokens instead of your
        subscription.
      </span>
      <button type="button" className="btn ghost sm" disabled={busy} onClick={retest}>
        {busy ? "Checking…" : "Re-run check"}
      </button>
    </div>
  );
}

// --- chat ----------------------------------------------------------------------

const SUGGESTIONS = [
  "Where should my next $500 go?",
  "Am I on track to max my Roth this year?",
  "How's my allocation vs my targets?",
  "How concentrated am I in AI and chip stocks?",
];

type Streaming = { conv: number | null; text: string; events: AdvisorEvent[]; note?: string };

function AdvisorChat({
  csrf,
  status,
  onUsage,
  onLimit,
}: {
  csrf?: string;
  status: AdvisorStatus | null;
  onUsage: (u: AdvisorUsage | null) => void;
  onLimit: () => void;
}) {
  const [convs, setConvs] = useState<Conversation[]>([]);
  const [active, setActive] = useState<number | null>(null);
  const [messages, setMessages] = useState<AdvisorMessage[]>([]);
  const [streaming, setStreaming] = useState<Streaming | null>(null);
  const [draft, setDraft] = useState("");
  const [err, setErr] = useState<string | null>(null);
  const [drawer, setDrawer] = useState(false);
  const activeRef = useRef<number | null>(null);
  activeRef.current = active;
  const scroller = useRef<HTMLDivElement>(null);

  const loadConvs = useCallback(() => {
    listConversations()
      .then((r) => setConvs(r.conversations))
      .catch((e) => setErr(String(e.message)));
  }, []);
  useEffect(loadConvs, [loadConvs]);

  const open = useCallback((id: number | null) => {
    setActive(id);
    setErr(null);
    if (id === null) {
      setMessages([]);
      return;
    }
    getConversation(id)
      .then((r) => {
        if (activeRef.current === id) setMessages(r.messages);
      })
      .catch((e) => setErr(String(e.message)));
  }, []);

  useEffect(() => {
    const el = scroller.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [messages, streaming]);

  const busy = streaming !== null;

  const send = async (text: string, checkin = false) => {
    if (!csrf || busy || (!checkin && !text.trim())) return;
    setErr(null);
    setDraft("");
    let conv = active;
    const mine: AdvisorMessage = {
      id: -1,
      role: "user",
      content: checkin ? "Weekly check-in" : text,
      events: [],
      createdAt: new Date().toISOString(),
    };
    if (checkin) {
      conv = null; // a check-in is always its own conversation
      setActive(null);
      setMessages([mine]);
    } else {
      setMessages((m) => [...m, mine]);
    }
    setStreaming({ conv, text: "", events: [] });
    // 409 = the conversation is still busy (usually filing a summary). Retry briefly.
    for (let attempt = 0; attempt < 10; attempt++) {
      try {
        await advisorChat(csrf, { conversationId: conv ?? 0, text, checkin }, (e) => {
          switch (e.type) {
            case "meta":
              if (conv === null) {
                conv = e.conversationId;
                if (activeRef.current === null) setActive(conv);
                loadConvs();
              }
              setStreaming((s) => s && { ...s, conv: e.conversationId, note: undefined });
              break;
            case "delta":
              setStreaming((s) => s && { ...s, text: s.text + e.text });
              break;
            case "usage":
              onUsage(e.usage);
              break;
            case "error":
              setErr(e.error);
              break;
            case "done":
              break;
            default:
              if (e.type === "limit") onLimit();
              setStreaming((s) => s && { ...s, events: [...s.events, e] });
          }
        });
        break;
      } catch (e) {
        if ((e as { status?: number }).status === 409 && attempt < 9) {
          setStreaming((s) => s && { ...s, note: "advisor is filing memory, retrying…" });
          await new Promise((r) => setTimeout(r, 2000));
          continue;
        }
        setErr(String((e as Error).message));
        break;
      }
    }
    setStreaming(null);
    loadConvs();
    if (conv !== null && (activeRef.current === conv || activeRef.current === null)) open(conv);
  };

  const remove = async (c: Conversation) => {
    if (!csrf || !confirm(`Delete “${c.title}”? Its summary leaves the advisor's memory too.`)) return;
    await deleteConversation(csrf, c.id).catch((e) => setErr(String(e.message)));
    if (active === c.id) open(null);
    loadConvs();
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      send(draft);
    }
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    send(draft);
  };

  const showStream = streaming && (streaming.conv === active || (streaming.conv === null && active === null));
  const canSend = !!status?.available && !busy;

  return (
    <div className={drawer ? "adv-chat with-drawer" : "adv-chat"}>
      <aside className="adv-side">
        <div className="adv-side-actions">
          <button type="button" className="btn" onClick={() => open(null)} disabled={busy}>
            + NEW
          </button>
          <button type="button" className="btn ghost" onClick={() => send("", true)} disabled={!canSend}>
            WEEKLY CHECK-IN
          </button>
        </div>
        <ul className="adv-convs">
          {convs.length === 0 && <li className="adv-dim">No conversations yet.</li>}
          {convs.map((c) => (
            <li key={c.id} className={c.id === active ? "active" : ""}>
              <button type="button" className="adv-conv" onClick={() => open(c.id)} disabled={busy && c.id !== active}>
                <span className="adv-conv-title">
                  {c.kind === "checkin" && <span className="adv-accent">◆ </span>}
                  {c.title || "(untitled)"}
                </span>
                <span className="adv-dim">{new Date(c.updatedAt).toLocaleDateString([], { month: "short", day: "numeric" })}</span>
              </button>
              <button type="button" className="icon-btn neg" title="Delete" onClick={() => remove(c)} disabled={busy}>
                ✕
              </button>
            </li>
          ))}
        </ul>
      </aside>

      <section className="adv-main">
        <div className="adv-main-head">
          <span className="adv-dim">
            {status?.model ?? "claude-opus-5-5"} · subscription · tools: your Nexus data only
          </span>
          <button type="button" className="btn ghost sm" onClick={() => setDrawer((d) => !d)}>
            {drawer ? "HIDE CONTEXT" : "CONTEXT"}
          </button>
        </div>

        <div className="adv-msgs" ref={scroller}>
          {messages.length === 0 && !showStream && (
            <div className="adv-empty">
              <p>Ask anything about your money. The advisor reads your live accounts, holdings and goals.</p>
              <div className="adv-suggest">
                {SUGGESTIONS.map((s) => (
                  <button key={s} type="button" className="btn ghost sm" disabled={!canSend} onClick={() => send(s)}>
                    {s}
                  </button>
                ))}
              </div>
            </div>
          )}
          {messages.map((m) => (
            <Msg key={m.id} m={m} csrf={csrf} onShowContext={() => setDrawer(true)} />
          ))}
          {showStream && streaming && (
            <Msg
              m={{ id: 0, role: "assistant", content: streaming.text, events: streaming.events, createdAt: "" }}
              csrf={csrf}
              live
              note={streaming.note}
            />
          )}
          {err && <div className="adv-err">{err}</div>}
        </div>

        <form className="adv-compose" onSubmit={submit}>
          <textarea
            className="input"
            rows={2}
            placeholder={status?.available === false ? "Advisor unavailable" : "Ask about your money (Enter to send, Shift+Enter for a new line)"}
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={onKey}
            disabled={!status?.available}
          />
          <button type="submit" className="btn" disabled={!canSend || !draft.trim()}>
            {busy ? "…" : "SEND"}
          </button>
        </form>
      </section>

      {drawer && <ContextDrawer messages={messages} onClose={() => setDrawer(false)} />}
    </div>
  );
}

function shortModel(m?: string): string {
  return m ? m.replace(/^claude-/, "") : "";
}

function Msg({
  m,
  csrf,
  live,
  note,
  onShowContext,
}: {
  m: AdvisorMessage;
  csrf?: string;
  live?: boolean;
  note?: string;
  onShowContext?: () => void;
}) {
  const tools = m.events.filter((e): e is Extract<AdvisorEvent, { type: "tool" }> => e.type === "tool");
  const facts = m.events.filter((e): e is Extract<AdvisorEvent, { type: "fact" }> => e.type === "fact");
  const limits = m.events.filter((e): e is Extract<AdvisorEvent, { type: "limit" }> => e.type === "limit");
  return (
    <div className={`adv-msg ${m.role}`}>
      <div className="adv-msg-head">
        {m.role === "user" ? "YOU" : "ADVISOR"}
        {m.model && <span className="adv-dim"> · {shortModel(m.model)}</span>}
        {m.createdAt && <span className="adv-dim"> · {new Date(m.createdAt).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}</span>}
        {m.context && (
          <button type="button" className="adv-link" onClick={onShowContext}>
            memory injected
          </button>
        )}
      </div>
      {limits.map((l, i) => (
        <div key={i} className="adv-chip limit">
          {shortModel(l.model).toUpperCase()} LIMIT HIT · RESETS {l.resetsAt ? clock(l.resetsAt).toUpperCase() : "SOON"}
          {l.fallback ? " · ANSWERED WITH SONNET" : " · TURN ON SONNET FALLBACK TO KEEP GOING"}
        </div>
      ))}
      {tools.length > 0 && <div className="adv-tools">› {tools.map((t) => t.name).join(" · ")}</div>}
      {m.role === "user" ? (
        <div className="adv-user-text">{m.content}</div>
      ) : m.content ? (
        <Markdown text={m.content} />
      ) : (
        live && <div className="adv-dim adv-thinking">{note ?? (tools.length ? `working: ${tools[tools.length - 1].name}…` : "thinking…")}</div>
      )}
      {facts.length > 0 && (
        <div className="adv-chips">
          {facts.map((f, i) => (
            <FactChip key={i} ev={f} csrf={csrf} />
          ))}
        </div>
      )}
    </div>
  );
}

const OP_SIGN = { remembered: "+ SAVED", updated: "~ UPDATED", forgotten: "− FORGOT" } as const;

// FactChip marks a memory write the advisor made mid-answer. Click to edit the
// fact in place or undo the write.
function FactChip({ ev, csrf }: { ev: Extract<AdvisorEvent, { type: "fact" }>; csrf?: string }) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState(ev.fact.content);
  const [state, setState] = useState<"" | "saved" | "undone">("");
  const [err, setErr] = useState<string | null>(null);

  const save = async () => {
    if (!csrf) return;
    try {
      await editFact(csrf, ev.fact.id, ev.fact.category, text);
      setState("saved");
      setOpen(false);
    } catch (e) {
      setErr(String((e as Error).message));
    }
  };
  const undo = async () => {
    if (!csrf) return;
    try {
      await undoFact(csrf, ev.fact.id, ev.op);
      setState("undone");
      setOpen(false);
    } catch (e) {
      setErr(String((e as Error).message));
    }
  };

  return (
    <span className={`adv-chip fact ${ev.op}${state === "undone" ? " undone" : ""}`}>
      <button type="button" onClick={() => setOpen((o) => !o)} disabled={state === "undone"}>
        {OP_SIGN[ev.op]} {ev.fact.category.replace("_", " ").toUpperCase()}: {state === "saved" ? text : ev.fact.content}
        {state === "undone" && " (undone)"}
      </button>
      {open && (
        <span className="adv-chip-pop">
          {ev.previous && <span className="adv-dim">was: {ev.previous.content}</span>}
          {ev.op !== "forgotten" && (
            <textarea className="input" rows={3} value={text} onChange={(e) => setText(e.target.value)} />
          )}
          <span className="adv-chip-actions">
            {ev.op !== "forgotten" && (
              <button type="button" className="btn sm" onClick={save} disabled={!text.trim()}>
                SAVE
              </button>
            )}
            <button type="button" className="btn ghost sm" onClick={undo}>
              UNDO {ev.op === "remembered" ? "SAVE" : ev.op === "updated" ? "UPDATE" : "FORGET"}
            </button>
          </span>
          {err && <span className="adv-err">{err}</span>}
        </span>
      )}
    </span>
  );
}

// ContextDrawer shows exactly what the model was given: the latest snapshot a
// get_snapshot call returned, and the memory block injected at the start of
// the current CLI session.
function ContextDrawer({ messages, onClose }: { messages: AdvisorMessage[]; onClose: () => void }) {
  const ctxMsg = [...messages].reverse().find((m) => m.role === "user" && m.context);
  let snap: Record<string, unknown> | undefined;
  for (const m of [...messages].reverse()) {
    const ev = [...m.events].reverse().find((e) => e.type === "snapshot" && e.data);
    if (ev && ev.type === "snapshot") {
      snap = ev.data;
      break;
    }
  }
  const flags = (snap?.flags as string[] | undefined) ?? [];
  const keys: [string, string][] = [
    ["netWorth", "NET WORTH"],
    ["deployableCash", "DEPLOYABLE CASH"],
    ["earmarkedCash", "EARMARKED"],
    ["invested", "INVESTED"],
    ["liabilities", "LIABILITIES"],
  ];
  return (
    <aside className="adv-drawer">
      <div className="adv-drawer-head">
        <span>CONTEXT</span>
        <button type="button" className="icon-btn" onClick={onClose} title="Close">
          ✕
        </button>
      </div>
      <h4 className="adv-h">SNAPSHOT</h4>
      {snap ? (
        <>
          <div className="adv-dim">latest get_snapshot · {String(snap.asOf ?? "")}</div>
          <dl className="adv-kv">
            {keys.map(([k, label]) => (
              <div key={k}>
                <dt>{label}</dt>
                <dd>{String(snap?.[k] ?? "—")}</dd>
              </div>
            ))}
          </dl>
          {flags.length > 0 && (
            <ul className="adv-flags">
              {flags.map((f) => (
                <li key={f}>{f}</li>
              ))}
            </ul>
          )}
          <details>
            <summary>Raw JSON (exactly what the model received)</summary>
            <pre className="adv-pre">{JSON.stringify(snap, null, 2)}</pre>
          </details>
        </>
      ) : (
        <p className="adv-dim">No get_snapshot call in this conversation yet.</p>
      )}
      <h4 className="adv-h">MEMORY INJECTED</h4>
      {ctxMsg ? (
        <>
          <div className="adv-dim">
            at the start of this session · {new Date(ctxMsg.createdAt).toLocaleString([], { dateStyle: "short", timeStyle: "short" })}
          </div>
          <pre className="adv-pre">{ctxMsg.context}</pre>
        </>
      ) : (
        <p className="adv-dim">Nothing yet. Memory is injected with the first message of each session.</p>
      )}
    </aside>
  );
}
