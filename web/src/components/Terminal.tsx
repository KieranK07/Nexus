import { useEffect, useRef, useState } from "react";
import { Terminal as Xterm } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { listDirs, terminalWSURL } from "../lib/api";
import { ChatPane } from "./Chat";

// TerminalView hosts the browser-based Claude Code terminal: a tab bar where
// each tab is an independent interactive `claude` session (one PTY, one
// WebSocket) running in a folder picked under the allowlisted base directory.
//
// Panes stay mounted while their tab is backgrounded (hidden, not unmounted) so
// switching tabs never drops a live session. Closing a tab unmounts the pane,
// which closes its socket and kills the PTY on the server.

// chat = structured Claude Code chat · cli = Claude Code TUI in a PTY ·
// shell = a plain OS shell in a PTY. cli + shell share the xterm pane.
type Mode = "chat" | "cli" | "shell";
// dir === null → still on the folder picker; mode is set when the user opens it.
type Tab = { id: string; dir: string | null; mode: Mode };

let seq = 0;
const newId = () => `t${++seq}`;

export function TerminalView() {
  const [tabs, setTabs] = useState<Tab[]>([{ id: newId(), dir: null, mode: "chat" }]);
  const [active, setActive] = useState<string>(tabs[0].id);

  const addTab = () => {
    const t: Tab = { id: newId(), dir: null, mode: "chat" };
    setTabs((ts) => [...ts, t]);
    setActive(t.id);
  };

  const closeTab = (id: string) => {
    setTabs((ts) => {
      const next = ts.filter((t) => t.id !== id);
      // Never leave zero tabs (that left a black screen) — closing the last one
      // drops you back on a fresh folder picker instead.
      if (next.length === 0) {
        const fresh: Tab = { id: newId(), dir: null, mode: "chat" };
        setActive(fresh.id);
        return [fresh];
      }
      if (id === active) setActive(next[next.length - 1].id);
      return next;
    });
  };

  const pickDir = (id: string, dir: string, mode: Mode) =>
    setTabs((ts) => ts.map((t) => (t.id === id ? { ...t, dir, mode } : t)));

  return (
    <div className="term-wrap">
      <div className="term-tabs">
        {tabs.map((t) => (
          <div key={t.id} className={t.id === active ? "term-tab active" : "term-tab"}>
            <button type="button" className="term-tab-label" onClick={() => setActive(t.id)}>
              <span className="term-tab-glyph">
                {t.dir === null ? "+" : t.mode === "chat" ? "◇" : t.mode === "shell" ? "$_" : "›_"}
              </span>
              {t.dir ? t.dir.split("/").pop() || t.dir : "new session"}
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
        <button type="button" className="term-tab-add" title="New session" onClick={addTab}>
          +
        </button>
      </div>

      <div className="term-body">
        {tabs.map((t) => (
          <div
            key={t.id}
            className="term-pane-host"
            style={{ display: t.id === active ? "flex" : "none" }}
          >
            {t.dir === null ? (
              <FolderPicker onPick={(dir, mode) => pickDir(t.id, dir, mode)} />
            ) : t.mode === "chat" ? (
              <ChatPane dir={t.dir} active={t.id === active} />
            ) : (
              <TerminalPane dir={t.dir} active={t.id === active} shell={t.mode === "shell"} />
            )}
          </div>
        ))}
      </div>
    </div>
  );
}

// FolderPicker browses subdirectories under the base and lets the user open a
// session in the current directory, as either a structured chat or a raw
// terminal. Navigation is confined server-side.
function FolderPicker({ onPick }: { onPick: (dir: string, mode: Mode) => void }) {
  const [path, setPath] = useState("");
  const [dirs, setDirs] = useState<string[]>([]);
  const [err, setErr] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    listDirs(path)
      .then((r) => live && (setDirs(r.dirs), setErr(null)))
      .catch((e) => live && setErr(String(e.message)));
    return () => {
      live = false;
    };
  }, [path]);

  const enter = (name: string) => setPath(path ? `${path}/${name}` : name);
  const up = () => setPath(path.split("/").slice(0, -1).join("/"));

  return (
    <div className="fp">
      <div className="fp-head">
        <span className="fp-crumb">/{path}</span>
        <div className="fp-actions">
          <button type="button" className="btn" onClick={() => onPick(path, "chat")}>
            ◇ Open Chat
          </button>
          <button type="button" className="btn ghost" onClick={() => onPick(path, "cli")}>
            ›_ Open CLI
          </button>
          <button type="button" className="btn ghost" onClick={() => onPick(path, "shell")}>
            $_ Open Terminal
          </button>
        </div>
      </div>
      {err ? (
        <div className="fp-err">{err}</div>
      ) : (
        <div className="fp-list">
          {path && (
            <button type="button" className="fp-row" onClick={up}>
              ../
            </button>
          )}
          {dirs.map((d) => (
            <button type="button" className="fp-row" key={d} onClick={() => enter(d)}>
              {d}/
            </button>
          ))}
          {dirs.length === 0 && <div className="fp-row muted">no subdirectories</div>}
        </div>
      )}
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

// TerminalPane renders one PTY stream into an xterm instance and keeps the PTY
// size in sync with the rendered terminal. Claude Code is a full-screen TUI, so
// an accurate cols/rows is essential or it renders garbled.
function TerminalPane({ dir, active, shell }: { dir: string; active: boolean; shell: boolean }) {
  const hostRef = useRef<HTMLDivElement>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const [closed, setClosed] = useState(false);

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

    const ws = new WebSocket(terminalWSURL(dir, "ws", shell));
    ws.binaryType = "arraybuffer";
    const enc = new TextEncoder();

    const sendSize = () => {
      if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ cols: term.cols, rows: term.rows }));
      }
    };

    ws.onopen = () => {
      fit.fit();
      sendSize();
      term.focus();
    };
    ws.onmessage = (ev) => term.write(new Uint8Array(ev.data as ArrayBuffer));
    ws.onclose = () => setClosed(true);

    term.onData((d) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(enc.encode(d));
    });
    term.onResize(sendSize);

    // Refit when the container resizes (window/layout changes).
    const ro = new ResizeObserver(() => {
      if (host.clientWidth > 0 && host.clientHeight > 0) fit.fit();
    });
    ro.observe(host);

    return () => {
      ro.disconnect();
      ws.close();
      term.dispose();
      fitRef.current = null;
    };
  }, [dir, shell]);

  // A backgrounded pane has zero size; refit when it becomes visible again so
  // the PTY matches the now-rendered dimensions.
  useEffect(() => {
    if (active) requestAnimationFrame(() => fitRef.current?.fit());
  }, [active]);

  return (
    <div className="term-pane">
      <div className="term-screen" ref={hostRef} />
      {closed && <div className="term-closed">session ended — close this tab</div>}
    </div>
  );
}
