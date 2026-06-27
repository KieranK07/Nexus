import { useEffect, useRef, useState } from "react";
import { terminalWSURL } from "../lib/api";
import { Select } from "./Select";
import { Markdown } from "./Markdown";

// ConsoleChat is the home-screen assistant: a calm, centered conversation that
// runs on the Claude Code subscription (stream-json over the terminal /chat
// socket — billed to the Pro/Max pool, never the API). It deliberately strips
// the developer surface of the Terminal's ChatPane: no tool cards, no
// permission rail, no slash commands — just Nexus, a model picker, and a thread.

type Msg = {
  id: string;
  role: "user" | "assistant";
  text: string;
  skey?: string; // streaming key while tokens arrive
  streaming?: boolean;
};

const MODELS = [
  { value: "default", label: "Default" },
  { value: "opus", label: "Opus" },
  { value: "sonnet", label: "Sonnet" },
  { value: "haiku", label: "Haiku" },
];

let seq = 0;
const uid = () => `m${++seq}`;

// useScramble plays a one-shot "decrypt" reveal: the word resolves out of random
// glyphs left-to-right on mount. ASCII-only so the monospace width never jumps.
function useScramble(target: string): string {
  const [text, setText] = useState(target);
  useEffect(() => {
    if (window.matchMedia?.("(prefers-reduced-motion: reduce)").matches) return;
    const pool = "ABCDEFGHKMNPRSTUVXYZ0123456789#%&/<>*!?";
    const total = 26;
    let frame = 0;
    const id = setInterval(() => {
      frame++;
      const revealed = Math.floor((frame / total) * target.length);
      let s = "";
      for (let i = 0; i < target.length; i++) {
        s += i < revealed ? target[i] : pool[(Math.random() * pool.length) | 0];
      }
      setText(s);
      if (frame >= total) {
        setText(target);
        clearInterval(id);
      }
    }, 38);
    return () => clearInterval(id);
  }, [target]);
  return text;
}

export function ConsoleChat({ briefing, sub }: { briefing: string; sub?: string }) {
  const [msgs, setMsgs] = useState<Msg[]>([]);
  const [draft, setDraft] = useState("");
  const [model, setModel] = useState("default");
  const [busy, setBusy] = useState(false);
  const [ended, setEnded] = useState(false);
  const mark = useScramble("NEXUS");
  const wsRef = useRef<WebSocket | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const stickRef = useRef(true);
  const streamRef = useRef<{ msgId: string; streamed: Set<string> }>({ msgId: "", streamed: new Set() });

  const sendRaw = (obj: unknown) => {
    const ws = wsRef.current;
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(obj));
  };

  useEffect(() => {
    const ws = new WebSocket(terminalWSURL("", "chat"));
    wsRef.current = ws;
    ws.onopen = () => sendRaw({ type: "control_request", request_id: uid(), request: { subtype: "initialize" } });
    ws.onmessage = (ev) => handleEvent(String(ev.data), setMsgs, setBusy, streamRef.current);
    ws.onclose = () => {
      setBusy(false);
      setEnded(true);
    };
    return () => ws.close();
  }, []);

  // Keep pinned to the bottom only when the reader is already there.
  useEffect(() => {
    const el = scrollRef.current;
    if (el && stickRef.current) el.scrollTop = el.scrollHeight;
  }, [msgs, busy]);

  const onScroll = () => {
    const el = scrollRef.current;
    if (el) stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
  };

  const pickModel = (id: string) => {
    setModel(id);
    sendRaw({ type: "control_request", request_id: uid(), request: { subtype: "set_model", model: id } });
  };

  const send = () => {
    const text = draft.trim();
    if (!text || ended) return;
    const ws = wsRef.current;
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    sendRaw({ type: "user", message: { role: "user", content: [{ type: "text", text }] } });
    setMsgs((p) => [...p, { id: uid(), role: "user", text }]);
    setBusy(true);
    stickRef.current = true;
    setDraft("");
  };

  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      send();
    }
  };

  const empty = msgs.length === 0;

  return (
    <div className={empty ? "cons cons-empty" : "cons"}>
      <div className={busy ? "cons-hero working" : "cons-hero"}>
        <h1 className="cons-mark" aria-label="Nexus">
          <span className="cons-prompt" aria-hidden="true">❯</span>
          <span className="cons-word" data-text="NEXUS">{mark}</span>
          <span className="cons-cursor" aria-hidden="true" />
        </h1>
        <p className="cons-brief">{briefing}</p>
        {empty && sub && <p className="cons-sub">{sub}</p>}
        <div className="cons-modelrow">
          <Select
            className="cons-model"
            ariaLabel="Model"
            value={model}
            onChange={pickModel}
            options={MODELS}
          />
        </div>
      </div>

      {!empty && (
        <div className="cons-scroll" ref={scrollRef} onScroll={onScroll}>
          {msgs.map((m) => (
            <Bubble key={m.id} msg={m} />
          ))}
          {busy && !msgs.some((m) => m.streaming) && <Thinking />}
        </div>
      )}

      <div className="cons-dock">
        <div className="cons-bar">
          <textarea
            className="cons-input"
            placeholder={ended ? "Session ended — reload to start a new one" : "Ask Nexus anything…"}
            value={draft}
            disabled={ended}
            rows={1}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={onKeyDown}
          />
          <button
            type="button"
            className="cons-send"
            onClick={send}
            disabled={ended || busy || !draft.trim()}
            title="Send"
          >
            ↑
          </button>
        </div>
        <div className="cons-foot">Runs on your Claude subscription · ⇧⏎ for a new line</div>
      </div>
    </div>
  );
}

function Bubble({ msg }: { msg: Msg }) {
  const rendered = msg.role === "assistant" && !msg.streaming;
  return (
    <div className={`cons-msg ${msg.role}`}>
      <div className="cons-msg-body">
        {rendered ? (
          <Markdown text={msg.text} />
        ) : (
          <>
            {msg.text}
            {msg.streaming && <span className="caret" />}
          </>
        )}
      </div>
    </div>
  );
}

function Thinking() {
  return (
    <div className="cons-msg assistant">
      <div className="thinking">
        <span />
        <span />
        <span />
      </div>
    </div>
  );
}

// handleEvent folds one stream-json line into the conversation. Only the bits a
// plain chat needs: token deltas, completed assistant text, and turn end. Tool
// calls, permission events, and rate-limit frames are intentionally ignored.
function handleEvent(
  line: string,
  setMsgs: React.Dispatch<React.SetStateAction<Msg[]>>,
  setBusy: React.Dispatch<React.SetStateAction<boolean>>,
  stream: { msgId: string; streamed: Set<string> },
) {
  let ev: any;
  try {
    ev = JSON.parse(line);
  } catch {
    return;
  }

  switch (ev.type) {
    case "stream_event": {
      const e = ev.event;
      if (!e) return;
      if (e.type === "message_start") {
        stream.msgId = e.message?.id ?? "";
      } else if (e.type === "content_block_start" && e.content_block?.type === "text") {
        const skey = `${stream.msgId}:${e.index}`;
        stream.streamed.add(stream.msgId);
        setMsgs((p) => [...p, { id: uid(), role: "assistant", text: "", skey, streaming: true }]);
      } else if (e.type === "content_block_delta" && e.delta?.type === "text_delta") {
        const skey = `${stream.msgId}:${e.index}`;
        setMsgs((p) => p.map((m) => (m.skey === skey ? { ...m, text: m.text + (e.delta.text ?? "") } : m)));
      } else if (e.type === "content_block_stop") {
        const skey = `${stream.msgId}:${e.index}`;
        setMsgs((p) => p.map((m) => (m.skey === skey ? { ...m, streaming: false } : m)));
      }
      return;
    }

    case "assistant": {
      // Fallback when partial streaming didn't fire: append any text blocks once.
      const msgId = ev.message?.id ?? "";
      if (stream.streamed.has(msgId)) return;
      const blocks = ev.message?.content ?? [];
      setMsgs((p) => {
        const next = [...p];
        for (const b of blocks) {
          if (b.type === "text" && b.text?.trim()) {
            next.push({ id: uid(), role: "assistant", text: b.text });
          }
        }
        return next;
      });
      return;
    }

    case "result":
      stream.msgId = "";
      stream.streamed.clear();
      setBusy(false);
      return;
  }
}
