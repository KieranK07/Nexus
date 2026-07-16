import { useCallback, useEffect, useRef, useState } from "react";
import DOMPurify from "dompurify";
import {
  connectGoogle,
  createDraft,
  getMessage,
  listMessages,
  sendEmail,
  type MailItem,
  type MailMessage,
} from "../lib/api";
import { getLoadImages } from "../lib/settings";

// MailView is a full Gmail browser: folder/search on the left, a reading pane on
// the right, and a composer. Reading is gmail.readonly; drafts are gmail.compose;
// Send is gmail.send (an explicit, audited user action — never automatic).

const FOLDERS: { label: string; q: string }[] = [
  { label: "Inbox", q: "in:inbox" },
  { label: "Unread", q: "is:unread" },
  { label: "Starred", q: "is:starred" },
  { label: "Sent", q: "in:sent" },
  { label: "All", q: "in:anywhere" },
];

type Compose = { to: string; subject: string; body: string };

export function MailView({ csrf }: { csrf?: string }) {
  const [q, setQ] = useState("in:inbox");
  const [search, setSearch] = useState("");
  const [items, setItems] = useState<MailItem[]>([]);
  const [nextToken, setNextToken] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [needConnect, setNeedConnect] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const [openId, setOpenId] = useState<string | null>(null);
  const [msg, setMsg] = useState<MailMessage | null>(null);
  const [compose, setCompose] = useState<Compose | null>(null);
  const [sideOpen, setSideOpen] = useState(true); // mailbox sidebar (desktop collapse)

  const load = useCallback((query: string) => {
    setLoading(true);
    setErr(null);
    setMsg(null);
    setOpenId(null);
    listMessages(query)
      .then((r) => {
        setItems(r.messages);
        setNextToken(r.nextPageToken);
        setNeedConnect(false);
      })
      .catch((e) => {
        if (String(e.message).includes("not connected")) setNeedConnect(true);
        else setErr(String(e.message));
      })
      .finally(() => setLoading(false));
  }, []);

  useEffect(() => load(q), [q, load]);

  const loadMore = () => {
    if (!nextToken) return;
    listMessages(q, nextToken).then((r) => {
      setItems((prev) => [...prev, ...r.messages]);
      setNextToken(r.nextPageToken);
    });
  };

  const open = (id: string) => {
    setOpenId(id);
    setMsg(null);
    getMessage(id)
      .then(setMsg)
      .catch((e) => setErr(String(e.message)));
    // optimistic: drop the unread dot once read
    setItems((prev) => prev.map((m) => (m.id === id ? { ...m, unread: false } : m)));
  };

  const reply = () => {
    if (!msg) return;
    const subject = msg.subject?.startsWith("Re:") ? msg.subject : `Re: ${msg.subject ?? ""}`;
    setCompose({ to: msg.from ?? "", subject, body: "" });
  };

  if (needConnect) {
    return (
      <div className="mail empty-connect">
        <p>Email is not connected.</p>
        <button type="button" className="btn" onClick={connectGoogle}>
          Connect Google
        </button>
      </div>
    );
  }

  const reading = openId !== null || compose !== null;
  const back = () => {
    setOpenId(null);
    setMsg(null);
    setCompose(null);
  };

  return (
    <div className={"mail" + (reading ? " reading" : "") + (sideOpen ? "" : " side-collapsed")}>
      {!sideOpen && (
        <button
          type="button"
          className="mail-side-expand"
          onClick={() => setSideOpen(true)}
          title="Show mailboxes"
        >
          ☰
        </button>
      )}
      <aside className="mail-side">
        <div className="mail-side-head">
          <span className="mail-side-title">Mailboxes</span>
          <button type="button" className="icon-btn" onClick={() => setSideOpen(false)} title="Collapse mailboxes">
            ‹
          </button>
        </div>
        <button type="button" className="btn mail-compose" onClick={() => setCompose({ to: "", subject: "", body: "" })}>
          ✎ Compose
        </button>
        <form
          className="mail-search"
          onSubmit={(e) => {
            e.preventDefault();
            if (search.trim()) setQ(search.trim());
          }}
        >
          <input
            className="input"
            placeholder="Search mail…"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </form>
        <nav className="mail-folders">
          {FOLDERS.map((f) => (
            <button
              key={f.q}
              type="button"
              className={q === f.q ? "mail-folder active" : "mail-folder"}
              onClick={() => {
                setSearch("");
                setQ(f.q);
              }}
            >
              {f.label}
            </button>
          ))}
        </nav>
      </aside>

      <section className="mail-list">
        {loading ? (
          <div className="mail-muted">Loading…</div>
        ) : err ? (
          <div className="mail-err">{err}</div>
        ) : items.length === 0 ? (
          <div className="mail-muted">No messages.</div>
        ) : (
          <>
            {items.map((m) => (
              <button
                key={m.id}
                type="button"
                className={`mail-row ${m.unread ? "unread" : ""} ${openId === m.id ? "sel" : ""}`}
                onClick={() => open(m.id)}
              >
                <div className="mail-row-top">
                  <span className="mail-row-from">{m.from || "(unknown)"}</span>
                  <span className="mail-row-date">{shortDate(m.date)}</span>
                </div>
                <div className="mail-row-subj">{m.subject}</div>
                <div className="mail-row-snip">{m.snippet}</div>
              </button>
            ))}
            {nextToken && (
              <button type="button" className="btn ghost mail-more" onClick={loadMore}>
                Load more
              </button>
            )}
          </>
        )}
      </section>

      <section className="mail-read">
        <button type="button" className="btn ghost mail-back" onClick={back}>
          ‹ Back
        </button>
        {compose ? (
          <Composer csrf={csrf} value={compose} onClose={() => setCompose(null)} />
        ) : !openId ? (
          <div className="mail-muted mail-read-empty">Select a message to read.</div>
        ) : !msg ? (
          <div className="mail-muted">Loading…</div>
        ) : (
          <article className="mail-msg">
            <h2 className="mail-msg-subj">{msg.subject || "(no subject)"}</h2>
            <div className="mail-msg-meta">
              <div>
                <strong>{msg.from}</strong>
              </div>
              {msg.to && <div className="mail-muted">to {msg.to}</div>}
              <div className="mail-muted">{msg.date}</div>
            </div>
            <div className="mail-msg-actions">
              <button type="button" className="btn ghost" onClick={reply}>
                ↩ Reply
              </button>
            </div>
            <EmailBody msg={msg} />
          </article>
        )}
      </section>
    </div>
  );
}

// EmailBody renders the message: sanitized HTML if present (links forced to a new
// tab), otherwise the plain-text body. Remote images are stripped unless the
// owner has opted in (Settings) — they're a classic open-tracking vector.
function EmailBody({ msg }: { msg: MailMessage }) {
  const ref = useRef<HTMLDivElement>(null);
  const loadImages = getLoadImages();
  const hadImages = /<img\b|background(-image)?\s*[:=]/i.test(msg.html || "");
  // FORBID_TAGS img drops images entirely (no broken placeholders); when blocking
  // we also forbid inline styles so CSS background images can't load either.
  const html = msg.html
    ? DOMPurify.sanitize(msg.html, loadImages ? {} : { FORBID_TAGS: ["img"], FORBID_ATTR: ["style", "background"] })
    : "";
  useEffect(() => {
    ref.current?.querySelectorAll("a").forEach((a) => {
      a.setAttribute("target", "_blank");
      a.setAttribute("rel", "noopener noreferrer");
    });
  }, [html]);

  if (!html) return <div className="mail-body text">{msg.body || msg.snippet}</div>;
  return (
    <>
      {!loadImages && hadImages && (
        <div className="mail-imgnote">Images blocked — turn on “Load remote images” in Settings to display them.</div>
      )}
      <div className="mail-body html" ref={ref} dangerouslySetInnerHTML={{ __html: html }} />
    </>
  );
}

function Composer({
  csrf,
  value,
  onClose,
}: {
  csrf?: string;
  value: Compose;
  onClose: () => void;
}) {
  const [c, setC] = useState<Compose>(value);
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<string | null>(null);

  const set = (k: keyof Compose, v: string) => setC((p) => ({ ...p, [k]: v }));

  const run = async (action: "send" | "draft") => {
    if (!csrf) return;
    setBusy(true);
    setNote(null);
    try {
      if (action === "send") await sendEmail(csrf, c);
      else await createDraft(csrf, c);
      setNote(action === "send" ? "Sent." : "Draft saved.");
      if (action === "send") setTimeout(onClose, 800);
    } catch (e) {
      setNote(String((e as Error).message));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="composer">
      <div className="composer-head">
        <span>New message</span>
        <button type="button" className="icon-btn" onClick={onClose} title="Discard">
          ×
        </button>
      </div>
      <input className="input" placeholder="To" value={c.to} onChange={(e) => set("to", e.target.value)} />
      <input className="input" placeholder="Subject" value={c.subject} onChange={(e) => set("subject", e.target.value)} />
      <textarea
        className="input composer-body"
        placeholder="Write your message…"
        value={c.body}
        onChange={(e) => set("body", e.target.value)}
      />
      <div className="composer-actions">
        <button type="button" className="btn" disabled={busy || !c.to.trim()} onClick={() => run("send")}>
          Send
        </button>
        <button type="button" className="btn ghost" disabled={busy || !c.to.trim()} onClick={() => run("draft")}>
          Save draft
        </button>
        {note && <span className="composer-note">{note}</span>}
      </div>
    </div>
  );
}

// shortDate renders a compact date for the list (time today, else day/month).
function shortDate(raw: string): string {
  const d = new Date(raw);
  if (isNaN(d.getTime())) return "";
  const now = new Date();
  if (d.toDateString() === now.toDateString()) {
    return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  }
  return d.toLocaleDateString([], { day: "2-digit", month: "short" });
}
