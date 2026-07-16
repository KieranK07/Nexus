import { useLayoutEffect, useRef, useState } from "react";
import type { Dashboard as DashboardData } from "../lib/types";
import type { View } from "./StatusBar";
import { Sparkline } from "./Sparkline";
import { RobotScene } from "./RobotScene";

// LandingView is the front door after login: a greeting hero plus a grid of
// live tiles that deep-link into each tab. It renders entirely from the single
// /dashboard payload Dashboard already fetches — no extra requests, no backend.

// Card shapes we read out of the modules payload (mirrors the Go card structs).
type NetWorthCard = { total: string; deltaText: string; deltaPositive: boolean; hasDelta: boolean; spark: number[] };
type CalEvent = { summary: string; day: string; when: string };
type CalCard = { state: string; events?: CalEvent[] };
type GmailCard = { state: string; unread: number };
type HomeCard = { status?: string };

const cardOf = (data: DashboardData, name: string): unknown =>
  data.modules.find((m) => m.name === name)?.card;

export function LandingView({
  data,
  onNavigate,
  intro,
  onRobotReady,
}: {
  data: DashboardData;
  onNavigate: (v: View) => void;
  intro?: boolean;
  onRobotReady?: () => void;
}) {
  const robotRef = useRef<HTMLDivElement>(null);
  // Robot fades in only once its scene is actually loaded, so the intro never
  // flashes the loading placeholder blown up on screen.
  const [robotIn, setRobotIn] = useState(false);
  const handleRobotReady = () => {
    setRobotIn(true);
    onRobotReady?.();
  };

  // Boot intro FLIP: while `intro`, place the robot at a big centered transform
  // (measured from its resting hero rect); when it clears, transition the
  // transform away so the robot glides back into the hero. `will-change` keeps it
  // on its own compositor layer so the flight can't jank against Spline's own
  // render loop. The parent's overflow is opened for the flight and restored once
  // it lands so the resting robot still clips to the hero card.
  useLayoutEffect(() => {
    const el = robotRef.current;
    if (!el) return;
    const hero = el.parentElement as HTMLElement | null;
    if (intro) {
      if (hero) hero.style.overflow = "visible";
      el.style.willChange = "transform";
      const r = el.getBoundingClientRect();
      if (r.width && r.height) {
        // Desktop: contain the robot in the viewport. Phones: the resting robot
        // box is a wide, short banner, so a contain-scale keeps it small and the
        // ring ends up below it. Scale to fill the viewport height instead and
        // let the narrow robot overflow sideways into transparent space — so it
        // reads big and centered with the ring behind it, like desktop.
        const narrow = window.innerWidth <= 720;
        const s = narrow
          ? (window.innerHeight * 0.55) / r.height
          : Math.min((window.innerHeight * 0.86) / r.height, (window.innerWidth * 0.86) / r.width);
        const tx = window.innerWidth / 2 - (r.left + r.width / 2);
        const ty = window.innerHeight / 2 - (r.top + r.height / 2);
        el.style.transform = `translate(${tx}px, ${ty}px) scale(${s})`;
      }
      return;
    }
    el.style.transition = "transform 1.25s cubic-bezier(0.16, 1, 0.3, 1)";
    el.style.transform = "";
    const t = setTimeout(() => {
      if (hero) hero.style.overflow = "";
      el.style.transition = "";
      el.style.willChange = "";
    }, 1300);
    return () => clearTimeout(t);
  }, [intro]);

  const nw = cardOf(data, "networth") as NetWorthCard | undefined;
  const cal = cardOf(data, "calendar") as CalCard | undefined;
  const mail = cardOf(data, "gmail") as GmailCard | undefined;
  const home = cardOf(data, "smartthings") as HomeCard | undefined;

  const nextEvent = cal?.events?.[0];

  return (
    <div className="landing">
      <header className="landing-hero">
        {/* Boot halo: the NEXUS loading ring, centered behind the robot during
            the intro so it encircles him as he loads in. Purely CSS-driven off
            `.app.booting` (fades out when the intro ends). */}
        <div className="boot-halo" aria-hidden="true">
          <div className="boot-halo-ring" />
        </div>
        {/* Wordmark lives OUTSIDE the halo so it can sit above the robot
            (z-index 70 > robot's 60) — it reads in front of both ring and robot. */}
        <div className="boot-brand" aria-hidden="true">
          NEXUS<span className="boot-halo-cursor">_</span>
        </div>
        <div
          className={`landing-robot${robotIn ? " robot-in" : ""}`}
          ref={robotRef}
          aria-hidden="true"
        >
          <RobotScene onReady={handleRobotReady} />
        </div>
        <div className="landing-hero-text">
          <h1 className="landing-greet">{data.greeting.line}</h1>
          <p className="landing-sub">{data.greeting.sub}</p>
        </div>
      </header>

      <button
        type="button"
        className="landing-tile tile-console"
        onClick={() => onNavigate("CONSOLE")}
      >
        <span className="tile-console-mark">
          <span className="tile-console-prompt">❯</span>
          <span className="tile-console-word">CONSOLE</span>
        </span>
        <span className="tile-go" aria-hidden="true">→</span>
      </button>

      <section className="landing-grid">
        <button type="button" className="landing-tile" onClick={() => onNavigate("NET WORTH")}>
          <span className="tile-label">NET WORTH</span>
          {nw ? (
            <>
              <span className="tile-big">{nw.total}</span>
              <span className="tile-row">
                {nw.hasDelta && (
                  <span className={`tile-delta ${nw.deltaPositive ? "pos" : "neg"}`}>
                    {nw.deltaText}
                  </span>
                )}
                <Sparkline data={nw.spark || []} />
              </span>
            </>
          ) : (
            <span className="tile-muted">—</span>
          )}
        </button>

        <button type="button" className="landing-tile" onClick={() => onNavigate("CALENDAR")}>
          <span className="tile-label">CALENDAR</span>
          {cal?.state !== "connected" ? (
            <span className="tile-muted">Not connected</span>
          ) : nextEvent ? (
            <>
              <span className="tile-mid">{nextEvent.summary}</span>
              <span className="tile-meta">
                {nextEvent.day} · {nextEvent.when}
              </span>
            </>
          ) : (
            <span className="tile-muted">Nothing scheduled</span>
          )}
        </button>

        <button type="button" className="landing-tile" onClick={() => onNavigate("EMAIL")}>
          <span className="tile-label">EMAIL</span>
          {mail?.state !== "connected" ? (
            <span className="tile-muted">Not connected</span>
          ) : (
            <>
              <span className="tile-big">{mail.unread}</span>
              <span className="tile-meta">{mail.unread === 1 ? "unread message" : "unread messages"}</span>
            </>
          )}
        </button>

        <button type="button" className="landing-tile" onClick={() => onNavigate("HOME")}>
          <span className="tile-label">SMART HOME</span>
          <span className="tile-mid">
            <span className={`tile-dot ${home?.status === "connected" ? "on" : "off"}`} />
            {home?.status === "connected" ? "Connected" : "Not connected"}
          </span>
          <span className="tile-meta">SmartThings devices</span>
        </button>
      </section>

      <nav className="landing-quick">
        {(["CONTROL", "MEMORY", "SETTINGS"] as View[]).map((v) => (
          <button key={v} type="button" className="landing-chip" onClick={() => onNavigate(v)}>
            {v}
          </button>
        ))}
      </nav>
    </div>
  );
}
