import { useEffect, useRef, useState } from "react";
import { getMemoryGraph, type MemGraph, type MemNode } from "../lib/api";

// MemoryGraph renders the owner's memory notes as an Obsidian-style force graph
// on a canvas: nodes are notes (sized by link count, colored by type), edges are
// [[wikilinks]]. It polls the backend so new memories appear in near real time.
// The physics is a tiny built-in sim (repulsion + link springs + centering) —
// no graph library for a few dozen nodes.

type SimNode = MemNode & { x: number; y: number; vx: number; vy: number; fx?: number; fy?: number };
type SimLink = { source: SimNode; target: SimNode };

const COLORS: Record<string, string> = {
  project: "#43d693",
  user: "#6aa8e2",
  feedback: "#e2b35f",
  reference: "#a78bfa",
  meta: "#7b818c",
  memory: "#5fe0a6",
  tag: "#e2b35f",
  person: "#e06aa8",
  entity: "#9aa0ab",
  ghost: "#5b626e",
};
const colorFor = (t: string) => COLORS[t] ?? COLORS.memory;

const POLL_MS = 3000;

export function MemoryGraph() {
  const wrapRef = useRef<HTMLDivElement>(null);
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const sim = useRef<{ nodes: SimNode[]; links: SimLink[] }>({ nodes: [], links: [] });
  const view = useRef({ scale: 1, ox: 0, oy: 0 });
  const drag = useRef<{ node: SimNode | null; panning: boolean; lx: number; ly: number }>({
    node: null,
    panning: false,
    lx: 0,
    ly: 0,
  });
  const hover = useRef<SimNode | null>(null);
  const pinch = useRef<{ dist: number; cx: number; cy: number } | null>(null);
  const queryRef = useRef("");
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState<MemNode | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [empty, setEmpty] = useState(false);

  // --- data: fetch + poll, preserving positions of nodes that persist ---
  useEffect(() => {
    let live = true;
    const load = () =>
      getMemoryGraph()
        .then((g: MemGraph) => {
          if (!live) return;
          merge(sim.current, g);
          setEmpty(g.nodes.length === 0);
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

  // --- physics + render loop ---
  useEffect(() => {
    const canvas = canvasRef.current!;
    const ctx = canvas.getContext("2d")!;
    let raf = 0;

    const resize = () => {
      const wrap = wrapRef.current!;
      const dpr = window.devicePixelRatio || 1;
      canvas.width = wrap.clientWidth * dpr;
      canvas.height = wrap.clientHeight * dpr;
      canvas.style.width = wrap.clientWidth + "px";
      canvas.style.height = wrap.clientHeight + "px";
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      // center the world on first size
      if (view.current.ox === 0 && view.current.oy === 0) {
        view.current.ox = wrap.clientWidth / 2;
        view.current.oy = wrap.clientHeight / 2;
      }
    };
    resize();
    const ro = new ResizeObserver(resize);
    ro.observe(wrapRef.current!);

    const radius = (n: SimNode) => (n.ghost ? 4 : 6 + Math.min(10, n.degree * 2));

    const tick = () => {
      const { nodes, links } = sim.current;
      // repulsion (all pairs)
      for (let i = 0; i < nodes.length; i++) {
        const a = nodes[i];
        for (let j = i + 1; j < nodes.length; j++) {
          const b = nodes[j];
          let dx = a.x - b.x,
            dy = a.y - b.y;
          let d2 = dx * dx + dy * dy || 0.01;
          const f = 7000 / d2;
          const d = Math.sqrt(d2);
          const fx = (dx / d) * f,
            fy = (dy / d) * f;
          a.vx += fx;
          a.vy += fy;
          b.vx -= fx;
          b.vy -= fy;
        }
      }
      // link springs
      for (const l of links) {
        let dx = l.target.x - l.source.x,
          dy = l.target.y - l.source.y;
        const d = Math.sqrt(dx * dx + dy * dy) || 0.01;
        const f = (d - 110) * 0.015;
        const fx = (dx / d) * f,
          fy = (dy / d) * f;
        l.source.vx += fx;
        l.source.vy += fy;
        l.target.vx -= fx;
        l.target.vy -= fy;
      }
      // centering + integrate
      for (const n of nodes) {
        n.vx += -n.x * 0.004;
        n.vy += -n.y * 0.004;
        n.vx *= 0.86;
        n.vy *= 0.86;
        if (n.fx !== undefined) {
          n.x = n.fx;
          n.y = n.fy!;
        } else {
          n.x += n.vx;
          n.y += n.vy;
        }
      }
      draw();
      raf = requestAnimationFrame(tick);
    };

    const draw = () => {
      const { nodes, links } = sim.current;
      const { scale, ox, oy } = view.current;
      const w = canvas.clientWidth,
        h = canvas.clientHeight;
      ctx.clearRect(0, 0, w, h);
      const sx = (x: number) => x * scale + ox;
      const sy = (y: number) => y * scale + oy;
      const hot = hover.current ?? (selected ? nodes.find((n) => n.id === selected.id) ?? null : null);
      const q = queryRef.current.trim().toLowerCase();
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

      // edges
      for (const l of links) {
        const on = hot && (l.source.id === hot.id || l.target.id === hot.id);
        ctx.strokeStyle = on ? "rgba(95,224,166,0.55)" : "rgba(123,129,140,0.18)";
        ctx.lineWidth = on ? 1.6 : 1;
        ctx.beginPath();
        ctx.moveTo(sx(l.source.x), sy(l.source.y));
        ctx.lineTo(sx(l.target.x), sy(l.target.y));
        ctx.stroke();
      }

      // nodes
      for (const n of nodes) {
        const r = radius(n) * scale;
        const dim = (hot && !adj.has(n.id)) || (q !== "" && !matches(n));
        const c = colorFor(n.type);
        ctx.globalAlpha = dim ? 0.25 : 1;
        if (n.ghost) {
          ctx.beginPath();
          ctx.arc(sx(n.x), sy(n.y), r, 0, Math.PI * 2);
          ctx.strokeStyle = c;
          ctx.lineWidth = 1.5;
          ctx.stroke();
        } else {
          ctx.beginPath();
          ctx.arc(sx(n.x), sy(n.y), r, 0, Math.PI * 2);
          ctx.fillStyle = c;
          ctx.shadowColor = c;
          ctx.shadowBlur = hot && adj.has(n.id) ? 16 : 6;
          ctx.fill();
          ctx.shadowBlur = 0;
        }
        if (selected && selected.id === n.id) {
          ctx.beginPath();
          ctx.arc(sx(n.x), sy(n.y), r + 4, 0, Math.PI * 2);
          ctx.strokeStyle = "#e8eaed";
          ctx.lineWidth = 1.5;
          ctx.stroke();
        }
        // label: big/hovered nodes, search matches, else only when zoomed/hovered
        if (!n.ghost && (scale > 0.8 || (hot && adj.has(n.id)) || (q !== "" && matches(n)))) {
          ctx.globalAlpha = dim ? 0.3 : 0.92;
          ctx.fillStyle = "#b4b8c0";
          ctx.font = "11px ui-sans-serif, system-ui, sans-serif";
          ctx.textAlign = "center";
          ctx.fillText(n.title, sx(n.x), sy(n.y) + r + 12);
        }
        ctx.globalAlpha = 1;
      }
    };

    raf = requestAnimationFrame(tick);
    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
    };
  }, [selected]);

  // --- pointer interaction ---
  const worldAt = (clientX: number, clientY: number) => {
    const rect = canvasRef.current!.getBoundingClientRect();
    const { scale, ox, oy } = view.current;
    return { x: (clientX - rect.left - ox) / scale, y: (clientY - rect.top - oy) / scale };
  };
  const nodeAt = (clientX: number, clientY: number): SimNode | null => {
    const p = worldAt(clientX, clientY);
    let best: SimNode | null = null;
    let bd = Infinity;
    for (const n of sim.current.nodes) {
      const dx = n.x - p.x,
        dy = n.y - p.y;
      const d = Math.hypot(dx, dy);
      const r = (n.ghost ? 4 : 6 + Math.min(10, n.degree * 2)) + 6;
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
      drag.current.node = n;
      n.fx = n.x;
      n.fy = n.y;
    } else {
      drag.current.panning = true;
    }
    drag.current.lx = x;
    drag.current.ly = y;
  };
  const moveAt = (x: number, y: number, hovering: boolean) => {
    if (drag.current.node) {
      const p = worldAt(x, y);
      drag.current.node.fx = p.x;
      drag.current.node.fy = p.y;
    } else if (drag.current.panning) {
      view.current.ox += x - drag.current.lx;
      view.current.oy += y - drag.current.ly;
      drag.current.lx = x;
      drag.current.ly = y;
    } else if (hovering) {
      hover.current = nodeAt(x, y);
      if (canvasRef.current) canvasRef.current.style.cursor = hover.current ? "pointer" : "grab";
    }
  };
  const upAt = (x: number, y: number) => {
    const moved = Math.hypot(x - drag.current.lx, y - drag.current.ly);
    if (drag.current.node) {
      if (moved < 4) setSelected(drag.current.node); // a tap, not a drag
      drag.current.node.fx = undefined;
      drag.current.node.fy = undefined;
    } else if (drag.current.panning && moved < 4) {
      setSelected(null);
    }
    drag.current.node = null;
    drag.current.panning = false;
  };
  // zoomAt scales toward a screen point (mouse cursor or pinch midpoint).
  const zoomAt = (sx: number, sy: number, factor: number) => {
    const rect = canvasRef.current!.getBoundingClientRect();
    const mx = sx - rect.left,
      my = sy - rect.top;
    const v = view.current;
    const ns = Math.max(0.3, Math.min(3, v.scale * factor));
    v.ox = mx - ((mx - v.ox) * ns) / v.scale;
    v.oy = my - ((my - v.oy) * ns) / v.scale;
    v.scale = ns;
  };

  const onDown = (e: React.MouseEvent) => downAt(e.clientX, e.clientY);
  const onMove = (e: React.MouseEvent) => moveAt(e.clientX, e.clientY, true);
  const onUp = (e: React.MouseEvent) => upAt(e.clientX, e.clientY);
  const onWheel = (e: React.WheelEvent) => zoomAt(e.clientX, e.clientY, e.deltaY < 0 ? 1.1 : 1 / 1.1);

  // Touch: one finger pans/drags, two fingers pinch-zoom. touch-action:none on the
  // canvas (CSS) stops the browser hijacking these as scroll/zoom gestures.
  const pinchOf = (t: React.TouchList) => {
    const a = t[0],
      b = t[1];
    return {
      dist: Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY) || 1,
      cx: (a.clientX + b.clientX) / 2,
      cy: (a.clientY + b.clientY) / 2,
    };
  };
  const onTouchStart = (e: React.TouchEvent) => {
    if (e.touches.length === 2) {
      pinch.current = pinchOf(e.touches);
      drag.current.node = null;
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

  return (
    <div className="memg">
      <div className="memg-head">
        <h2 className="card-title">Memory graph</h2>
        <input
          className="input memg-search"
          type="search"
          placeholder="Search notes…"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            queryRef.current = e.target.value;
          }}
        />
        <div className="memg-legend">
          {Object.entries({ memory: "memory", tag: "tag" }).map(
            ([t, label]) => (
              <span className="memg-leg" key={t}>
                <i style={{ background: colorFor(t) }} />
                {label}
              </span>
            ),
          )}
        </div>
      </div>

      <div className="memg-stage" ref={wrapRef}>
        <canvas
          ref={canvasRef}
          className="memg-canvas"
          onMouseDown={onDown}
          onMouseMove={onMove}
          onMouseUp={onUp}
          onMouseLeave={onUp}
          onWheel={onWheel}
          onTouchStart={onTouchStart}
          onTouchMove={onTouchMove}
          onTouchEnd={onTouchEnd}
        />
        {empty && <div className="memg-empty">No memory notes yet — they’ll appear here as they’re saved.</div>}
        {err && <div className="memg-err">{err}</div>}

        {selected && (
          <aside className="memg-panel">
            <button type="button" className="memg-x" onClick={() => setSelected(null)} title="Close">
              ×
            </button>
            <div className="memg-panel-type" style={{ color: colorFor(selected.type) }}>
              {selected.ghost ? "unresolved link" : selected.type}
            </div>
            <h3 className="memg-panel-title">{selected.title}</h3>
            {selected.observations && selected.observations.length > 0 ? (
              <ul className="memg-panel-obs">
                {selected.observations.map((o, i) => (
                  <li key={i}>{o}</li>
                ))}
              </ul>
            ) : (
              selected.description && <p className="memg-panel-desc">{selected.description}</p>
            )}
            {!selected.ghost && (
              <div className="memg-panel-meta">
                {selected.source === "tag" ? "tag" : "memory"}
                {selected.created ? ` · ${selected.created}` : ""} · {selected.degree} link
                {selected.degree === 1 ? "" : "s"}
              </div>
            )}
          </aside>
        )}
      </div>
    </div>
  );
}

// merge folds fresh graph data into the running sim, keeping the positions of
// nodes that still exist so the layout doesn't jump on every poll.
function merge(state: { nodes: SimNode[]; links: SimLink[] }, g: MemGraph) {
  const prev = new Map(state.nodes.map((n) => [n.id, n]));
  const nodes: SimNode[] = g.nodes.map((n) => {
    const p = prev.get(n.id);
    return p
      ? { ...p, ...n }
      : { ...n, x: (Math.random() - 0.5) * 200, y: (Math.random() - 0.5) * 200, vx: 0, vy: 0 };
  });
  const byId = new Map(nodes.map((n) => [n.id, n]));
  const links: SimLink[] = [];
  for (const l of g.links) {
    const s = byId.get(l.source),
      t = byId.get(l.target);
    if (s && t) links.push({ source: s, target: t });
  }
  state.nodes = nodes;
  state.links = links;
}
