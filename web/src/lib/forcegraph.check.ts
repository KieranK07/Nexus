// Runnable physics check for the memory-graph layout. No test framework: this is
// a plain module that throws on failure, and Node runs TypeScript directly.
//
//     node web/src/lib/forcegraph.check.ts
//
// Nothing imports it, so it never reaches the bundle — but `tsc -b` (which
// includes all of src/) typechecks it on every `npm run build`.
//
// The six assertions are the ones the shipped simulation failed. Assertion 3 is
// the important one: it checks the bounding radius at EVERY step including step
// 0, which is exactly where the old loop blew up (545,117 px, deterministically,
// on every page load).

import { P, bounds, seedPosition, settled, step, type FGLink, type FGNode, type FGState } from "./forcegraph.ts";

// --- a synthetic graph shaped like the real one: 134 memories + 96 tag hubs,
// hub-and-spoke with a power-law tag distribution, plus a few explicit links. ---
function buildFixture(): FGState {
  const MEMORIES = 134;
  const HUBS = 96;
  const nodes: FGNode[] = [];
  for (let i = 0; i < MEMORIES + HUBS; i++) {
    const p = seedPosition(i);
    nodes.push({ id: (i < MEMORIES ? "m" : "tag:") + i, degree: 0, x: p.x, y: p.y, vx: 0, vy: 0, ax: 0, ay: 0 });
  }
  const links: FGLink[] = [];
  const connect = (a: number, b: number) => {
    if (a === b) return;
    links.push({ source: nodes[a], target: nodes[b] });
    nodes[a].degree++;
    nodes[b].degree++;
  };
  // Each memory gets ~3 tags, hub choice skewed so hub 0 ends up with ~34 links.
  let seed = 12345;
  const rnd = () => ((seed = (seed * 1103515245 + 12345) & 0x7fffffff) / 0x7fffffff);
  for (let m = 0; m < MEMORIES; m++) {
    for (let k = 0; k < 3; k++) {
      const hub = MEMORIES + Math.floor(Math.pow(rnd(), 2.4) * HUBS);
      connect(m, hub);
    }
  }
  // 17 explicit memory→memory edges (supersedes + refs), like the real vault.
  for (let i = 0; i < 17; i++) connect(i * 3, i * 3 + 5);
  return { nodes, links, alpha: 1 };
}

function run(dt: number) {
  const s = buildFixture();
  let steps = 0;
  let worstR = 0;
  let finite = true;
  while (!settled(s)) {
    step(s, dt);
    steps++;
    for (const n of s.nodes) {
      if (!Number.isFinite(n.x) || !Number.isFinite(n.y) || !Number.isFinite(n.vx) || !Number.isFinite(n.vy)) {
        finite = false;
      }
      const r = Math.hypot(n.x, n.y);
      if (r > worstR) worstR = r;
    }
    if (steps > 5000) break; // don't hang the check if cooling ever regresses
  }
  let maxV = 0;
  let restR = 0;
  for (const n of s.nodes) {
    maxV = Math.max(maxV, Math.hypot(n.vx, n.vy));
    restR = Math.max(restR, Math.hypot(n.x, n.y));
  }
  let minSep = Infinity;
  for (let i = 0; i < s.nodes.length; i++) {
    for (let j = i + 1; j < s.nodes.length; j++) {
      minSep = Math.min(minSep, Math.hypot(s.nodes[i].x - s.nodes[j].x, s.nodes[i].y - s.nodes[j].y));
    }
  }
  const b = bounds(s.nodes);
  return { steps, worstR, finite, maxV, minSep, restR, extent: Math.max(b.x1 - b.x0, b.y1 - b.y0) };
}

const failures: string[] = [];
function check(name: string, ok: boolean, detail: string) {
  (ok ? console.log : (m: string) => (failures.push(m), console.log(m)))(
    `${ok ? "PASS" : "FAIL"}  ${name} — ${detail}`,
  );
}

const a = run(1 / 60);
const b = run(1 / 120);

// 1. Terminates. The old loop was infinite by construction: no alpha, ever.
check("1 terminates", a.steps < 400, `settled at frame ${a.steps} (alpha ${P.alphaMin}), want < 400`);
// 2. Settles. Old: 4.17 px/frame at frame 1199, and rising.
check("2 settles", a.maxV < 0.5, `max |v| = ${a.maxV.toFixed(4)} px/frame at rest, want < 0.5`);
// 3. Bounded at EVERY step, step 0 included. Old: 545,117 px on frame 0.
check("3 bounded", a.worstR < 2000, `worst radius over the whole run = ${a.worstR.toFixed(1)} px, want < 2000`);
// 4. Finite. No NaN/Infinity anywhere, ever.
check("4 finite", a.finite && b.finite, "no NaN/Infinity in any coordinate at any step");
// 5. No overlap. Old: 1.25 px minimum pair separation.
check("5 separated", a.minSep >= 8, `min pairwise distance = ${a.minSep.toFixed(2)} px, want >= 8`);
// 6. dt-invariant. Old: no dt existed, so a 144 Hz monitor got a different graph.
const skew = Math.abs(a.restR - b.restR) / a.restR;
check("6 dt-invariant", skew < 0.15, `radius ${a.restR.toFixed(1)} px @60Hz vs ${b.restR.toFixed(1)} px @120Hz, skew ${(skew * 100).toFixed(1)}%, want < 15%`);

console.log(
  `\nlayout: settles at frame ${a.steps}; bounding radius ${a.restR.toFixed(0)} px ` +
    `(peak ${a.worstR.toFixed(0)} px during the run, box ${a.extent.toFixed(0)} px wide); ` +
    `min separation ${a.minSep.toFixed(1)} px`,
);
if (failures.length > 0) throw new Error(`${failures.length} physics check(s) failed`);
