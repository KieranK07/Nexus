import { useEffect, useMemo, useRef, useState } from "react";
import { terminalWSURL, getChatLog } from "../lib/api";
import { Select } from "./Select";
import { Markdown } from "./Markdown";

// ChatPane renders a structured Claude Code session as a real UI (not a
// terminal). The browser owns the stream-json protocol end to end: user turns
// and control_requests (initialize, set_model, set_permission_mode, interrupt)
// go out as JSON over the WebSocket; Claude Code's structured events stream back
// and are parsed into message bubbles, tool-call cards, and a live status rail.

type Block =
  | { type: "text"; text: string }
  | { type: "image"; source: { type: "base64"; media_type: string; data: string } };

type ToolItem = {
  kind: "tool";
  uid: string;
  id: string;
  name: string;
  input: unknown;
  result?: string;
  isError?: boolean;
  denied?: boolean; // blocked by the current permission mode (auto-denied, not run)
};
type TextItem = {
  kind: "text";
  uid: string;
  role: "user" | "assistant";
  text: string;
  skey?: string; // streaming key `${msgId}:${blockIndex}` while tokens arrive
  streaming?: boolean; // true → show the live cursor
  thinking?: boolean; // extended-thinking block → render as a "Thought" indicator
  thinkTokens?: number; // reasoning-token estimate (thinking text itself is redacted)
};
type Item = TextItem | ToolItem;

type Cmd = { name: string; description: string };

type Status = {
  model: string;
  mode: PermMode;
  contextPct: number | null;
  limit: string | null;
  busy: boolean;
  ended: boolean;
};

// Permission modes Claude Code cycles through (shift+tab). We launch in
// bypassPermissions (the headless agent has no prompt to approve tool use), but
// the owner can dial it back live.
const MODES = ["bypassPermissions", "default", "acceptEdits", "plan"] as const;
type PermMode = (typeof MODES)[number];
const MODE_LABEL: Record<PermMode, string> = {
  bypassPermissions: "BYPASS",
  default: "ASK",
  acceptEdits: "AUTO-EDIT",
  plan: "PLAN",
};

// Model aliases the CLI resolves; "default" defers to the account default.
const MODELS = [
  { id: "default", label: "Default" },
  { id: "sonnet", label: "Sonnet" },
  { id: "opus", label: "Opus" },
  { id: "haiku", label: "Haiku" },
];

const NUMBER = (n: unknown) => (typeof n === "number" ? n : 0);
let uidSeq = 0;
const uid = () => `i${++uidSeq}`;

type Attachment = { name: string; mediaType: string; data: string; isImage: boolean };

export type { Status as ChatStatus };

export function ChatPane({
  dir,
  active,
  cont = false,
  resume,
  loadId,
  onStatus,
  onSession,
}: {
  dir: string;
  active: boolean;
  cont?: boolean;
  resume?: string; // reopen a specific past conversation (claude --resume)
  loadId?: string; // preload this conversation's transcript for display
  onStatus?: (s: Status) => void;
  onSession?: (id: string) => void; // fires with the live session id (for persistence)
}) {
  const [items, setItems] = useState<Item[]>([]);
  const [commands, setCommands] = useState<Cmd[]>([]);
  const [status, setStatus] = useState<Status>({
    model: "",
    mode: "bypassPermissions",
    contextPct: null,
    limit: null,
    busy: false,
    ended: false,
  });
  const [draft, setDraft] = useState("");
  const [attachments, setAttachments] = useState<Attachment[]>([]);
  const [acIndex, setAcIndex] = useState(0);
  const [gen, setGen] = useState(0); // bump to drop the socket and start a fresh session
  const wsRef = useRef<WebSocket | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const stickRef = useRef(true); // is the scroll view pinned to the bottom?
  const fileRef = useRef<HTMLInputElement>(null);
  // streaming bookkeeping: current assistant message id + which ids we've already
  // typewritten, so the final `assistant` event doesn't re-append streamed text.
  const streamRef = useRef<{ msgId: string; streamed: Set<string> }>({ msgId: "", streamed: new Set() });

  // --- protocol senders ---
  const sendRaw = (obj: unknown) => {
    const ws = wsRef.current;
    if (ws && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify(obj));
  };
  const control = (subtype: string, extra: Record<string, unknown> = {}) =>
    sendRaw({ type: "control_request", request_id: uid(), request: { subtype, ...extra } });

  // Preload a past conversation's transcript (opening from history / restored on
  // reload) so its messages render before the resumed session goes live.
  useEffect(() => {
    if (!loadId) return;
    let cancelled = false;
    getChatLog(dir, loadId)
      .then((text) => !cancelled && setItems(parseTranscript(text)))
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [dir, loadId]);

  const onSessionRef = useRef(onSession);
  onSessionRef.current = onSession;

  useEffect(() => {
    const ws = new WebSocket(terminalWSURL(dir, "chat", false, cont, undefined, resume));
    wsRef.current = ws;
    ws.onopen = () => ws.send(JSON.stringify({ type: "control_request", request_id: uid(), request: { subtype: "initialize" } }));
    ws.onmessage = (ev) =>
      handleEvent(String(ev.data), setItems, setStatus, setCommands, streamRef.current, onSessionRef.current);
    ws.onclose = () => setStatus((s) => ({ ...s, busy: false, ended: true }));
    return () => ws.close();
  }, [dir, cont, gen, resume]);

  // Lift status to the parent so the session rail + monitor can show live model,
  // context and state for this session even while it's backgrounded. onStatus is
  // held in a ref so a new callback identity each parent render can't loop us —
  // we only fire when status itself changes.
  const onStatusRef = useRef(onStatus);
  onStatusRef.current = onStatus;
  useEffect(() => onStatusRef.current?.(status), [status]);

  // clear = drop the current claude process and spawn a fresh one (empty context).
  const clear = () => {
    setItems([]);
    setStatus((s) => ({ ...s, contextPct: null, ended: false, busy: false }));
    streamRef.current = { msgId: "", streamed: new Set() };
    setGen((g) => g + 1);
  };
  // openSlash seeds the composer with "/" so the existing autocomplete opens.
  const openSlash = () => setDraft("/");

  // Stick to the bottom only when the user is already there — never yank them up
  // mid-read or while they're expanding a tool card.
  useEffect(() => {
    const el = scrollRef.current;
    if (el && active && stickRef.current) el.scrollTop = el.scrollHeight;
  }, [items, status.busy, active]);

  const onScroll = () => {
    const el = scrollRef.current;
    if (el) stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
  };

  // slash-command autocomplete: active while the draft is a bare "/token".
  const slashQuery = useMemo(() => {
    const m = /^\/([\w-]*)$/.exec(draft);
    return m ? m[1].toLowerCase() : null;
  }, [draft]);
  const matches = useMemo(
    () => (slashQuery === null ? [] : commands.filter((c) => c.name.slice(1).toLowerCase().startsWith(slashQuery)).slice(0, 8)),
    [slashQuery, commands],
  );
  useEffect(() => setAcIndex(0), [slashQuery]);

  const setModel = (id: string) => {
    control("set_model", { model: id });
    setStatus((s) => ({ ...s, model: id }));
  };
  const cycleMode = () => {
    const next = MODES[(MODES.indexOf(status.mode) + 1) % MODES.length];
    control("set_permission_mode", { mode: next });
    setStatus((s) => ({ ...s, mode: next }));
  };
  const interrupt = () => control("interrupt");

  const addFiles = async (files: FileList | null) => {
    if (!files) return;
    const next: Attachment[] = [];
    for (const f of Array.from(files)) {
      const data = await readBase64(f);
      next.push({ name: f.name, mediaType: f.type || "application/octet-stream", data, isImage: f.type.startsWith("image/") });
    }
    setAttachments((a) => [...a, ...next]);
  };

  const send = () => {
    const text = draft.trim();
    if ((!text && attachments.length === 0) || status.ended) return;
    const ws = wsRef.current;
    if (!ws || ws.readyState !== WebSocket.OPEN) return;

    const content: Block[] = [];
    const labels: string[] = [];
    for (const a of attachments) {
      if (a.isImage) {
        content.push({ type: "image", source: { type: "base64", media_type: a.mediaType, data: a.data } });
        labels.push(`🖼 ${a.name}`);
      } else {
        // Non-image: inline its decoded contents as text so Claude can read it.
        content.push({ type: "text", text: `Attached file "${a.name}":\n${decodeText(a.data)}` });
        labels.push(`📎 ${a.name}`);
      }
    }
    if (text) content.push({ type: "text", text });

    sendRaw({ type: "user", message: { role: "user", content } });
    const shown = [labels.join("  "), text].filter(Boolean).join("\n");
    setItems((prev) => [...prev, { kind: "text", uid: uid(), role: "user", text: shown }]);
    setStatus((s) => ({ ...s, busy: true }));
    stickRef.current = true;
    setDraft("");
    setAttachments([]);
  };

  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (matches.length) {
      if (e.key === "ArrowDown") return (e.preventDefault(), setAcIndex((i) => (i + 1) % matches.length));
      if (e.key === "ArrowUp") return (e.preventDefault(), setAcIndex((i) => (i - 1 + matches.length) % matches.length));
      if (e.key === "Tab" || (e.key === "Enter" && !e.shiftKey)) {
        e.preventDefault();
        setDraft(matches[acIndex].name + " ");
        return;
      }
    }
    if (e.key === "Tab" && e.shiftKey) {
      e.preventDefault();
      cycleMode();
      return;
    }
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      send();
    }
  };

  return (
    <div className="chat">
      <StatusRail
        status={status}
        dir={dir}
        onModel={setModel}
        onMode={cycleMode}
        onInterrupt={interrupt}
        onSlash={openSlash}
        onClear={clear}
      />

      <div className="chat-scroll" ref={scrollRef} onScroll={onScroll}>
        {items.length === 0 && !status.busy && (
          <div className="chat-hello">
            <div className="chat-hello-glyph">◇</div>
            <div className="chat-hello-line">
              Claude Code · <span className="mono">{dir || "base"}</span>
            </div>
            <div className="chat-hello-sub">
              Ask anything. Drop images or files, type <span className="mono">/</span> for commands,
              <span className="mono"> ⇧⏎</span> for newline, <span className="mono">⇧⇥</span> to cycle modes.
            </div>
          </div>
        )}
        {items.map((it) =>
          it.kind === "text" ? (
            it.thinking ? (
              <ThinkingBlock key={it.uid} text={it.text} streaming={it.streaming} tokens={it.thinkTokens} />
            ) : (
              <MessageBubble key={it.uid} role={it.role} text={it.text} streaming={it.streaming} />
            )
          ) : (
            <ToolCard key={it.uid} tool={it} />
          ),
        )}
        {status.busy && !items.some((it) => it.kind === "text" && it.streaming) && <Thinking />}
      </div>

      {matches.length > 0 && (
        <div className="ac">
          {matches.map((c, i) => (
            <button
              type="button"
              key={c.name}
              className={i === acIndex ? "ac-row active" : "ac-row"}
              onMouseEnter={() => setAcIndex(i)}
              onClick={() => setDraft(c.name + " ")}
            >
              <span className="ac-name mono">{c.name}</span>
              <span className="ac-desc">{c.description}</span>
            </button>
          ))}
        </div>
      )}

      {attachments.length > 0 && (
        <div className="chat-attach">
          {attachments.map((a, i) => (
            <div className="chip" key={i}>
              <span className="chip-ico">{a.isImage ? "🖼" : "📎"}</span>
              <span className="chip-name">{a.name}</span>
              <button type="button" className="chip-x" onClick={() => setAttachments((x) => x.filter((_, j) => j !== i))}>
                ×
              </button>
            </div>
          ))}
        </div>
      )}

      <div className={status.busy ? "chat-input busy" : "chat-input"}>
        <button
          type="button"
          className="chat-attach-btn"
          title="Attach images or files"
          disabled={status.ended}
          onClick={() => fileRef.current?.click()}
        >
          ＋
        </button>
        <input
          ref={fileRef}
          type="file"
          multiple
          hidden
          onChange={(e) => {
            addFiles(e.target.files);
            e.target.value = "";
          }}
        />
        <textarea
          className="chat-textarea"
          placeholder={status.ended ? "session ended — close this tab" : "Message Claude Code…"}
          value={draft}
          disabled={status.ended}
          onChange={(e) => setDraft(e.target.value)}
          onPaste={(e) => {
            const imgs = Array.from(e.clipboardData.files).filter((f) => f.type.startsWith("image/"));
            if (imgs.length) {
              e.preventDefault();
              const dt = new DataTransfer();
              imgs.forEach((f) => dt.items.add(f));
              addFiles(dt.files);
            }
          }}
          onKeyDown={onKeyDown}
        />
        {status.busy ? (
          <button type="button" className="chat-send stop" title="Interrupt" onClick={interrupt}>
            ■
          </button>
        ) : (
          <button type="button" className="chat-send" onClick={send} disabled={status.ended}>
            ▸
          </button>
        )}
      </div>
    </div>
  );
}

// handleEvent parses one stream-json line and folds it into the UI state.
function handleEvent(
  line: string,
  setItems: React.Dispatch<React.SetStateAction<Item[]>>,
  setStatus: React.Dispatch<React.SetStateAction<Status>>,
  setCommands: React.Dispatch<React.SetStateAction<Cmd[]>>,
  stream: { msgId: string; streamed: Set<string> },
  onSession?: (id: string) => void,
) {
  let ev: any;
  try {
    ev = JSON.parse(line);
  } catch {
    return;
  }

  switch (ev.type) {
    case "system":
      if (ev.subtype === "init") {
        if (ev.session_id) onSession?.(ev.session_id); // for tab persistence / resume
        if (ev.model) setStatus((s) => ({ ...s, model: ev.model }));
        if (ev.permissionMode) setStatus((s) => ({ ...s, mode: ev.permissionMode }));
        if (Array.isArray(ev.slash_commands)) setCommands((c) => (c.length ? c : normalizeCmds(ev.slash_commands)));
      }
      return;

    case "control_response": {
      const cmds = ev.response?.response?.commands;
      if (Array.isArray(cmds)) setCommands(normalizeCmds(cmds));
      return;
    }

    // Token-level deltas (--include-partial-messages) drive the typewriter. We
    // build assistant text live here; the trailing `assistant` event then only
    // contributes tool_use blocks (text is already on screen, deduped by msgId).
    case "stream_event": {
      const e = ev.event;
      if (!e) return;
      if (e.type === "message_start") {
        stream.msgId = e.message?.id ?? "";
      } else if (e.type === "content_block_start" && (e.content_block?.type === "text" || e.content_block?.type === "thinking")) {
        const thinking = e.content_block.type === "thinking";
        const skey = `${stream.msgId}:${e.index}`;
        stream.streamed.add(stream.msgId);
        setItems((prev) => [...prev, { kind: "text", uid: uid(), role: "assistant", text: "", skey, streaming: true, thinking }]);
      } else if (e.type === "content_block_delta" && (e.delta?.type === "text_delta" || e.delta?.type === "thinking_delta")) {
        // signature_delta (thinking signatures) carries no display text and is ignored.
        // thinking_delta on the subscription redacts the reasoning text (thinking:""),
        // exposing only a running estimated_tokens count — surface that as progress.
        const skey = `${stream.msgId}:${e.index}`;
        const chunk = e.delta.text ?? e.delta.thinking ?? "";
        const est = typeof e.delta.estimated_tokens === "number" ? e.delta.estimated_tokens : undefined;
        setItems((prev) =>
          prev.map((it) =>
            it.kind === "text" && it.skey === skey
              ? { ...it, text: it.text + chunk, thinkTokens: est ?? it.thinkTokens }
              : it,
          ),
        );
      } else if (e.type === "content_block_stop") {
        const skey = `${stream.msgId}:${e.index}`;
        setItems((prev) => prev.map((it) => (it.kind === "text" && it.skey === skey ? { ...it, streaming: false } : it)));
      }
      return;
    }

    case "assistant": {
      const blocks = ev.message?.content ?? [];
      const model = ev.message?.model;
      const msgId = ev.message?.id ?? "";
      if (model) setStatus((s) => ({ ...s, model }));
      // If we already typewrote this message's text via stream_event, skip its
      // text blocks; otherwise (no partial stream) fall back to appending them.
      const streamedText = stream.streamed.has(msgId);
      setItems((prev) => {
        const next = [...prev];
        for (const b of blocks) {
          if (b.type === "text" && b.text?.trim()) {
            if (!streamedText) next.push({ kind: "text", uid: uid(), role: "assistant", text: b.text });
          } else if (b.type === "thinking" && b.thinking?.trim()) {
            if (!streamedText) next.push({ kind: "text", uid: uid(), role: "assistant", text: b.thinking, thinking: true });
          } else if (b.type === "tool_use") {
            next.push({ kind: "tool", uid: uid(), id: b.id, name: b.name, input: b.input });
          }
        }
        return next;
      });
      return;
    }

    case "user": {
      // Tool results arrive as a synthetic user message; attach to their card.
      const blocks = ev.message?.content ?? [];
      setItems((prev) => {
        const next = [...prev];
        for (const b of blocks) {
          if (b.type !== "tool_result") continue;
          const idx = next.findIndex((it) => it.kind === "tool" && it.id === b.tool_use_id);
          if (idx >= 0) {
            const t = next[idx] as ToolItem;
            next[idx] = { ...t, result: blockText(b.content), isError: !!b.is_error };
          }
        }
        return next;
      });
      return;
    }

    case "rate_limit_event": {
      const info = ev.rate_limit_info;
      if (info) {
        const when = info.resetsAt
          ? new Date(info.resetsAt * 1000).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
          : "";
        setStatus((s) => ({ ...s, limit: `${info.status}${when ? " · resets " + when : ""}` }));
      }
      return;
    }

    case "result": {
      const u = ev.usage ?? {};
      const used =
        NUMBER(u.input_tokens) +
        NUMBER(u.cache_read_input_tokens) +
        NUMBER(u.cache_creation_input_tokens) +
        NUMBER(u.output_tokens);
      const model = ev.modelUsage ? Object.values<any>(ev.modelUsage)[0] : null;
      const window = NUMBER(model?.contextWindow) || 200000;
      // Tools the permission mode auto-denied (never ran) — flag their cards.
      const denied = new Set<string>(
        Array.isArray(ev.permission_denials) ? ev.permission_denials.map((d: any) => d.tool_use_id) : [],
      );
      setItems((prev) =>
        denied.size === 0
          ? prev
          : prev.map((it) => (it.kind === "tool" && denied.has(it.id) ? { ...it, denied: true } : it)),
      );
      stream.msgId = "";
      stream.streamed.clear();
      setStatus((s) => ({ ...s, busy: false, contextPct: (used / window) * 100 }));
      return;
    }
  }
}

// parseTranscript folds a stored session transcript (newline-delimited JSON, one
// record per line) into the same Item[] the live stream produces, so a reopened
// conversation renders exactly like a live one. User turns wrapped in <...> tags
// (system reminders, command metadata) are skipped so they don't show as prompts.
function parseTranscript(text: string): Item[] {
  const items: Item[] = [];
  const userText = (t: string) => {
    const s = t.trim();
    if (s && !s.startsWith("<")) items.push({ kind: "text", uid: uid(), role: "user", text: t });
  };
  for (const line of text.split("\n")) {
    if (!line.trim()) continue;
    let rec: any;
    try {
      rec = JSON.parse(line);
    } catch {
      continue;
    }
    if (rec.type === "user") {
      const c = rec.message?.content;
      if (typeof c === "string") userText(c);
      else if (Array.isArray(c)) {
        for (const b of c) {
          if (b?.type === "text" && b.text) userText(b.text);
          else if (b?.type === "tool_result") {
            const idx = items.findIndex((it) => it.kind === "tool" && (it as ToolItem).id === b.tool_use_id);
            if (idx >= 0) {
              const t = items[idx] as ToolItem;
              items[idx] = { ...t, result: blockText(b.content), isError: !!b.is_error };
            }
          }
        }
      }
    } else if (rec.type === "assistant") {
      for (const b of rec.message?.content ?? []) {
        if (b?.type === "text" && b.text?.trim()) items.push({ kind: "text", uid: uid(), role: "assistant", text: b.text });
        else if (b?.type === "thinking" && b.thinking?.trim())
          items.push({ kind: "text", uid: uid(), role: "assistant", text: b.thinking, thinking: true });
        else if (b?.type === "tool_use") items.push({ kind: "tool", uid: uid(), id: b.id, name: b.name, input: b.input });
      }
    }
  }
  return items;
}

function normalizeCmds(raw: any[]): Cmd[] {
  return raw
    .map((c) => {
      const name = typeof c === "string" ? c : c?.name;
      if (!name) return null;
      return { name: name.startsWith("/") ? name : "/" + name, description: (typeof c === "object" && c?.description) || "" };
    })
    .filter(Boolean) as Cmd[];
}

// blockText flattens a tool_result content (string or array of text blocks).
function blockText(content: unknown): string {
  if (typeof content === "string") return content;
  if (Array.isArray(content)) {
    return content
      .map((c: any) => (typeof c === "string" ? c : c?.text ?? ""))
      .join("")
      .trim();
  }
  return "";
}

function readBase64(file: File): Promise<string> {
  return new Promise((res, rej) => {
    const r = new FileReader();
    r.onload = () => res(String(r.result).split(",")[1] ?? "");
    r.onerror = rej;
    r.readAsDataURL(file);
  });
}

function decodeText(b64: string): string {
  try {
    return new TextDecoder().decode(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)));
  } catch {
    return "(binary file omitted)";
  }
}

function StatusRail({
  status,
  dir,
  onModel,
  onMode,
  onInterrupt,
  onSlash,
  onClear,
}: {
  status: Status;
  dir: string;
  onModel: (id: string) => void;
  onMode: () => void;
  onInterrupt: () => void;
  onSlash: () => void;
  onClear: () => void;
}) {
  return (
    <div className="rail">
      <div className="rail-brand">
        <span className="rail-dot" />
        CLAUDE CODE
      </div>
      <div className="rail-path mono">/{dir}</div>
      <div className="rail-spacer" />

      <Select
        className="rail-sel"
        ariaLabel="Model"
        align="right"
        value={MODELS.some((m) => m.id === status.model) ? status.model : "default"}
        onChange={onModel}
        options={MODELS.map((m) => ({ value: m.id, label: m.label }))}
      />

      <button type="button" className="rail-chip mono" onClick={onMode} title="Permission mode — ⇧⇥ to cycle">
        {MODE_LABEL[status.mode]}
      </button>

      <button type="button" className="rail-icon" onClick={onSlash} title="Slash commands & skills" disabled={status.ended}>
        /
      </button>
      <button type="button" className="rail-icon" onClick={onClear} title="Clear context — start a fresh session">
        ⟳
      </button>

      <Readout
        label="CONTEXT"
        value={status.contextPct === null ? "—" : `${status.contextPct.toFixed(1)}%`}
        meter={status.contextPct ?? undefined}
      />
      <Readout label="5H LIMIT" value={status.limit ?? "—"} />

      {status.busy ? (
        <button type="button" className="rail-state busy" onClick={onInterrupt} title="Interrupt">
          ■ STOP
        </button>
      ) : (
        <div className={status.ended ? "rail-state off" : "rail-state idle"}>
          {status.ended ? "OFFLINE" : "READY"}
        </div>
      )}
    </div>
  );
}

function Readout({ label, value, meter }: { label: string; value: string; meter?: number }) {
  return (
    <div className="readout">
      <div className="readout-label">{label}</div>
      <div className="readout-value">{value}</div>
      {meter !== undefined && (
        <div className="readout-meter">
          <span style={{ width: `${Math.min(100, meter)}%` }} />
        </div>
      )}
    </div>
  );
}

function MessageBubble({ role, text, streaming }: { role: "user" | "assistant"; text: string; streaming?: boolean }) {
  // Assistant turns render as markdown once complete; while tokens are still
  // streaming we show raw text + a caret (re-highlighting every token flickers
  // and is wasteful). User turns stay verbatim.
  const rendered = role === "assistant" && !streaming;
  return (
    <div className={`msg ${role}`}>
      <div className="msg-role">{role === "user" ? "YOU" : "CLAUDE"}</div>
      <div className="msg-body">
        {rendered ? (
          <Markdown text={text} />
        ) : (
          <>
            {text}
            {streaming && <span className="caret" />}
          </>
        )}
      </div>
    </div>
  );
}

// ThinkingBlock renders an extended-thinking block. On the Pro/Max subscription
// the reasoning text is redacted (the stream sends thinking:"" plus an
// estimated_tokens count), so with no text we show a compact "Thinking… → Thought"
// status with that estimate. If real thinking text is ever present, it renders as
// a collapsible body (live while streaming, auto-collapsed once done).
function ThinkingBlock({ text, streaming, tokens }: { text: string; streaming?: boolean; tokens?: number }) {
  const hasText = text.trim().length > 0;
  const [open, setOpen] = useState(false);
  useEffect(() => {
    setOpen(!!streaming && hasText);
  }, [streaming, hasText]);

  const label = streaming ? "Thinking" : "Thought";
  const count = tokens ? ` · ${tokens} tokens` : "";

  return (
    <div className={`think ${open ? "open" : ""}`}>
      <button
        type="button"
        className="think-head"
        onClick={() => hasText && setOpen((o) => !o)}
        disabled={!hasText}
      >
        <span className="think-glyph">✦</span>
        <span className="think-label">
          {label}
          {streaming ? "…" : ""}
          {count}
        </span>
        {streaming && !hasText && <span className="think-live" />}
        {hasText && <span className="think-caret">{open ? "▾" : "▸"}</span>}
      </button>
      {open && hasText && (
        <div className="think-body">
          {text}
          {streaming && <span className="caret" />}
        </div>
      )}
    </div>
  );
}

function ToolCard({ tool }: { tool: ToolItem }) {
  const [open, setOpen] = useState(false);
  const pending = tool.result === undefined && !tool.denied;
  const state = tool.denied ? "denied" : pending ? "pending" : tool.isError ? "err" : "done";
  const glyph = tool.denied ? "⊘" : pending ? "▰" : tool.isError ? "✕" : "✓";
  return (
    <div className={`tool ${state}`}>
      <button type="button" className="tool-head" onClick={() => setOpen((o) => !o)}>
        <span className="tool-glyph">{glyph}</span>
        <span className="tool-name">{tool.name}</span>
        <span className="tool-sum mono">{summarize(tool.input)}</span>
        {tool.denied && <span className="tool-badge">BLOCKED · ⇧⇥ to allow</span>}
        <span className="tool-caret">{open ? "▾" : "▸"}</span>
      </button>
      {open && (
        <div className="tool-detail">
          {tool.denied && (
            <div className="tool-note">
              Auto-denied by the current permission mode — the tool did not run. Switch mode
              (⇧⇥ or the chip above) to a more permissive one and ask again.
            </div>
          )}
          <pre className="tool-pre mono">{JSON.stringify(tool.input, null, 2)}</pre>
          {tool.result !== undefined && (
            <pre className="tool-pre mono result">{tool.result || "(no output)"}</pre>
          )}
        </div>
      )}
    </div>
  );
}

// summarize gives a one-line hint of a tool call's input (command, path, etc.).
function summarize(input: unknown): string {
  if (input && typeof input === "object") {
    const o = input as Record<string, unknown>;
    const pick = o.command ?? o.file_path ?? o.path ?? o.pattern ?? o.url ?? o.description;
    if (typeof pick === "string") return pick.length > 80 ? pick.slice(0, 80) + "…" : pick;
  }
  return "";
}

function Thinking() {
  return (
    <div className="msg assistant">
      <div className="msg-role">CLAUDE</div>
      <div className="thinking">
        <span />
        <span />
        <span />
      </div>
    </div>
  );
}
