import { useEffect, useRef, useState } from "react";
import { getMemoryGraph, type MemGraph, type MemLink, type MemNode } from "../lib/api";
import { bounds, reheat, seedPosition, settled, step, type FGLink, type FGNode } from "../lib/forcegraph";

// MemoryGraph draws the mem vault as a force graph on a canvas.
//
// Nodes: memories (hollow squares) and the tag hubs they share (bracketed mono
// labels). Edges come from three real sources, not from guesswork — shared tags,
// `supersedes:` frontmatter, and [[slug|#N]] wikilinks — and are drawn
// differently so you can tell a structural tag link from an authored one.
//
// Importance is what `mem` itself ranks on: pinned memories are filled, memories
// something has superseded fade back, recency drives stroke brightness, and
// degree drives size. The layout lives in ../lib/forcegraph (headless, so it can
// be asserted on — see forcegraph.check.ts).

type SimNode = MemNode &
  FGNode & {
    /** world-space half-extent, precomputed once per merge (never per frame). */
    size: number;
    /** 0..3 recency step. */
    fresh: number;
    label: string;
  };
type SimLink = FGLink<SimNode> & { kind: MemLink["kind"] };

const POLL_MS = 15000; // the vault changes a couple of times a day, not a couple of times a minute
const LABEL_DEGREE = 6; // memories at or above this always carry a label

type Palette = ReturnType<typeof readPalette>;

// Colours come from tokens.css at draw time, so the graph tracks the theme
// instead of pinning a hex the design system has moved on from.
function readPalette(el: HTMLElement) {
  const cs = getComputedStyle(el);
  const v = (name: string, fallback: string) => cs.getPropertyValue(name).trim() || fallback;
  return {
    bg: v("--bg-elev", "#0d0e11"),
    edge: v("--border", "#21242c"),
    edgeStrong: v("--border-strong", "#2c313b"),
    accent: v("--accent", "#3fb950"),
    accentDim: v("--accent-dim", "#2f9e6e"),
    fg: v("--fg", "#e8eaed"),
    fgSoft: v("--fg-soft", "#b4b8c0"),
    muted: v("--muted", "#7b818c"),
    faint: v("--faint", "#4c515c"),
    mono: v("--mono", "ui-monospace, monospace"),
  };
}

export function MemoryGraph() {
  const wrapRef = useRef<HTMLDivElement>(null);
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const sim = useRef<{ nodes: SimNode[]; links: SimLink[]; alpha: number }>({ nodes: [], links: [], alpha: 1 });
  const byId = useRef(new Map<string, SimNode>());
  const view = useRef({ scale: 1, ox: 0, oy: 0 });
  // Drag state is keyed by id, not by object reference: a poll rebuilds node
  // data, and a reference held across that would leave the node pinned forever.
  const drag = useRef({ id: "", panning: false, sx: 0, sy: 0, lx: 0, ly: 0 });
  const hover = useRef<SimNode | null>(null);
  const pinch = useRef<{ dist: number; cx: number; cy: number } | null>(null);
  const queryRef = useRef("");
  const selRef = useRef<MemNode | null>(null); // mirrors `selected` so the sim effect never restarts
  const fitWanted = useRef(true);
  const fitRef = useRef<() => void>(() => {});
  /** Something visual changed while the layout is frozen — redraw one frame.
   *  Without this the tab would repaint 60×/s forever on a settled graph. */
  const dirty = useRef(true);
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState<MemNode | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [stats, setStats] = useState({ nodes: 0, links: 0 });

  const select = (n: MemNode | null) => {
    selRef.current = n;
    dirty.current = true;
    setSelected(n);
  };

  // --- data: fetch + poll, preserving positions of nodes that persist ---
  useEffect(() => {
    let live = true;
    const load = () =>
      getMemoryGraph()
        .then((g: MemGraph) => {
          if (!live) return;
          if (merge(sim.current, byId.current, g)) fitWanted.current = true;
          setStats({ nodes: g.nodes.length, links: g.links.length });
          setErr(null);
        })
        .catch((e) => live && setErr(String(e.message)));
    load();
    const id = setInterval(load, POLL_MS);
    return () => {
      live = false;
      clearInterval(id);
    };
  }, []);

  // --- physics + render loop. Deps are [] on purpose: everything mutable is in
  // a ref, so clicking a node no longer tears the simulation down and restarts it.
  useEffect(() => {
    const canvas = canvasRef.current!;
    const ctx = canvas.getContext("2d")!;
    let raf = 0;
    let last = 0;
    let pal = readPalette(canvas);

    const resize = () => {
      const wrap = wrapRef.current!;
      const dpr = window.devicePixelRatio || 1;
      canvas.width = wrap.clientWidth * dpr;
      canvas.height = wrap.clientHeight * dpr;
      canvas.style.width = wrap.clientWidth + "px";
      canvas.style.height = wrap.clientHeight + "px";
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      pal = readPalette(canvas);
      fitWanted.current = true;
      dirty.current = true;
    };
    resize();
    const ro = new ResizeObserver(resize);
    ro.observe(wrapRef.current!);

    // fit frames the whole graph in the viewport. The old code left scale at 1
    // with the layout settling several viewports wide, so the tab opened blank.
    const fit = () => {
      const { nodes } = sim.current;
      const w = canvas.clientWidth;
      const h = canvas.clientHeight;
      if (nodes.length === 0 || w === 0 || h === 0) return;
      const b = bounds(nodes);
      const pad = 48;
      const s = Math.min((w - pad * 2) / Math.max(1, b.x1 - b.x0), (h - pad * 2) / Math.max(1, b.y1 - b.y0));
      view.current.scale = Math.max(0.2, Math.min(2.5, s));
      view.current.ox = w / 2 - ((b.x0 + b.x1) / 2) * view.current.scale;
      view.current.oy = h / 2 - ((b.y0 + b.y1) / 2) * view.current.scale;
      dirty.current = true;
    };
    fitRef.current = fit;

    const tick = (t: number) => {
      const dt = last ? (t - last) / 1000 : 1 / 60;
      last = t;
      const s = sim.current;
      const running = !settled(s) || !!drag.current.id;
      if (running) step(s, dt);
      else if (fitWanted.current) {
        fitWanted.current = false;
        fit();
        dirty.current = true;
      }
      if (running || dirty.current) {
        dirty.current = false;
        draw(ctx, canvas, s, view.current, pal, {
          hover: hover.current,
          selected: selRef.current,
          query: queryRef.current,
        });
      }
      raf = requestAnimationFrame(tick);
    };

    raf = requestAnimationFrame(tick);
    const onKey = (e: KeyboardEvent) => {
      if (e.target instanceof HTMLInputElement) return;
      if (e.key === "f") fit();
      if (e.key === "Escape") select(null);
    };
    window.addEventListener("keydown", onKey);
    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
      window.removeEventListener("keydown", onKey);
    };
  }, []);

  // --- pointer interaction ---
  const worldAt = (clientX: number, clientY: number) => {
    const rect = canvasRef.current!.getBoundingClientRect();
    const { scale, ox, oy } = view.current;
    return { x: (clientX - rect.left - ox) / scale, y: (clientY - rect.top - oy) / scale };
  };
  const nodeAt = (clientX: number, clientY: number): SimNode | null => {
    const p = worldAt(clientX, clientY);
    const slop = 6 / view.current.scale; // screen-space slop, so grabbing works at any zoom
    let best: SimNode | null = null;
    let bd = Infinity;
    for (const n of sim.current.nodes) {
      const d = Math.hypot(n.x - p.x, n.y - p.y);
      const r = n.size + slop;
      if (d < r && d < bd) {
        bd = d;
        best = n;
      }
    }
    return best;
  };

  const downAt = (x: number, y: number) => {
    const n = nodeAt(x, y);
    if (n) {
      drag.current.id = n.id;
      n.fx = n.x;
      n.fy = n.y;
      n.vx = 0; // don't carry momentum into the pin
      n.vy = 0;
    } else {
      drag.current.panning = true;
    }
    // sx/sy is the gesture origin (used to tell a tap from a drag); lx/ly is the
    // incremental pan cursor. Sharing one pair made every pan register as a tap.
    drag.current.sx = x;
    drag.current.sy = y;
    drag.current.lx = x;
    drag.current.ly = y;
  };
  const moveAt = (x: number, y: number, hovering: boolean) => {
    const held = drag.current.id ? byId.current.get(drag.current.id) : null;
    if (held) {
      const p = worldAt(x, y);
      held.fx = p.x;
      held.fy = p.y;
      reheat(sim.current, 0.3);
    } else if (drag.current.panning) {
      view.current.ox += x - drag.current.lx;
      view.current.oy += y - drag.current.ly;
      drag.current.lx = x;
      drag.current.ly = y;
      dirty.current = true;
    } else if (hovering) {
      const was = hover.current;
      hover.current = nodeAt(x, y);
      if (was !== hover.current) dirty.current = true;
      if (canvasRef.current) canvasRef.current.style.cursor = hover.current ? "pointer" : "grab";
    }
  };
  const upAt = (x: number, y: number) => {
    const moved = Math.hypot(x - drag.current.sx, y - drag.current.sy);
    const held = drag.current.id ? byId.current.get(drag.current.id) : null;
    if (held) {
      if (moved < 4) select(held);
      held.fx = undefined;
      held.fy = undefined;
    } else if (drag.current.panning && moved < 4) {
      select(null);
    }
    drag.current.id = "";
    drag.current.panning = false;
  };
  // zoomAt scales toward a screen point (mouse cursor or pinch midpoint).
  const zoomAt = (sx: number, sy: number, factor: number) => {
    const rect = canvasRef.current!.getBoundingClientRect();
    const mx = sx - rect.left;
    const my = sy - rect.top;
    const v = view.current;
    const ns = Math.max(0.2, Math.min(4, v.scale * factor));
    v.ox = mx - ((mx - v.ox) * ns) / v.scale;
    v.oy = my - ((my - v.oy) * ns) / v.scale;
    v.scale = ns;
    dirty.current = true;
  };

  const onDown = (e: React.MouseEvent) => downAt(e.clientX, e.clientY);
  const onMove = (e: React.MouseEvent) => moveAt(e.clientX, e.clientY, true);
  const onUp = (e: React.MouseEvent) => upAt(e.clientX, e.clientY);
  // Leaving the canvas cancels the gesture. It must not run upAt: that used to
  // classify the exit as a tap and silently clear the selection.
  const onLeave = () => {
    hover.current = null;
    dirty.current = true;
    const held = drag.current.id ? byId.current.get(drag.current.id) : null;
    if (held) {
      held.fx = undefined;
      held.fy = undefined;
    }
    drag.current.id = "";
    drag.current.panning = false;
  };
  const onWheel = (e: React.WheelEvent) => zoomAt(e.clientX, e.clientY, e.deltaY < 0 ? 1.1 : 1 / 1.1);

  // Touch: one finger pans/drags, two fingers pinch-zoom. touch-action:none on the
  // canvas (CSS) stops the browser hijacking these as scroll/zoom gestures.
  const pinchOf = (t: React.TouchList) => {
    const a = t[0];
    const b = t[1];
    return {
      dist: Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY) || 1,
      cx: (a.clientX + b.clientX) / 2,
      cy: (a.clientY + b.clientY) / 2,
    };
  };
  const onTouchStart = (e: React.TouchEvent) => {
    if (e.touches.length === 2) {
      pinch.current = pinchOf(e.touches);
      const held = drag.current.id ? byId.current.get(drag.current.id) : null;
      if (held) {
        held.fx = undefined;
        held.fy = undefined;
      }
      drag.current.id = "";
      drag.current.panning = false;
    } else if (e.touches.length === 1) {
      downAt(e.touches[0].clientX, e.touches[0].clientY);
    }
  };
  const onTouchMove = (e: React.TouchEvent) => {
    if (e.touches.length === 2 && pinch.current) {
      const p = pinchOf(e.touches);
      zoomAt(p.cx, p.cy, p.dist / pinch.current.dist);
      pinch.current = p;
    } else if (e.touches.length === 1) {
      moveAt(e.touches[0].clientX, e.touches[0].clientY, false);
    }
  };
  const onTouchEnd = (e: React.TouchEvent) => {
    if (e.touches.length < 2) pinch.current = null;
    if (e.touches.length === 0) {
      const t = e.changedTouches[0];
      upAt(t.clientX, t.clientY);
    }
  };

  const sel = selected;
  return (
    <div className="memg">
      <div className="memg-head">
        <h2 className="memg-title">MEMORY</h2>
        <span className="memg-count">
          {stats.nodes} nodes / {stats.links} edges
        </span>
        <div className="memg-key">
          <span className="memg-k memg-k-tag">tag</span>
          <span className="memg-k memg-k-ref">ref</span>
          <span className="memg-k memg-k-sup">supersedes</span>
        </div>
        <input
          className="input memg-search"
          type="search"
          placeholder="/ filter"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            queryRef.current = e.target.value;
            dirty.current = true;
          }}
        />
        <button type="button" className="memg-fit" onClick={() => fitRef.current()} title="fit to view (f)">
          [fit]
        </button>
      </div>

      <div className="memg-stage" ref={wrapRef}>
        <canvas
          ref={canvasRef}
          className="memg-canvas"
          onMouseDown={onDown}
          onMouseMove={onMove}
          onMouseUp={onUp}
          onMouseLeave={onLeave}
          onWheel={onWheel}
          onTouchStart={onTouchStart}
          onTouchMove={onTouchMove}
          onTouchEnd={onTouchEnd}
        />
        {stats.nodes === 0 && !err && <div className="memg-empty">no memories in vault</div>}
        {err && <div className="memg-err">{err}</div>}

        {sel && (
          <aside className="memg-panel">
            <button type="button" className="memg-x" onClick={() => select(null)} title="close (esc)">
              [x]
            </button>
            <div className="memg-panel-type">
              {sel.type === "tag" ? "tag hub" : sel.pinned ? "memory · pinned" : "memory"}
            </div>
            <h3 className="memg-panel-title">{sel.title}</h3>
            {sel.description && <p className="memg-panel-desc">{sel.description}</p>}
            {sel.tags && sel.tags.length > 0 && (
              <div className="memg-panel-tags">
                {sel.tags.map((t) => (
                  <span key={t}>#{t}</span>
                ))}
              </div>
            )}
            {sel.superseded && (
              <div className="memg-panel-sup">superseded by {sel.supersededBy?.map((i) => "#" + i).join(", ")}</div>
            )}
            <div className="memg-panel-meta">
              {sel.created ? sel.created + " · " : ""}
              {sel.degree} link{sel.degree === 1 ? "" : "s"}
              {sel.chars ? ` · ${sel.chars} chars` : ""}
            </div>
          </aside>
        )}
      </div>
    </div>
  );
}

// --- rendering -------------------------------------------------------------

function draw(
  ctx: CanvasRenderingContext2D,
  canvas: HTMLCanvasElement,
  s: { nodes: SimNode[]; links: SimLink[] },
  view: { scale: number; ox: number; oy: number },
  pal: Palette,
  ui: { hover: SimNode | null; selected: MemNode | null; query: string },
) {
  const { nodes, links } = s;
  const { scale, ox, oy } = view;
  const w = canvas.clientWidth;
  const h = canvas.clientHeight;
  ctx.clearRect(0, 0, w, h);

  const sx = (x: number) => x * scale + ox;
  const sy = (y: number) => y * scale + oy;
  const hot = ui.hover ?? (ui.selected ? nodes.find((n) => n.id === ui.selected!.id) ?? null : null);
  const q = ui.query.trim().toLowerCase();
  const matches = (n: SimNode) =>
    !q || n.title.toLowerCase().includes(q) || (n.description ?? "").toLowerCase().includes(q);

  const adj = new Set<string>();
  if (hot) {
    adj.add(hot.id);
    for (const l of links) {
      if (l.source.id === hot.id) adj.add(l.target.id);
      if (l.target.id === hot.id) adj.add(l.source.id);
    }
  }
  const dimmed = (n: SimNode) => (hot && !adj.has(n.id)) || (q !== "" && !matches(n));

  // --- edges: hairlines, one style per source of truth ---
  ctx.lineWidth = 1;
  for (const l of links) {
    const lit = !!hot && adj.has(l.source.id) && adj.has(l.target.id);
    const faded = (hot && !lit) || (q !== "" && !matches(l.source) && !matches(l.target));
    ctx.globalAlpha = faded ? 0.12 : lit ? 1 : 0.55;
    ctx.strokeStyle = lit ? pal.accent : l.kind === "tag" ? pal.edge : pal.edgeStrong;
    ctx.setLineDash(l.kind === "supersedes" ? [4, 3] : []);
    const x0 = sx(l.source.x);
    const y0 = sy(l.source.y);
    const x1 = sx(l.target.x);
    const y1 = sy(l.target.y);
    ctx.beginPath();
    ctx.moveTo(x0, y0);
    ctx.lineTo(x1, y1);
    ctx.stroke();
    if (l.kind === "supersedes") arrow(ctx, x0, y0, x1, y1, l.target.size * scale + 3);
  }
  ctx.setLineDash([]);
  ctx.globalAlpha = 1;

  // --- nodes ---
  const showAllLabels = scale > 1.1;
  ctx.textAlign = "center";
  ctx.textBaseline = "middle";
  for (const n of nodes) {
    const dim = dimmed(n);
    ctx.globalAlpha = dim ? 0.18 : n.superseded ? 0.5 : 1;
    const x = sx(n.x);
    const y = sy(n.y);
    const isHot = hot?.id === n.id;

    if (n.type === "tag") {
      // A tag hub is a name, so draw the name — a dot would say nothing.
      ctx.font = `${Math.max(9, Math.min(15, 11 * scale))}px ${pal.mono}`;
      ctx.fillStyle = isHot ? pal.accent : adj.has(n.id) ? pal.fg : pal.fgSoft;
      ctx.fillText(n.label, x, y);
    } else {
      const r = Math.max(2, n.size * scale);
      // Recency drives stroke brightness; pinned memories are filled solid.
      const stroke = isHot ? pal.accent : [pal.faint, pal.muted, pal.fgSoft, pal.fg][n.fresh];
      ctx.lineWidth = 1;
      if (n.pinned) {
        ctx.fillStyle = isHot ? pal.accent : pal.accentDim;
        ctx.fillRect(x - r, y - r, r * 2, r * 2);
      } else {
        ctx.strokeStyle = stroke;
        ctx.strokeRect(Math.round(x - r) + 0.5, Math.round(y - r) + 0.5, r * 2, r * 2);
      }
      if (isHot) {
        ctx.strokeStyle = pal.accent;
        ctx.strokeRect(Math.round(x - r) - 2.5, Math.round(y - r) - 2.5, r * 2 + 6, r * 2 + 6);
      }
      if (isHot || showAllLabels || n.degree >= LABEL_DEGREE) {
        ctx.font = `${Math.max(8, Math.min(13, 10 * scale))}px ${pal.mono}`;
        ctx.fillStyle = isHot ? pal.fg : pal.muted;
        ctx.fillText(n.label, x, y + r + 8);
      }
    }
  }
  ctx.globalAlpha = 1;
}

// arrow marks the head of a directed (supersedes) edge, back off the target node.
function arrow(ctx: CanvasRenderingContext2D, x0: number, y0: number, x1: number, y1: number, back: number) {
  const a = Math.atan2(y1 - y0, x1 - x0);
  const tx = x1 - Math.cos(a) * back;
  const ty = y1 - Math.sin(a) * back;
  ctx.beginPath();
  ctx.moveTo(tx, ty);
  ctx.lineTo(tx - Math.cos(a - 0.4) * 6, ty - Math.sin(a - 0.4) * 6);
  ctx.moveTo(tx, ty);
  ctx.lineTo(tx - Math.cos(a + 0.4) * 6, ty - Math.sin(a + 0.4) * 6);
  ctx.stroke();
}

// --- merge -----------------------------------------------------------------

// merge folds fresh graph data into the running sim. Existing nodes are updated
// in place so link and drag references stay valid across a poll. Returns true if
// the graph's shape changed (which reheats the layout and asks for a refit).
function merge(
  state: { nodes: SimNode[]; links: SimLink[]; alpha: number },
  index: Map<string, SimNode>,
  g: MemGraph,
): boolean {
  // Degree drives size on a sqrt scale clipped at the 90th percentile: degree is
  // power-law, and dividing by the max (34) collapsed every node into a 1px band.
  const degrees = g.nodes.map((n) => n.degree).sort((a, b) => a - b);
  const p90 = Math.max(1, degrees[Math.floor(degrees.length * 0.9)] ?? 1);
  const dates = g.nodes.map((n) => n.created ?? "").filter(Boolean).sort();
  const oldest = dates[0] ?? "";
  const newest = dates[dates.length - 1] ?? "";

  let changed = state.nodes.length !== g.nodes.length || state.links.length !== g.links.length;
  const next: SimNode[] = [];
  const seen = new Set<string>();
  g.nodes.forEach((n, i) => {
    seen.add(n.id);
    let sn = index.get(n.id);
    if (!sn) {
      changed = true;
      const p = seedPosition(i); // deterministic, and provably never coincident
      sn = { ...n, x: p.x, y: p.y, vx: 0, vy: 0, ax: 0, ay: 0, size: 0, fresh: 0, label: "" } as SimNode;
      index.set(n.id, sn);
    } else {
      Object.assign(sn, n); // keeps x/y/v/a/f — those aren't MemNode fields
    }
    sn.size = n.type === "tag" ? Math.max(6, n.title.length * 2.6) : 3 + 6 * Math.min(1, Math.sqrt(n.degree / p90));
    sn.fresh = rank(n.created, oldest, newest);
    sn.label = n.type === "tag" ? `[${n.title.replace(/^#/, "")}]` : n.title;
    next.push(sn);
  });
  for (const id of index.keys()) if (!seen.has(id)) index.delete(id);

  const links: SimLink[] = [];
  for (const l of g.links) {
    const src = index.get(l.source);
    const tgt = index.get(l.target);
    if (src && tgt) links.push({ source: src, target: tgt, kind: l.kind });
  }
  state.nodes = next;
  state.links = links;
  if (changed) reheat(state, 1);
  return changed;
}

// rank buckets a created date into one of four recency steps.
function rank(created: string | undefined, oldest: string, newest: string): number {
  if (!created || !oldest || oldest === newest) return 3;
  const t = (Date.parse(created) - Date.parse(oldest)) / (Date.parse(newest) - Date.parse(oldest));
  if (!Number.isFinite(t)) return 3;
  return Math.max(0, Math.min(3, Math.floor(t * 4)));
}
