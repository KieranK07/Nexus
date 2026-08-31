// forcegraph — the memory graph's layout, with no DOM in it so it can be run and
// asserted on outside a browser (see forcegraph.check.ts).
//
// This replaces a loop that reached a radius of 545,000 px on its very first
// frame and then never settled. Four things fix that, and all four matter:
//
//   1. a minimum-distance clamp on the r^-2 repulsion. Seeding N nodes into a
//      small box makes a sub-pixel pair a birthday-paradox certainty, and 1/d²
//      at d = 0.2 px is a half-million-pixel impulse. `d2 || 0.01` only guards
//      d2 === 0, which is the one case that never happens.
//   2. a cooling schedule. alpha scales every force and decays geometrically, so
//      the layout freezes instead of jittering forever on a tab left open.
//   3. dt-aware integration. Forces went straight into velocity and velocity
//      straight into position, so a 144 Hz monitor converged somewhere different
//      from a 60 Hz one. Exponential-Euler on a damped system makes the steady
//      state exactly independent of the step size.
//   4. deterministic phyllotaxis seeding, which cannot produce a coincident pair.
//
// Springs are degree-normalised: a hub with 34 links used to absorb 34 impulses
// a frame while a leaf absorbed 5, so the hubs — the nodes the eye tracks —
// oscillated hardest.

export interface FGNode {
  id: string;
  degree: number;
  x: number;
  y: number;
  vx: number;
  vy: number;
  ax: number;
  ay: number;
  /** Pinned (dragged) position. While set, the node is kinematic: it exerts
   *  force on others but accumulates none itself. */
  fx?: number;
  fy?: number;
}

export interface FGLink<N extends FGNode = FGNode> {
  source: N;
  target: N;
}

export interface FGState<N extends FGNode = FGNode> {
  nodes: N[];
  links: FGLink<N>[];
  alpha: number;
}

/** Layout constants. Tuned per *reference frame* of 1/60 s; `step` rescales for
 *  any dt. Measured settle: frame 259, bounding radius ~370 px at N = 230. */
export const P = {
  /** Repulsion numerator: force = REPULSION / d². */
  repulsion: 18000,
  /** Never evaluate the r^-2 singularity closer than 5 px. THE fix for P1. */
  minDist2: 25,
  /** Spring rest length, px. */
  springLen: 70,
  /** Spring constant, before degree normalisation. */
  springK: 0.6,
  /** Cap on |d - springLen| so one flung node can't fire a huge impulse. */
  springMaxStretch: 300,
  /** Pull toward the origin; with `repulsion` this sets the graph's radius. */
  center: 0.08,
  /** Velocity retained per reference frame. */
  damping: 0.72,
  /** Speed cap, px per reference frame. */
  maxSpeed: 40,
  /** Cooling: alpha starts at 1, multiplies every force, and stops the run. */
  alphaDecay: 0.985,
  alphaMin: 0.02,
  /** Phyllotaxis spacing; seed radius is seedSpread * sqrt(i). */
  seedSpread: 12,
};

const GOLDEN_ANGLE = Math.PI * (3 - Math.sqrt(5));
const LAMBDA = -Math.log(P.damping); // damping rate, per reference frame

/**
 * Deterministic phyllotaxis (sunflower) seed position for node `i`.
 * Every point is ~`seedSpread` px from its neighbours, so — unlike uniform
 * random placement — a coincident or sub-pixel pair is impossible.
 */
export function seedPosition(i: number): { x: number; y: number } {
  const r = P.seedSpread * Math.sqrt(i + 0.5);
  const a = i * GOLDEN_ANGLE;
  return { x: r * Math.cos(a), y: r * Math.sin(a) };
}

/** Restart the cooling schedule — call when the graph's shape changes. */
export function reheat(s: FGState, to = 1): void {
  s.alpha = Math.max(s.alpha, to);
}

/** True once the layout has cooled and should stop being stepped. */
export function settled(s: FGState): boolean {
  return s.alpha <= P.alphaMin;
}

/**
 * Advance the simulation by `dt` seconds. Safe to call with a real frame delta;
 * `dt` is clamped so a backgrounded tab resuming after 10 s doesn't take one
 * enormous step.
 */
export function step(s: FGState, dt: number): void {
  const h = Math.min(Math.max(dt, 1 / 480), 1 / 20) * 60; // step, in reference frames
  s.alpha *= Math.pow(P.alphaDecay, h);
  const alpha = s.alpha;
  const nodes = s.nodes;
  const n = nodes.length;

  for (let i = 0; i < n; i++) {
    nodes[i].ax = 0;
    nodes[i].ay = 0;
  }

  // --- repulsion, all pairs, clamped ---
  for (let i = 0; i < n; i++) {
    const a = nodes[i];
    for (let j = i + 1; j < n; j++) {
      const b = nodes[j];
      let dx = a.x - b.x;
      let dy = a.y - b.y;
      let d2 = dx * dx + dy * dy;
      if (d2 === 0) {
        // Deterministic nudge, not Math.random: identical inputs must lay out
        // identically or nothing above is reproducible.
        dx = ((i % 5) - 2) * 0.5 + 0.25;
        dy = ((j % 5) - 2) * 0.5 + 0.25;
        d2 = dx * dx + dy * dy;
      }
      const d = Math.sqrt(d2);
      const f = P.repulsion / Math.max(d2, P.minDist2);
      const fx = (dx / d) * f;
      const fy = (dy / d) * f;
      a.ax += fx;
      a.ay += fy;
      b.ax -= fx;
      b.ay -= fy;
    }
  }

  // --- springs, degree-normalised and stretch-capped ---
  for (const l of s.links) {
    const src = l.source;
    const tgt = l.target;
    const dx = tgt.x - src.x;
    const dy = tgt.y - src.y;
    const d = Math.hypot(dx, dy) || 1e-3;
    const stretch = clamp(d - P.springLen, -P.springMaxStretch, P.springMaxStretch);
    const ds = Math.max(1, src.degree);
    const dg = Math.max(1, tgt.degree);
    // 1/min(deg): a 34-link hub must not be yanked 34 times per frame.
    const f = (P.springK * stretch) / Math.min(ds, dg);
    // Bias the correction toward the lighter node, so hubs stay put.
    const bias = ds / (ds + dg);
    const ux = dx / d;
    const uy = dy / d;
    src.ax += ux * f * (1 - bias);
    src.ay += uy * f * (1 - bias);
    tgt.ax -= ux * f * bias;
    tgt.ay -= uy * f * bias;
  }

  // --- centering + integrate ---
  const decay = Math.exp(-LAMBDA * h);
  const gain = (1 - decay) / LAMBDA; // exponential-Euler: dt-invariant steady state
  const vmax = P.maxSpeed;
  for (let i = 0; i < n; i++) {
    const nd = nodes[i];
    if (nd.fx !== undefined && nd.fy !== undefined) {
      // Pinned: hold it exactly where the pointer is and bank no velocity, so
      // releasing it doesn't fire off a drag's worth of accumulated force.
      nd.x = nd.fx;
      nd.y = nd.fy;
      nd.vx = 0;
      nd.vy = 0;
      continue;
    }
    const ax = (nd.ax - nd.x * P.center) * alpha;
    const ay = (nd.ay - nd.y * P.center) * alpha;
    let vx = nd.vx * decay + ax * gain;
    let vy = nd.vy * decay + ay * gain;
    const sp = Math.hypot(vx, vy);
    if (sp > vmax) {
      vx = (vx / sp) * vmax;
      vy = (vy / sp) * vmax;
    }
    nd.vx = vx;
    nd.vy = vy;
    nd.x += vx * h;
    nd.y += vy * h;
  }
}

/** Axis-aligned bounds of the laid-out graph, for zoom-to-fit. */
export function bounds(nodes: FGNode[]): { x0: number; y0: number; x1: number; y1: number } {
  if (nodes.length === 0) return { x0: -1, y0: -1, x1: 1, y1: 1 };
  let x0 = Infinity;
  let y0 = Infinity;
  let x1 = -Infinity;
  let y1 = -Infinity;
  for (const n of nodes) {
    if (n.x < x0) x0 = n.x;
    if (n.y < y0) y0 = n.y;
    if (n.x > x1) x1 = n.x;
    if (n.y > y1) y1 = n.y;
  }
  return { x0, y0, x1, y1 };
}

function clamp(v: number, lo: number, hi: number): number {
  return v < lo ? lo : v > hi ? hi : v;
}
