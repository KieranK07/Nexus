import { useEffect, useMemo, useRef, useState } from "react";
import { Terminal as Xterm } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { terminalWSURL, endSession, listChats, type ChatSession } from "../lib/api";
import { ChatPane } from "./Chat";

// ConsoleView is the CONSOLE tab: a terminal-first Claude workspace. The home
// tab is a real interactive shell you can `cd` anywhere in — the prompt is
// wired (server-side, via an injected PowerShell shim) to announce the live
// working directory, which the browser turns into an animated breadcrumb.
//
// Inside that shell:
//   • `claude`        → the shim emits a marker instead of running; the browser
//                       opens the structured GUI session (ChatPane, bypassed
//                       permissions) rooted at the current directory, in a tab.
//   • `claude -cli`   → the shim execs the real CLI in place — the normal TUI.
//   • anything else   → runs in the shell as usual.
//
// SHELL SESSIONS PERSIST. Each shell tab carries a stable session id; the server
// keeps its PTY alive across a socket drop, and the tab list is saved to
// localStorage — so a reloaded tab (or a tunnel blip) reconnects to the same
// running shell instead of a dead one. Chat tabs are ephemeral and not restored.

type Kind = "shell" | "chat";
// sid: shell = PTY session id; chat = claude session id (once known). resume: a
// chat tab that should reopen a past conversation (--resume + load transcript)
// rather than start fresh — set for history-opened and restored-on-reload tabs.
type Tab = { id: string; kind: Kind; dir: string; sid?: string; resume?: boolean };

const rid = () => Math.random().toString(36).slice(2, 10);
const base = (p: string) => p.replace(/[\\/]+$/, "").split(/[\\/]/).pop() || p || "~";
const relTime = (iso: string) => {
  const m = Math.floor((Date.now() - new Date(iso).getTime()) / 60000);
  if (m < 1) return "just now";
  if (m < 60) return `${m}m ago`;
  const h = Math.floor(m / 60);
  return h < 24 ? `${h}h ago` : `${Math.floor(h / 24)}d ago`;
};

const LS_KEY = "nexus.console.v1";
type Persisted = { tabs: Tab[]; active: string; cwds: Record<string, string> };

function loadPersisted(): Persisted | null {
  try {
    const raw = localStorage.getItem(LS_KEY);
    if (!raw) return null;
    const p = JSON.parse(raw);
    return p && Array.isArray(p.tabs) ? (p as Persisted) : null;
  } catch {
    return null;
  }
}

export function ConsoleView({ csrf }: { csrf?: string }) {
  // Restore only shell tabs (chats can't be reattached); fall back to one fresh
  // shell. Their sids reconnect to the live PTYs the server kept running.
  const saved = useMemo(loadPersisted, []);
  const initTabs = useMemo<Tab[]>(() => {
    // Restore shells (reconnect to their live PTYs) and chats with a known
    // session id (reopen + resume that conversation).
    const restored = (saved?.tabs ?? [])
      .filter((t) => t?.sid && (t.kind === "shell" || t.kind === "chat"))
      .map((t) => (t.kind === "chat" ? { ...t, resume: true } : t));
    return restored.length ? restored : [{ id: rid(), kind: "shell", dir: "", sid: rid() }];
  }, [saved]);

  const [tabs, setTabs] = useState<Tab[]>(initTabs);
  const [active, setActive] = useState<string>(
    () => initTabs.find((t) => t.id === saved?.active)?.id ?? initTabs[0].id,
  );
  const [cwds, setCwds] = useState<Record<string, string>>(() => {
    const keep: Record<string, string> = {};
    if (saved?.cwds) for (const t of initTabs) if (saved.cwds[t.id]) keep[t.id] = saved.cwds[t.id];
    return keep;
  });

  const [history, setHistory] = useState<ChatSession[] | null>(null);
  const [showHistory, setShowHistory] = useState(false);

  // Persist shells (always have a sid) and chats once their session id is known,
  // so a reload reconnects to the same live PTYs / resumes the same conversations.
  useEffect(() => {
    const persist: Persisted = {
      tabs: tabs.filter((t) => !!t.sid && (t.kind === "shell" || t.kind === "chat")),
      active,
      cwds,
    };
    try {
      localStorage.setItem(LS_KEY, JSON.stringify(persist));
    } catch {
      /* storage full/blocked — persistence is best-effort */
    }
  }, [tabs, active, cwds]);

  const addShell = () => {
    const t: Tab = { id: rid(), kind: "shell", dir: "", sid: rid() };
    setTabs((ts) => [...ts, t]);
    setActive(t.id);
  };

  const closeTab = (id: string) => {
    const t = tabs.find((x) => x.id === id);
    if (csrf && t?.kind === "shell" && t.sid) endSession(csrf, t.sid); // end the PTY, don't leak it
    setCwds((m) => {
      const { [id]: _drop, ...rest } = m;
      return rest;
    });
    setTabs((ts) => {
      const next = ts.filter((x) => x.id !== id);
      if (next.length === 0) {
        const fresh: Tab = { id: rid(), kind: "shell", dir: "", sid: rid() };
        setActive(fresh.id);
        return [fresh];
      }
      if (id === active) setActive(next[next.length - 1].id);
      return next;
    });
  };

  // Launch a fresh GUI Claude session in the directory the shell was sitting in.
  const launchChat = (dir: string) => {
    const t: Tab = { id: rid(), kind: "chat", dir };
    setTabs((ts) => [...ts, t]);
    setActive(t.id);
  };

  // Record a chat tab's live session id (from its init event) so it persists and
  // can be resumed after a reload.
  const setChatSid = (tabId: string, sid: string) =>
    setTabs((ts) => ts.map((t) => (t.id === tabId && t.sid !== sid ? { ...t, sid } : t)));

  const openHistory = () => {
    if (showHistory) {
      setShowHistory(false);
      return;
    }
    setShowHistory(true);
    setHistory(null);
    listChats()
      .then(setHistory)
      .catch(() => setHistory([]));
  };

  // Reopen a past conversation: a chat tab that loads its transcript and resumes.
  const openOldChat = (s: ChatSession) => {
    const t: Tab = { id: rid(), kind: "chat", dir: s.dir, sid: s.id, resume: true };
    setTabs((ts) => [...ts, t]);
    setActive(t.id);
    setShowHistory(false);
  };

  const label = (t: Tab) =>
    t.kind === "chat" ? base(t.dir) : cwds[t.id] ? base(cwds[t.id]) : "terminal";

  return (
    <div className="term-wrap">
      <div className="con-brand">
        <h1 className="cons-mark" aria-label="Nexus">
          <span className="cons-prompt" aria-hidden="true">❯</span>
          <span className="cons-word" data-text="NEXUS">NEXUS</span>
          <span className="cons-cursor" aria-hidden="true" />
        </h1>
        <span className="con-brand-tag">CONSOLE</span>
      </div>
      <div className="term-tabs">
        {tabs.map((t) => (
          <div key={t.id} className={t.id === active ? "term-tab active" : "term-tab"}>
            <button type="button" className="term-tab-label" onClick={() => setActive(t.id)}>
              <span className="term-tab-glyph">{t.kind === "chat" ? "◇" : "❯_"}</span>
              {label(t)}
            </button>
            <button
              type="button"
              className="term-tab-close"
              title="Close session"
              onClick={() => closeTab(t.id)}
            >
              ×
            </button>
          </div>
        ))}
        <button type="button" className="term-tab-add" title="New terminal" onClick={addShell}>
          +
        </button>
        <button
          type="button"
          className={showHistory ? "term-tab-hist active" : "term-tab-hist"}
          title="Open a past Claude conversation"
          onClick={openHistory}
        >
          ⟲
        </button>
      </div>

      {showHistory && (
        <div className="term-history">
          <div className="term-history-head">PAST CONVERSATIONS</div>
          <div className="term-history-list">
            {history === null ? (
              <div className="term-history-empty">Loading…</div>
            ) : history.length === 0 ? (
              <div className="term-history-empty">No past conversations</div>
            ) : (
              history.map((s) => (
                <button
                  key={s.id}
                  type="button"
                  className="term-history-row"
                  onClick={() => openOldChat(s)}
                >
                  <span className="term-history-title">{s.title}</span>
                  <span className="term-history-meta">
                    {base(s.dir)} · {relTime(s.time)}
                  </span>
                </button>
              ))
            )}
          </div>
        </div>
      )}

      <div className="term-body">
        {tabs.map((t) => (
          <div
            key={t.id}
            className="term-pane-host"
            style={{ display: t.id === active ? "flex" : "none" }}
          >
            {t.kind === "chat" ? (
              <ChatPane
                dir={t.dir}
                active={t.id === active}
                resume={t.resume && t.sid ? t.sid : undefined}
                loadId={t.resume && t.sid ? t.sid : undefined}
                onSession={(id) => setChatSid(t.id, id)}
              />
            ) : (
              <ShellPane
                dir={t.dir}
                sid={t.sid!}
                active={t.id === active}
                initialCwd={cwds[t.id]}
                onCwd={(p) => setCwds((m) => (m[t.id] === p ? m : { ...m, [t.id]: p }))}
                onLaunch={launchChat}
              />
            )}
          </div>
        ))}
      </div>
    </div>
  );
}

const XTERM_THEME = {
  background: "#0a0a0b",
  foreground: "#e6e6e8",
  cursor: "#3ecf8e",
  selectionBackground: "#2aa87344",
  black: "#0a0a0b",
  brightBlack: "#44444b",
  green: "#3ecf8e",
  red: "#d36a6a",
  yellow: "#d8b36a",
  white: "#e6e6e8",
};

// ShellPane is the interactive shell: a PTY streamed into xterm, plus the
// breadcrumb that animates as you move between directories and the marker plumbing
// that opens GUI Claude sessions. It connects with a stable session id, and on an
// unexpected socket close (reload elsewhere, tunnel blip) it reconnects and
// reattaches — the server replays the scrollback so the terminal picks up where
// it left off. "session ended" (the shell process exited) stops the retries.
function ShellPane({
  dir,
  sid,
  active,
  initialCwd,
  onCwd,
  onLaunch,
}: {
  dir: string;
  sid: string;
  active: boolean;
  initialCwd?: string;
  onCwd: (path: string) => void;
  onLaunch: (dir: string) => void;
}) {
  const hostRef = useRef<HTMLDivElement>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const [status, setStatus] = useState<"live" | "reconnecting" | "ended">("live");
  const [cwd, setCwd] = useState(initialCwd ?? "");
  const [bump, setBump] = useState(0); // increments on cwd change to replay the animation

  // Keep the latest callbacks in refs so the socket effect never re-runs.
  const cbRef = useRef({ onCwd, onLaunch });
  cbRef.current = { onCwd, onLaunch };

  useEffect(() => {
    const host = hostRef.current;
    if (!host) return;

    const term = new Xterm({
      cursorBlink: true,
      fontFamily: '"JetBrains Mono", ui-monospace, monospace',
      fontSize: 13,
      theme: XTERM_THEME,
      allowProposedApi: true,
    });
    const fit = new FitAddon();
    fitRef.current = fit;
    term.loadAddon(fit);
    term.open(host);
    fit.fit();

    const enc = new TextEncoder();
    let ws: WebSocket | null = null;
    let done = false;
    let retry: number | undefined;

    const sendSize = () => {
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ cols: term.cols, rows: term.rows }));
      }
    };

    const connect = () => {
      // Clear before (re)attaching; the server replays the scrollback on attach,
      // so this repaints current state without duplicating history.
      term.reset();
      const sock = new WebSocket(terminalWSURL(dir, "ws", true, false, sid));
      sock.binaryType = "arraybuffer";
      ws = sock;

      sock.onopen = () => {
        setStatus("live");
        fit.fit();
        sendSize();
        term.focus();
      };
      sock.onmessage = (ev) => {
        // Binary = raw PTY bytes for xterm. Text = a control signal the server
        // pushed from the shell's loopback callback (cwd change / claude launch).
        if (typeof ev.data === "string") {
          let sig: { nexus?: string; dir?: string };
          try {
            sig = JSON.parse(ev.data);
          } catch {
            return;
          }
          const path = sig.dir ?? "";
          if (sig.nexus === "cwd") {
            setCwd((prev) => {
              if (prev !== path) setBump((b) => b + 1);
              return path;
            });
            cbRef.current.onCwd(path);
          } else if (sig.nexus === "claude") {
            cbRef.current.onLaunch(path);
          }
          return;
        }
        term.write(new Uint8Array(ev.data as ArrayBuffer));
      };
      sock.onclose = (ev) => {
        if (done) return;
        // The server closes with this reason only when the shell itself exited.
        if (ev.reason === "session ended") {
          setStatus("ended");
          return;
        }
        setStatus("reconnecting");
        retry = window.setTimeout(connect, 1200);
      };
    };
    connect();

    term.onData((d) => {
      if (ws && ws.readyState === WebSocket.OPEN) ws.send(enc.encode(d));
    });
    term.onResize(sendSize);

    const ro = new ResizeObserver(() => {
      if (host.clientWidth > 0 && host.clientHeight > 0) fit.fit();
    });
    ro.observe(host);

    return () => {
      done = true;
      if (retry) clearTimeout(retry);
      ro.disconnect();
      ws?.close();
      term.dispose();
      fitRef.current = null;
    };
  }, [dir, sid]);

  useEffect(() => {
    if (active) requestAnimationFrame(() => fitRef.current?.fit());
  }, [active]);

  const segs = cwd ? cwd.replace(/[\\/]+$/, "").split(/[\\/]/).filter(Boolean) : [];

  return (
    <div className="sh-pane">
      <div className="sh-crumb" key={bump}>
        <span className="sh-crumb-ico" aria-hidden="true">❯</span>
        {segs.length === 0 ? (
          <span className="sh-seg">~</span>
        ) : (
          segs.map((s, i) => (
            <span className="sh-seg-wrap" key={i} style={{ animationDelay: `${i * 45}ms` }}>
              {i > 0 && <span className="sh-sep">/</span>}
              <span className="sh-seg">{s}</span>
            </span>
          ))
        )}
        <span className="sh-sweep" />
      </div>
      <div className="sh-screen" ref={hostRef} />
      {status === "reconnecting" && <div className="term-reconnect">reconnecting…</div>}
      {status === "ended" && <div className="term-closed">session ended — close this tab</div>}
    </div>
  );
}
