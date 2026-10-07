import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import type { Dashboard as DashboardData, Me } from "../lib/types";
import { getDashboard, logout } from "../lib/api";
import { StatusBar, type View } from "./StatusBar";
import { LandingView } from "./LandingView";
import { ConsoleView } from "./ConsoleView";
import { NetWorthView } from "./NetWorthView";
import { AdvisorView } from "./AdvisorView";
import { MailView } from "./MailView";
import { CalendarView } from "./CalendarView";
import { ControlView } from "./ControlView";
import { HomeView } from "./HomeView";
import { MemoryGraph } from "./MemoryGraph";
import { SettingsView } from "./SettingsView";

// Data-light tabs (a plain GET each). We pre-mount them in the background once
// the landing has painted so their fetches run while the user reads the landing
// — first open is then instant — and keep them mounted so revisits never
// refetch. CONSOLE (websocket PTY) and MEMORY (canvas force sim) are excluded:
// they're stateful/heavy and re-fit awkwardly while hidden, so they mount on
// demand. ponytail: warm-mount + display:none, not a fetch cache layer.
const WARM: View[] = ["NET WORTH", "EMAIL", "CALENDAR", "CONTROL", "HOME"];

// Marks the boot intro as already played for this tab. sessionStorage (not
// localStorage) so a fresh tab still gets the entrance, but a reload doesn't.
const BOOT_SEEN = "nexus.bootSeen";

// sessionStorage throws outright in some locked-down contexts, so reading it is
// wrapped: unavailable storage means "not seen", i.e. the intro plays.
function bootAlreadySeen(): boolean {
  try {
    return sessionStorage.getItem(BOOT_SEEN) !== null;
  } catch {
    return false;
  }
}

// Dashboard is the authenticated shell. It hosts the CONSOLE (the terminal-first
// Claude workspace — a shell you cd anywhere in, launching GUI/CLI Claude on the
// subscription) plus dedicated pages: NET WORTH (holdings editor), EMAIL (full
// mailbox), CALENDAR, and CONTROL.
export function Dashboard({ me, onSignedOut }: { me: Me; onSignedOut: () => void }) {
  const [data, setData] = useState<DashboardData | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [view, setView] = useState<View>("LANDING");
  const [mounted, setMounted] = useState<Set<View>>(() => new Set<View>(["LANDING"]));
  // Boot intro: blank screen → robot loads centered+big → after a beat the robot
  // flies to its hero spot while the rest of the homepage fades in. Skipped
  // entirely under prefers-reduced-motion, and — via sessionStorage — after the
  // first run of the tab. It used to replay on every mount, so a reload or a
  // return to LANDING cost the full ~4.25s wait each time.
  const [booting, setBooting] = useState(
    () =>
      typeof window !== "undefined" &&
      !window.matchMedia("(prefers-reduced-motion: reduce)").matches &&
      !bootAlreadySeen(),
  );
  const bootDone = useRef(false);
  const robotLoaded = useRef(false);
  const endBoot = useCallback(() => {
    if (bootDone.current) return;
    bootDone.current = true;
    try {
      sessionStorage.setItem(BOOT_SEEN, "1");
    } catch {
      // Private-mode / storage-disabled: the intro just replays. Not worth
      // failing the whole dashboard mount over.
    }
    setBooting(false);
  }, []);
  // Robot reported loaded → linger on it ~3s, then reveal + fly home. Marking
  // it loaded also stands the failsafe down: the failsafe counts from mount, so
  // a scene that took >3s to load would otherwise get its linger cut short by a
  // timer that was only ever meant to catch a robot that never arrives.
  const onRobotReady = useCallback(() => {
    robotLoaded.current = true;
    setTimeout(endBoot, 3000);
  }, [endBoot]);

  const reload = useCallback(() => {
    getDashboard()
      .then(setData)
      .catch((e) => {
        if (String(e.message) === "unauthenticated") onSignedOut();
        else setErr(String(e.message));
      });
  }, [onSignedOut]);

  useEffect(() => {
    reload();
  }, [reload]);

  // Keep every visited view mounted (warm) so returning to it is instant.
  useEffect(() => {
    setMounted((m) => (m.has(view) ? m : new Set(m).add(view)));
  }, [view]);

  // After the intro, pre-mount the data-light tabs during idle time so their
  // background fetches finish before the user first opens them. Held until the
  // boot animation is done so their mounts don't contend for the main thread and
  // jank the intro.
  useEffect(() => {
    if (!data || booting) return;
    const warm = () =>
      setMounted((m) => {
        const n = new Set(m);
        for (const v of WARM) n.add(v);
        return n;
      });
    const ric = window.requestIdleCallback;
    if (ric) {
      const id = ric(warm, { timeout: 1500 });
      return () => window.cancelIdleCallback?.(id);
    }
    const t = setTimeout(warm, 400);
    return () => clearTimeout(t);
  }, [data, booting]);

  // Any pointer press during the intro skips it. A passive window listener (not
  // an overlay) does this so nothing sits over the robot — he keeps tracking the
  // cursor while loading. Capture phase runs before the scene's own handlers.
  useEffect(() => {
    if (!booting) return;
    const skip = () => endBoot();
    window.addEventListener("pointerdown", skip, { capture: true });
    return () => window.removeEventListener("pointerdown", skip, { capture: true });
  }, [booting, endBoot]);

  // Safety net: never leave the app trapped on the robot if it never loads
  // (WASM blocked, CSP, offline). Polls rather than firing blind at 6s so a
  // scene that loaded slowly keeps the linger it was promised — once the robot
  // is in, its own 3s timer owns the ending and this stops arming.
  useEffect(() => {
    if (!booting) return;
    const t = setInterval(() => {
      if (!robotLoaded.current) endBoot();
    }, 6000);
    return () => clearInterval(t);
  }, [booting, endBoot]);

  // While the robot is blown up and centered it can overflow the viewport — clip
  // the page so no scrollbars flash during the intro.
  useEffect(() => {
    if (!booting) return;
    const html = document.documentElement;
    const prev = html.style.overflow;
    html.style.overflow = "hidden";
    return () => {
      html.style.overflow = prev;
    };
  }, [booting]);

  async function handleLogout() {
    if (me.csrf) await logout(me.csrf);
    onSignedOut();
  }

  if (err) return <div className="fatal">dashboard error: {err}</div>;
  // A bare dark screen while the dashboard payload loads — the "blank" the robot
  // fades up onto, so the intro doesn't flash a separate spinner first.
  if (!data) return <div className="boot-blank" aria-hidden="true" />;

  // A kept-alive pane: rendered once its view has been mounted, hidden
  // (display:none via [hidden]) unless it's the active view.
  const pane = (v: View, node: ReactNode, className?: string) =>
    mounted.has(v) ? (
      <div key={v} className={className} hidden={view !== v}>
        {node}
      </div>
    ) : null;

  return (
    <div className={`app${booting ? " booting" : ""}`}>
      <StatusBar active={view} onNavigate={setView} onLogout={handleLogout} />

      <main className={view === "CONSOLE" ? "content content-console" : "content"}>
        {pane(
          "LANDING",
          <LandingView
            data={data}
            onNavigate={setView}
            intro={booting}
            onRobotReady={onRobotReady}
          />,
        )}
        {pane("NET WORTH", <NetWorthView csrf={me.csrf} />, "view-wrap")}
        {/* Kept mounted after first visit so an answer keeps streaming while you look elsewhere. */}
        {pane("ADVISOR", <AdvisorView csrf={me.csrf} />)}
        {pane("EMAIL", <MailView csrf={me.csrf} />)}
        {pane("CALENDAR", <CalendarView csrf={me.csrf} />)}
        {pane("CONTROL", <ControlView csrf={me.csrf} />)}
        {pane("HOME", <HomeView csrf={me.csrf} />)}

        {view === "CONSOLE" && <ConsoleView csrf={me.csrf} />}
        {view === "MEMORY" && <MemoryGraph />}
        {view === "SETTINGS" && <SettingsView csrf={me.csrf} />}
      </main>
    </div>
  );
}
