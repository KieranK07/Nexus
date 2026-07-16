import { Component, Suspense, lazy, type ReactNode } from "react";

// RobotScene renders the self-hosted Spline robot that tracks the cursor. The
// scene (.splinecode) and the WASM runtime are both served from this origin —
// no calls to spline.design. Lazy-loaded so the ~MB runtime code-splits into
// its own chunk instead of bloating the main bundle; it only loads when the
// landing mounts.
const Spline = lazy(() => import("@splinetool/react-spline"));

// Kick the runtime chunk off the moment this module loads (i.e. as soon as the
// authenticated shell mounts) rather than waiting for <Spline> to render, so the
// ~MBs of JS are downloading in parallel with everything else.
void import("@splinetool/react-spline");

// Boundary keeps a Spline failure (WASM/CSP/runtime) from taking down the whole
// landing page — a decorative robot must never blank the screen. The fallback
// shows the error text so it can be diagnosed rather than swallowed silently.
class Boundary extends Component<{ children: ReactNode }, { err: Error | null }> {
  state: { err: Error | null } = { err: null };
  static getDerivedStateFromError(err: Error) {
    return { err };
  }
  render() {
    if (this.state.err) {
      return (
        <div className="robot-fallback">
          <span className="robot-fallback-glyph" aria-hidden="true">◆</span>
          <span className="robot-fallback-msg">{String(this.state.err.message || this.state.err)}</span>
        </div>
      );
    }
    return this.props.children;
  }
}

// onReady fires when the Spline scene has fully loaded (its onLoad) — the boot
// intro waits on this to start pulling the camera back into the homepage.
export function RobotScene({ onReady }: { onReady?: () => void }) {
  return (
    <Boundary>
      <Suspense fallback={<div className="robot-loading" aria-hidden="true" />}>
        {/* wasmPath keeps the runtime's WASM (navmesh/process/boolean/ui) on this
            origin — served from /spline — instead of its default unpkg.com CDN. */}
        <Spline
          scene="/robot.splinecode"
          wasmPath="/spline"
          className="robot-canvas"
          onLoad={onReady}
        />
      </Suspense>
    </Boundary>
  );
}
